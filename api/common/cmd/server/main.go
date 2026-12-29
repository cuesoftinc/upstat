// Command server is api/common: the control-plane HTTP API, the check
// scheduler and relay, the outbox publisher and the consumer that persists
// analytics' decisions (a Kafka group, or with BUS_DRIVER=pubsub a push
// route), in one process (system-design.md §4). In
// cloud it scales to zero: Cloud Scheduler calls
// POST /internal/jobs/run-checks every minute, and whatever publishes for
// it wakes it (shared messaging contract, "Scale to zero").
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	// Org timezones are IANA names (X-10); the image ships no zoneinfo.
	_ "time/tzdata"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
	"golang.org/x/sync/errgroup"

	"github.com/cuesoftinc/upstat/api/common/internal/auth"
	"github.com/cuesoftinc/upstat/api/common/internal/cache"
	"github.com/cuesoftinc/upstat/api/common/internal/clients"
	"github.com/cuesoftinc/upstat/api/common/internal/config"
	"github.com/cuesoftinc/upstat/api/common/internal/handler"
	"github.com/cuesoftinc/upstat/api/common/internal/jobs"
	"github.com/cuesoftinc/upstat/api/common/internal/outbox"
	"github.com/cuesoftinc/upstat/api/common/internal/pubsubpush"
	"github.com/cuesoftinc/upstat/api/common/internal/queryproxy"
	"github.com/cuesoftinc/upstat/api/common/internal/ratelimit"
	"github.com/cuesoftinc/upstat/api/common/internal/repository"
	"github.com/cuesoftinc/upstat/api/common/internal/service"
	"github.com/cuesoftinc/upstat/api/common/migrations"
	"github.com/cuesoftinc/upstat/api/common/pkg/bus"
	"github.com/cuesoftinc/upstat/api/common/pkg/gcpauth"
	"github.com/cuesoftinc/upstat/api/common/pkg/httpx"
	"github.com/cuesoftinc/upstat/api/common/pkg/logging"
	"github.com/cuesoftinc/upstat/api/common/pkg/session"
	"github.com/cuesoftinc/upstat/api/common/pkg/startup"
	"github.com/cuesoftinc/upstat/api/common/pkg/store"
	"github.com/cuesoftinc/upstat/api/common/pkg/wake"
)

func main() {
	slog.SetDefault(logging.New(os.Stdout, os.Getenv("LOG_LEVEL")))
	if err := run(); err != nil {
		slog.Error("exiting", "error", err)
		os.Exit(1)
	}
}

func registerProbes(mux *http.ServeMux, ping func(context.Context) error, running func() bool) {
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "up"})
	})
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		if err := ping(r.Context()); err != nil || !running() {
			httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready"})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})
}

func run() error {
	config.LoadEnv()
	authCfg, err := config.LoadAuth()
	if err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	session.SetAccessTTL(authCfg.JWTAccessTTL)
	session.ConfigureSession(session.SessionSettings{CookieName: authCfg.SessionCookieName, AllowedOrigin: authCfg.IsAllowedOrigin})

	onCloudRun := config.OnCloudRun()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := repository.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	wait := startup.Default()
	if err := wait.Wait(ctx, startup.Dep{Name: "database", Ping: db.Ping, Required: true}); err != nil {
		return err
	}
	if err := migrations.Apply(ctx, db.Pool); err != nil {
		return err
	}
	if cfg.ClickHouseURL != "" {
		ch := &migrations.ClickHouse{URL: cfg.ClickHouseURL, User: cfg.ClickHouseUser, Password: cfg.ClickHousePassword,
			QueryUser: cfg.ClickHouseQueryUser}
		// #401: ApplyClickHouse consults the Postgres ledger first and makes no
		// ClickHouse call when the stored schema version is current, so a cold
		// start with ClickHouse idle does not wait for it to wake.
		if _, err := migrations.ApplyClickHouse(ctx, db.Pool, ch); err != nil {
			return err
		}
	}
	var blobs store.Store
	openStore := func(ctx context.Context) (err error) { blobs, err = store.Open(ctx, cfg.Storage); return err }
	if err := wait.Wait(ctx, startup.Dep{Name: "storage", Ping: openStore, Required: true}); err != nil {
		return err
	}
	if err := outbox.WriteAll(ctx, db, blobs, time.Now()); err != nil {
		return err
	}
	contract, err := bus.LoadContract()
	if err != nil {
		return err
	}
	pubsubBus := cfg.BusDriver == config.DriverPubSub
	var producer *bus.Producer
	if pubsubBus {
		producer, err = bus.NewPubSubProducer(ctx, cfg.PubSub, contract, blobs)
	} else {
		producer, err = bus.NewProducer(cfg.Kafka, contract, blobs)
	}
	if err != nil {
		return err
	}
	defer producer.Close()

	signer := gcpauth.New()
	s := service.New(db, blobs, cfg, clients.NewProber(cfg.Probes, signer, cfg.InternalToken),
		clients.NewQuery(cfg.QueryURL, signer, cfg.InternalToken), clients.NewResults(cfg.OTLPEndpoint, signer))
	if cfg.VerificationSecret == "" {
		s.VerificationSecret = authCfg.SessionSecret
	}
	limiter := ratelimit.New(cfg.Redis)
	defer limiter.Close()
	var redisOpts *cache.RedisOptions
	if cfg.Redis.Host != "" {
		redisOpts = &cache.RedisOptions{Host: cfg.Redis.Host, Port: cfg.Redis.Port, Username: cfg.Redis.Username,
			Password: cfg.Redis.Password, TLS: cfg.Redis.TLS, DB: cfg.Redis.DB}
	} else if onCloudRun {
		slog.Warn("REDIS_HOST is unset on Cloud Run: sign-in state and limits are per instance")
	}
	states, closeStates := cache.NewStateStore(redisOpts, cfg.Redis.Prefix)
	defer closeStates() //nolint:errcheck // shutdown

	publisher := &outbox.Publisher{DB: db, Producer: producer, Store: blobs, Interval: time.Second, Now: time.Now}
	// The Kafka driver wakes the consumers after publishing and settles
	// analytics every pass; on Pub/Sub a push wakes the consumer, so neither
	// exists there.
	var waker *wake.Waker
	if !pubsubBus {
		waker = wake.New(signer)
		waker.Token = cfg.InternalToken
		publisher.Wake = func(ctx context.Context, event string) {
			switch event {
			case bus.EventConfigChanged:
				waker.Wake(ctx, event, cfg.Wake.Analytics, cfg.Wake.Observability, cfg.Wake.Query)
			default: // synthetics.result, verify_requested
				waker.Wake(ctx, event, cfg.Wake.Analytics)
			}
		}
	}

	handlers := map[string]bus.Handler{
		bus.EventTransition:    s.OnTransition,
		bus.EventDelivery:      s.OnDelivery,
		bus.EventRuleEvaluated: s.OnRuleEvaluated,
		bus.EventSLOEvaluated:  s.OnSLOEvaluated,
		bus.EventInsight:       s.OnInsight,
	}
	failures := map[string]bus.Failure{
		bus.EventTransition: service.LogFailure(bus.EventTransition),
		bus.EventDelivery:   service.LogFailure(bus.EventDelivery),
	}
	// handling is the per-message routine either driver feeds: the Kafka
	// consumer's group loop, or the push route.
	var (
		handling bus.Handling
		consumer *bus.Consumer
		ready    = func() bool { return true }
	)
	if pubsubBus {
		router := bus.NewRouter(bus.TopicResults, handlers, failures, contract, blobs)
		router.OnFailure(s.RecordFailure)
		handling = router
		// The limiter fails open; waiting keeps the first request from landing before it is reachable.
		if err := wait.Wait(ctx, startup.Dep{Name: "redis", Ping: limiter.Ping}); err != nil {
			return err
		}
	} else {
		consumer, err = bus.NewConsumer(cfg.Kafka, "upstat-common", bus.TopicResults, handlers, failures, contract, blobs)
		if err != nil {
			return err
		}
		consumer.OnFailure(s.RecordFailure)
		handling, ready = consumer, consumer.Running
		// The limiter fails open and the consumer retries its own connect; waiting keeps the first request from landing before both are reachable.
		if err := wait.Wait(ctx,
			startup.Dep{Name: "redis", Ping: limiter.Ping},
			startup.Dep{Name: "kafka", Ping: consumer.Ping},
		); err != nil {
			return err
		}
	}

	// Cloud Run bills CPU per request (S-14): background work stalls once a
	// request is answered. So a write publishes its outbox rows before it
	// answers, and (Kafka driver) each run-checks pass settles analytics (it
	// evaluates and handles every result) and then waits until common has
	// handled the transitions analytics sent back. Compose and Helm run every
	// service all the time and leave WAKE_ANALYTICS_URL unset.
	settle := onCloudRun || cfg.Wake.Analytics != ""
	if pubsubBus {
		settle = onCloudRun
	}
	runPass := pass{
		checks: s.RunChecks,
		retry: func(ctx context.Context) {
			if _, err := s.RetryFailures(ctx, handling.Replay); err != nil {
				slog.WarnContext(ctx, "retrying failed messages stopped; the next pass continues", "error", err)
			}
		},
		flush:   flushOutbox(publisher),
		settles: settle,
	}
	if !pubsubBus {
		runPass.settle = func(ctx context.Context) error { return waker.Settle(ctx, cfg.Wake.Analytics, "run-checks") }
		runPass.caughtUp = func(ctx context.Context) error { return consumer.WaitCaughtUp(ctx, 20*time.Second) }
	}
	runChecks := runnerFunc(runPass.run)

	mux := http.NewServeMux()
	registerProbes(mux, db.Ping, ready)
	mux.Handle(jobs.Path, jobs.Handler{Verifier: jobs.GoogleVerifier{}, Checks: runChecks,
		Jobs: map[string]func(context.Context) error{jobs.PruneJob: s.Prune}})
	if pubsubBus {
		mux.Handle("POST /internal/pubsub", pubsubpush.Handler{Verifier: jobs.GoogleVerifier{}, Audience: cfg.PubSub.PushAudience,
			InvokerEmail: cfg.PubSub.PushInvokerEmail, Route: handling, Shutdown: ctx})
	}
	handler.NewAuthHandler(authCfg, states,
		auth.NewGoogleSSO(authCfg.GoogleClientID, authCfg.GoogleClientSecret, authCfg.GoogleRedirectURI),
		auth.NewHandoffService(service.Handoffs{S: s}, authCfg.SessionSecret, session.GenerateSessionToken),
		service.AuthUsers{S: s},
	).Register(mux)
	api := &handler.API{S: s}
	if limiter != nil {
		api.Limiter = limiter
	}
	api.Register(mux)

	var app http.Handler = httpx.JSONFallback(mux)
	if settle {
		app = flushBeforeResponse(app, flushOutbox(publisher))
	}
	// The API host is common, but the telemetry reads live in api/query:
	// forward those roots untouched (§6.5, §7.1), everything else is ours.
	// Outside the outbox flush: forwarded reads create no outbox rows here.
	app = queryproxy.New(cfg.QueryURL, app)
	root := httpx.CORS(authCfg.IsAllowedOrigin, true, h2c.NewHandler(app, &http2.Server{}))
	srv := &http.Server{Addr: ":" + cfg.Port, Handler: root, ReadHeaderTimeout: 10 * time.Second}

	g, gctx := errgroup.WithContext(ctx)
	if !onCloudRun {
		// Request-based CPU stalls a background loop; Cloud Run publishes on
		// the request path and inside each run-checks pass.
		g.Go(func() error { publisher.Run(gctx); return nil })
	}
	if consumer != nil {
		g.Go(func() error { return consumer.Run(gctx) })
	}
	if config.WorkerEnabled() {
		// Local runs only: Cloud Run drives checks from Cloud Scheduler.
		g.Go(func() error {
			ticker := time.NewTicker(config.RunChecksEvery)
			defer ticker.Stop()
			for {
				if err := runChecks.RunOnce(gctx); err != nil && gctx.Err() == nil {
					slog.Warn("run-checks pass failed", "error", err)
				}
				select {
				case <-gctx.Done():
					return nil
				case <-ticker.C:
				}
			}
		})
	} else {
		slog.Info("in-process checks disabled; Cloud Scheduler calls POST /internal/jobs/run-checks")
	}
	g.Go(func() error {
		slog.Info("listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	})
	g.Go(func() error {
		<-gctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	})
	return g.Wait()
}

type runnerFunc func(context.Context) error

func (f runnerFunc) RunOnce(ctx context.Context) error { return f(ctx) }
