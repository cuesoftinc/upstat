package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	kgo "github.com/segmentio/kafka-go"

	"github.com/cuesoftinc/upstat/api/common/internal/auth"
	"github.com/cuesoftinc/upstat/api/common/internal/config"
	"github.com/cuesoftinc/upstat/api/common/internal/handler"
	"github.com/cuesoftinc/upstat/api/common/internal/model"
	"github.com/cuesoftinc/upstat/api/common/internal/outbox"
	"github.com/cuesoftinc/upstat/api/common/internal/repository"
	"github.com/cuesoftinc/upstat/api/common/internal/service"
	"github.com/cuesoftinc/upstat/api/common/migrations"
	"github.com/cuesoftinc/upstat/api/common/pkg/bus"
	"github.com/cuesoftinc/upstat/api/common/pkg/snapshot"
	"github.com/cuesoftinc/upstat/api/common/pkg/store"
	"github.com/cuesoftinc/upstat/api/common/pkg/testenv"
)

// These tests run against a real Postgres (TEST_DATABASE_URL, a superuser
// URL). Each test gets a fresh database owned by a non-superuser role, so
// row-level security is enforced as in production.

type fakeProber struct {
	mu    sync.Mutex
	calls []string
	fail  map[string]bool
	// onCheck runs inside each probe call, before it answers.
	onCheck func()
}

func (p *fakeProber) Check(_ context.Context, region string, req service.CheckRequest) (*service.CheckResponse, error) {
	if p.onCheck != nil {
		p.onCheck()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, region+" "+req.Target)
	if p.fail[region] {
		return nil, errors.New("probe unreachable")
	}
	return &service.CheckResponse{OK: true, StatusCode: 200, TotalMs: 123}, nil
}

func (p *fakeProber) Run(context.Context, string, service.RunRequest) (*service.RunResponse, error) {
	return &service.RunResponse{Steps: []model.SyntheticStepResult{{Index: 1, Kind: "http", Summary: "GET https://example.com", Status: "pass", DurationMs: 50}}}, nil
}

type fakeResults struct {
	mu    sync.Mutex
	sent  []service.CheckResult
	calls int
	fail  bool
}

func (r *fakeResults) Send(_ context.Context, rs []service.CheckResult) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.fail {
		return errors.New("collector away")
	}
	r.sent = append(r.sent, rs...)
	return nil
}

func (r *fakeResults) sendCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *fakeResults) setFail(fail bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = fail
}

type fakeTelemetry struct {
	mu        sync.Mutex
	calls     int
	uptimeErr error
	uptimeN   int
	hasData   bool
}

func (t *fakeTelemetry) setUptimeErr(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.uptimeErr = err
}

func (t *fakeTelemetry) uptimeCalls() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.uptimeN
}

func (t *fakeTelemetry) History(context.Context, string, string) (map[string]any, error) {
	return map[string]any{}, nil
}
func (t *fakeTelemetry) Uptime(_ context.Context, _ string, ids []string, n int) (map[string]service.UptimeSummary, error) {
	t.mu.Lock()
	t.uptimeN++
	uerr := t.uptimeErr
	t.mu.Unlock()
	if uerr != nil {
		return nil, uerr
	}
	if n <= 0 {
		n = 90
	}
	// Mirror api/query: a full n-day strip ending today, every day at
	// the same percentage (no per-day gaps), so shape checks are honest.
	out := map[string]service.UptimeSummary{}
	for _, id := range ids {
		days := make([]model.UptimeDay, n)
		for i := range days {
			p := 99.5
			days[i] = model.UptimeDay{Date: time.Now().UTC().AddDate(0, 0, i-n+1).Format("2006-01-02"), UptimePct: &p}
		}
		p := 99.5
		out[id] = service.UptimeSummary{Days: days, UptimePct: &p}
	}
	return out, nil
}
func (t *fakeTelemetry) HasData(context.Context, string) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls++
	return t.hasData, nil
}
func (t *fakeTelemetry) Presence(context.Context, string, []string) (map[string]service.Presence, error) {
	return map[string]service.Presence{}, nil
}
func (t *fakeTelemetry) Replay(context.Context, string, service.ReplayRequest) (map[string]any, error) {
	return map[string]any{}, nil
}

func (t *fakeTelemetry) callCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.calls
}

func (t *fakeTelemetry) resetCalls() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls = 0
}

func (t *fakeTelemetry) setHasData(has bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.hasData = has
}

type env struct {
	s         *service.Services
	db        *repository.DB
	blobs     *store.Memory
	prober    *fakeProber
	results   *fakeResults
	telemetry *fakeTelemetry
	publicURL string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	admin := testenv.Require(t, "TEST_DATABASE_URL")
	ctx := context.Background()
	root, err := pgxpool.New(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	name := fmt.Sprintf("upstat_test_%d", rand.Int63())
	for _, stmt := range []string{
		`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'upstat_app') THEN CREATE ROLE upstat_app LOGIN PASSWORD 'app'; END IF; END $$`,
		`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'upstat_query') THEN CREATE ROLE upstat_query LOGIN PASSWORD 'query'; END IF; END $$`,
		`CREATE DATABASE ` + name + ` OWNER upstat_app`,
	} {
		if _, err := root.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		r, err := pgxpool.New(context.Background(), admin)
		if err == nil {
			_, _ = r.Exec(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
			r.Close()
		}
	})
	url := strings.Replace(strings.Replace(admin, "postgres:postgres@", "upstat_app:app@", 1), "/postgres?", "/"+name+"?", 1)
	db, err := repository.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := migrations.Apply(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	blobs := store.NewMemory("upstat/test")
	blobs.Before = func(op string) {
		if n := db.Pool.Stat().AcquiredConns(); n != 0 {
			t.Errorf("storage %s while %d pooled connection(s) are held (the staging pool has one)", op, n)
		}
	}
	prober := &fakeProber{fail: map[string]bool{}}
	results := &fakeResults{}
	cfg := &config.Config{Probes: map[string]string{"us-central1": "http://p1", "us-east4": "http://p2"}, MonitorCapPerOrg: 5, OTLPEndpoint: "http://collector"}
	telemetry := &fakeTelemetry{hasData: true}
	return &env{s: service.New(db, blobs, cfg, prober, telemetry, results), db: db, blobs: blobs, prober: prober, results: results, telemetry: telemetry, publicURL: url}
}

// signIn creates a user and returns them as a caller with their active org.
func (e *env) signIn(t *testing.T, email string) *service.Caller {
	t.Helper()
	ctx := context.Background()
	users := service.AuthUsers{S: e.s}
	if err := users.CreateUser(ctx, authUser(email)); err != nil {
		t.Fatal(err)
	}
	u, err := users.GetUser(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.s.CallerFor(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (e *env) refresh(t *testing.T, c *service.Caller) *service.Caller {
	t.Helper()
	n, err := e.s.CallerFor(context.Background(), c.UserID)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *env) withOrg(t *testing.T, email, org string) *service.Caller {
	t.Helper()
	c := e.signIn(t, email)
	if _, err := e.s.CreateOrg(context.Background(), c, org, "Africa/Lagos"); err != nil {
		t.Fatal(err)
	}
	return e.refresh(t, c)
}

func code(err error) string {
	var se *service.Error
	if errors.As(err, &se) {
		return se.Code
	}
	if err != nil {
		return "error: " + err.Error()
	}
	return ""
}

func ptr[T any](v T) *T { return &v }

// #404 review: minute-bucket aggregates + staged overlay must use [from,to).
// Runs against real Postgres via TEST_DATABASE_URL in CI; skips locally.
func TestCheckSLICountsMinuteWindowAndStagedOverlay(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "sli@example.com", "SLIco")
	m, err := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("Homepage"), Target: ptr("https://example.com")})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	rows := []repository.StagedResult{
		{TickID: "t1", MonitorID: m.ID, OrgID: c.OrgID, Region: "us-central1", ScheduledAt: base, CheckedAt: base.Add(time.Second), OK: true},
		{TickID: "t2", MonitorID: m.ID, OrgID: c.OrgID, Region: "us-central1", ScheduledAt: base, CheckedAt: base.Add(time.Second), OK: false},
		{TickID: "t3", MonitorID: m.ID, OrgID: c.OrgID, Region: "us-central1", ScheduledAt: base.Add(2 * time.Minute), CheckedAt: base.Add(2 * time.Minute), OK: true},
	}
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error { return repository.RecordFlushAggregates(ctx, tx, rows[:2]) }); err != nil {
		t.Fatal(err)
	}
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error { return repository.StageResults(ctx, tx, rows[2:]) }); err != nil {
		t.Fatal(err)
	}
	checks, passing, err := e.s.CheckSLICounts(ctx, c.OrgID, m.ID, base, base.Add(3*time.Minute))
	if err != nil || checks != 3 || passing != 2 {
		t.Fatalf("overlay = %d/%d (err %v), want 3/2", checks, passing, err)
	}
	// [from,to) excludes a minute bucket whose start is before `from`, so a
	// check inside that minute but after `from` is missed (<=1 min boundary
	// skew, bounded by the 60s scheduler tick). This is the documented
	// residual for B-1: far smaller than the hourly version's up-to-1h skew.
	checks, passing, err = e.s.CheckSLICounts(ctx, c.OrgID, m.ID, base.Add(30*time.Second), base.Add(3*time.Minute))
	if err != nil || checks != 1 || passing != 1 {
		t.Fatalf("unaligned from = %d/%d (err %v), want 1/1", checks, passing, err)
	}
	checks, passing, err = e.s.CheckSLICounts(ctx, c.OrgID, m.ID, base, base.Add(2*time.Minute))
	if err != nil || checks != 2 || passing != 1 {
		t.Fatalf("exclusive to = %d/%d (err %v), want 2/1", checks, passing, err)
	}
	wm, err := e.s.IngestWatermarks(ctx, c.OrgID)
	if err != nil || !wm["checks"].Equal(base.Add(time.Second)) {
		t.Fatalf("checks watermark = %v (err %v), want %v", wm, err, base.Add(time.Second))
	}
}

func TestIngestReadsHandlerAuth(t *testing.T) {
	for _, tc := range []struct {
		name, token, header, want string
		status                    int
	}{
		{"unset token", "", "", "internal_unavailable", 503},
		{"missing token", "secret", "", "unauthorized", 401},
		{"wrong token", "secret", "wrong", "unauthorized", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			(handler.IngestReads{Token: tc.token}).Register(mux)
			req := httptest.NewRequest("GET", "/internal/v1/ingest-watermarks?org_id=x", nil)
			if tc.header != "" {
				req.Header.Set("X-Internal-Token", tc.header)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("status %d body %s, want %d %s", w.Code, w.Body.String(), tc.status, tc.want)
			}
		})
	}
}

func TestIngestWatermarkStampHandler(t *testing.T) {
	called := []string{}
	mux := http.NewServeMux()
	(handler.IngestReads{Token: "secret", Stamp: func(_ context.Context, org, signal string) error {
		called = append(called, org+"/"+signal)
		return nil
	}}).Register(mux)
	post := func(body, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/internal/v1/ingest-watermark", strings.NewReader(body))
		if token != "" {
			req.Header.Set("X-Internal-Token", token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	for _, body := range []string{
		`{"org_id":"org","signal":"checks"}`,
		`{"org_id":"org"}`,
		`{"org_id":"","signal":"logs"}`,
	} {
		w := post(body, "secret")
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "bad_shape") {
			t.Fatalf("%s: status %d body %s", body, w.Code, w.Body.String())
		}
	}
	if len(called) != 0 {
		t.Fatalf("invalid stamps reached the service: %v", called)
	}
	if w := post(`{"org_id":"org","signal":"logs"}`, "wrong"); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d", w.Code)
	}
	nilMux := http.NewServeMux()
	(handler.IngestReads{Token: "secret"}).Register(nilMux)
	nilReq := httptest.NewRequest("POST", "/internal/v1/ingest-watermark", strings.NewReader(`{"org_id":"org","signal":"logs"}`))
	nilReq.Header.Set("X-Internal-Token", "secret")
	nilW := httptest.NewRecorder()
	nilMux.ServeHTTP(nilW, nilReq)
	if nilW.Code != http.StatusServiceUnavailable || !strings.Contains(nilW.Body.String(), "internal_unavailable") {
		t.Fatalf("unwired stamp status %d body %s; want 503 internal_unavailable", nilW.Code, nilW.Body.String())
	}
	if w := post(`{"org_id":"org","signal":"traces"}`, "secret"); w.Code != http.StatusOK {
		t.Fatalf("valid stamp status = %d body %s", w.Code, w.Body.String())
	}
	// A client-supplied timestamp is ignored: the service stamps server time.
	if w := post(`{"org_id":"org","signal":"logs","seen_at":"2020-01-01T00:00:00Z"}`, "secret"); w.Code != http.StatusOK {
		t.Fatalf("stamp with extra field status = %d body %s", w.Code, w.Body.String())
	}
	if len(called) != 2 || called[1] != "org/logs" {
		t.Fatalf("stamps = %v, want [org/traces org/logs]", called)
	}
}

func TestIngestReadsRejectsBadShape(t *testing.T) {
	mux := http.NewServeMux()
	(handler.IngestReads{Token: "secret"}).Register(mux)
	for _, q := range []string{"org_id=x&monitor_id=m", "org_id=x&monitor_id=m&from=nope&to=2026-01-01T00:00:00Z", "org_id=x&monitor_id=m&from=2026-01-02T00:00:00Z&to=2026-01-01T00:00:00Z"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/internal/v1/check-counts?"+q, nil)
		req.Header.Set("X-Internal-Token", "secret")
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "bad_shape") {
			t.Fatalf("%s: status %d body %s", q, w.Code, w.Body.String())
		}
	}
}

func TestTenancyAndMonitorRules(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ada := e.withOrg(t, "ada@example.com", "Acme")
	bob := e.withOrg(t, "bob@example.com", "Bobco")

	m, err := e.s.CreateMonitor(ctx, ada, service.MonitorInput{Name: ptr("Homepage"), Target: ptr("https://example.com")})
	if err != nil {
		t.Fatal(err)
	}
	if m.Status != "pending" || m.MinFailingRegions != 2 || m.IntervalSeconds != 60 {
		t.Fatalf("defaults: %+v", m)
	}
	if _, err := e.s.GetMonitor(ctx, bob, m.ID); code(err) != "not_found" {
		t.Fatalf("cross-org read: %v", err)
	}
	if list, _ := e.s.ListMonitors(ctx, bob); len(list) != 0 {
		t.Fatalf("bob sees %d monitors", len(list))
	}
	// Row-level security holds even if the repository forgot the org.
	_ = e.db.AsOrg(ctx, bob.OrgID, func(tx pgx.Tx) error {
		if _, err := repository.GetMonitor(ctx, tx, m.ID); !errors.Is(err, repository.ErrNotFound) {
			t.Fatalf("RLS let another org read the row: %v", err)
		}
		return nil
	})

	cases := []struct {
		in   service.MonitorInput
		want string
	}{
		{service.MonitorInput{Name: ptr("Homepage"), Target: ptr("https://example.com")}, "name_taken"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("https://example.com"), TimeoutSeconds: ptr(60), IntervalSeconds: ptr(60)}, "timeout_gte_interval"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("https://user:pass@example.com")}, "invalid_target"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("http://169.254.169.254/latest")}, "target_not_allowed"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("http://10.0.0.5")}, "target_not_allowed"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("ftp://example.com")}, "invalid_target"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("https://example.com"), IntervalSeconds: ptr(30)}, "invalid_interval"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("https://example.com"), Regions: ptr([]string{"mars"})}, "invalid_region"},
	}
	for _, tc := range cases {
		if _, err := e.s.CreateMonitor(ctx, ada, tc.in); code(err) != tc.want {
			t.Errorf("%+v: got %q, want %q", tc.in, code(err), tc.want)
		}
	}

	// Pausing freezes status at paused; resuming starts from pending.
	paused, err := e.s.UpdateMonitor(ctx, ada, m.ID, service.MonitorInput{Active: ptr(false)})
	if err != nil || paused.Status != "paused" {
		t.Fatalf("pause: %v %+v", err, paused)
	}
	resumed, err := e.s.UpdateMonitor(ctx, ada, m.ID, service.MonitorInput{Active: ptr(true)})
	if err != nil || resumed.Status != "pending" {
		t.Fatalf("resume: %v %+v", err, resumed)
	}
}

func TestOnboardingPersistsHasData(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")

	out, err := e.s.Onboarding(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if !out.HasData {
		t.Fatal("first onboarding did not report data")
	}
	if got := e.telemetry.callCount(); got != 1 {
		t.Fatalf("telemetry calls = %d, want 1", got)
	}
	var stored bool
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT has_data FROM orgs WHERE id = $1`, c.OrgID).Scan(&stored)
	}); err != nil {
		t.Fatal(err)
	}
	if !stored {
		t.Fatal("has_data was not stored on the org")
	}

	e.telemetry.resetCalls()
	out, err = e.s.Onboarding(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if !out.HasData {
		t.Fatal("cached has_data was not returned")
	}
	if got := e.telemetry.callCount(); got != 0 {
		t.Fatalf("telemetry calls after persistence = %d, want 0", got)
	}
}

func TestOnboardingDoesNotCacheAbsentData(t *testing.T) {
	e := newEnv(t)
	e.telemetry.setHasData(false)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")

	for i := 0; i < 2; i++ {
		out, err := e.s.Onboarding(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		if out.HasData {
			t.Fatalf("call %d reported data that was never sent", i+1)
		}
	}
	if got := e.telemetry.callCount(); got != 2 {
		t.Fatalf("telemetry calls = %d, want 2", got)
	}
	var stored bool
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT has_data FROM orgs WHERE id = $1`, c.OrgID).Scan(&stored)
	}); err != nil {
		t.Fatal(err)
	}
	if stored {
		t.Fatal("a false has_data answer was cached")
	}
}

func TestSetOrgHasDataIsIdempotent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")

	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return repository.SetOrgHasData(ctx, tx, c.OrgID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return repository.SetOrgHasData(ctx, tx, c.OrgID)
	}); err != nil {
		t.Fatalf("second SetOrgHasData: %v", err)
	}
	var stored bool
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT has_data FROM orgs WHERE id = $1`, c.OrgID).Scan(&stored)
	}); err != nil {
		t.Fatal(err)
	}
	if !stored {
		t.Fatal("has_data was not stored")
	}
}

func TestOnboardingReturnsHasDataWhenItCannotBePersisted(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	if _, err := e.db.Pool.Exec(ctx, `CREATE FUNCTION reject_org_update() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'org updates are blocked'; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Pool.Exec(ctx, `CREATE TRIGGER reject_org_update BEFORE UPDATE ON orgs
		FOR EACH ROW EXECUTE FUNCTION reject_org_update()`); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	out, err := e.s.Onboarding(ctx, c)
	if err != nil {
		t.Fatalf("onboarding failed when the cache write failed: %v", err)
	}
	if !out.HasData {
		t.Fatal("has_data should still be returned when the write fails")
	}
	if got := e.telemetry.callCount(); got != 1 {
		t.Fatalf("telemetry calls = %d, want 1", got)
	}
	var stored bool
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT has_data FROM orgs WHERE id = $1`, c.OrgID).Scan(&stored)
	}); err != nil {
		t.Fatal(err)
	}
	if stored {
		t.Fatal("has_data was persisted despite the rejected update")
	}
	if !strings.Contains(logs.String(), "has_data not persisted") {
		t.Fatalf("write failure was not logged: %s", logs.String())
	}

	out, err = e.s.Onboarding(ctx, c)
	if err != nil {
		t.Fatalf("onboarding failed on retry after the cache write failed: %v", err)
	}
	if !out.HasData {
		t.Fatal("has_data should still be returned on retry")
	}
	if got := e.telemetry.callCount(); got != 2 {
		t.Fatalf("telemetry calls after failed cache write = %d, want 2", got)
	}
}

func TestRolesAndInvites(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.withOrg(t, "owner@example.com", "Acme")
	if _, err := e.s.InviteMember(ctx, owner, "viewer@example.com", "viewer"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.InviteMember(ctx, owner, "viewer@example.com", "viewer"); code(err) != "already_member" {
		t.Fatalf("duplicate invite: %v", err)
	}
	viewer := e.signIn(t, "viewer@example.com")
	if viewer.OrgID != owner.OrgID || viewer.Role != "viewer" {
		t.Fatalf("invite not claimed on sign-in: %+v", viewer)
	}
	if _, err := e.s.CreateMonitor(ctx, viewer, service.MonitorInput{Name: ptr("x"), Target: ptr("https://example.com")}); code(err) != "forbidden" {
		t.Fatalf("viewer created a monitor: %v", err)
	}
	if _, err := e.s.ListMonitors(ctx, viewer); err != nil {
		t.Fatalf("viewer can't read: %v", err)
	}
	members, _ := e.s.ListMembers(ctx, owner)
	var ownerRow string
	for _, m := range members {
		if m.Role == "owner" {
			ownerRow = m.ID
		}
	}
	if err := e.s.RemoveMember(ctx, owner, ownerRow); code(err) != "last_owner" {
		t.Fatalf("removed the last owner: %v", err)
	}
	stranger := e.signIn(t, "nobody@example.com")
	if _, err := e.s.ListMonitors(ctx, stranger); code(err) != "not_found" {
		t.Fatalf("no-org caller: %v", err)
	}
}

func TestRunChecksRelaysEachRegion(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	m, err := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("Homepage"), Target: ptr("https://example.com")})
	if err != nil {
		t.Fatal(err)
	}
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE monitors SET next_run_at = now() - interval '5 seconds'`)
		return err
	})
	e.prober.fail["us-east4"] = true
	if err := e.s.RunChecks(ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.prober.calls) != 2 {
		t.Fatalf("probe calls %v", e.prober.calls)
	}
	var results []map[string]any
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		rows, _ := tx.Query(ctx, `SELECT payload FROM outbox WHERE event = $1 ORDER BY id`, bus.EventSyntheticResult)
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			_ = rows.Scan(&raw)
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			results = append(results, p)
		}
		return nil
	})
	missing := 0
	for _, r := range results {
		if r["missing"] == true {
			missing++
		}
	}
	if len(results) != 2 || missing != 1 {
		t.Fatalf("results %v", results)
	}
	// #402: the answered result is staged, not sent; the flush delivers it.
	if len(e.results.sent) != 0 {
		t.Fatalf("results sent before flush: %d", len(e.results.sent))
	}
	var staged int
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM check_staging WHERE monitor_id = $1`, m.ID).Scan(&staged)
	})
	if staged != 1 {
		t.Fatalf("staged rows = %d; want 1", staged)
	}
	if err := e.s.FlushStaged(ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.results.sent) != 1 {
		t.Fatalf("telemetry after flush = %d; want 1", len(e.results.sent))
	}
	staged = -1
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM check_staging WHERE monitor_id = $1`, m.ID).Scan(&staged)
	})
	if staged != 0 {
		t.Fatalf("staged rows after flush = %d; want 0", staged)
	}
	got, _ := e.s.GetMonitor(ctx, c, m.ID)
	if got.LastCheckedAt == nil || got.LastResponseTimeMs == nil || *got.LastResponseTimeMs != 123 {
		t.Fatalf("last check not recorded: %+v", got)
	}
	e.prober.calls = nil
	if err := e.s.RunChecks(ctx); err != nil || len(e.prober.calls) != 0 {
		t.Fatalf("a second pass re-ran the same slot: %v %v", err, e.prober.calls)
	}
}

// TestFlushStagedRetainsRowsOnFailure (#402 safety): a failed send releases
// the leases and keeps the rows staged; an empty tray sends nothing; a
// successful flush delivers once and empties the tray.
func TestFlushStagedRetainsRowsOnFailure(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	m, err := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("Homepage"), Target: ptr("https://example.com")})
	if err != nil {
		t.Fatal(err)
	}
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE monitors SET next_run_at = now() - interval '5 seconds'`)
		return err
	})
	if err := e.s.RunChecks(ctx); err != nil {
		t.Fatal(err)
	}
	countStaged := func() int {
		var n int
		_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM check_staging WHERE monitor_id = $1`, m.ID).Scan(&n)
		})
		return n
	}
	// Flush explicitly to a known state and assert it succeeded (a swallowed
	// error here previously hid the empty-endpoint flush guard, audit B-1).
	if err := e.s.FlushStaged(ctx); err != nil {
		t.Fatal(err)
	}
	if got := countStaged(); got != 0 {
		t.Fatalf("staged after first flush = %d; want 0", got)
	}
	// Stage another pass.
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE monitors SET next_run_at = now() - interval '5 seconds'`)
		return err
	})
	if err := e.s.RunChecks(ctx); err != nil {
		t.Fatal(err)
	}
	e.results.setFail(true)
	if err := e.s.FlushStaged(ctx); err == nil {
		t.Fatal("flush with a failing collector must error")
	}
	if got := countStaged(); got == 0 {
		t.Fatal("rows were deleted after a failed flush; want retained for retry")
	}
	e.results.setFail(false)
	if err := e.s.FlushStaged(ctx); err != nil {
		t.Fatal(err)
	}
	if got := countStaged(); got != 0 {
		t.Fatalf("staged after retry = %d; want 0", got)
	}
	// Empty tray: no further Send calls.
	calls := e.results.sendCalls()
	if err := e.s.FlushStaged(ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.results.sendCalls(); got != calls {
		t.Fatalf("empty-tray flush called Send: calls %d -> %d", calls, got)
	}
}

// TestFlushStagedLeaseOwnerFencing (#402 audit): a flusher whose lease lapsed
// cannot release, delete, or aggregate rows a later flusher owns.
func TestFlushStagedLeaseOwnerFencing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	m, err := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("Homepage"), Target: ptr("https://example.com")})
	if err != nil {
		t.Fatal(err)
	}
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE monitors SET next_run_at = now() - interval '5 seconds'`)
		return err
	})
	e.prober.fail["us-east4"] = true
	if err := e.s.RunChecks(ctx); err != nil {
		t.Fatal(err)
	}

	claim := func(owner string) []repository.StagedResult {
		var out []repository.StagedResult
		if err := e.db.AsSystem(ctx, func(tx pgx.Tx) (err error) {
			out, err = repository.ClaimStaged(ctx, tx, 10, time.Minute, owner)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := claim("owner-a")
	if len(first) != 1 {
		t.Fatalf("first claim = %d rows; want 1", len(first))
	}
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE check_staging SET leased_until = now() - interval '1 second'`)
		return err
	})
	second := claim("owner-b")
	if len(second) != 1 || second[0].ID != first[0].ID {
		t.Fatalf("second claim = %+v; want the same row", second)
	}
	ids := []int64{first[0].ID}

	if err := e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		return repository.ReleaseStaged(ctx, tx, ids, "owner-a")
	}); err != nil {
		t.Fatal(err)
	}
	var owner string
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT lease_owner FROM check_staging WHERE id = $1`, ids[0]).Scan(&owner)
	})
	if owner != "owner-b" {
		t.Fatalf("stale owner cleared lease of %q", owner)
	}

	var staleDelete []repository.StagedResult
	if err := e.db.AsSystem(ctx, func(tx pgx.Tx) (err error) {
		staleDelete, err = repository.DeleteStaged(ctx, tx, ids, "owner-a")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(staleDelete) != 0 {
		t.Fatalf("stale owner deleted %d rows; want 0", len(staleDelete))
	}
	var currentDelete []repository.StagedResult
	if err := e.db.AsSystem(ctx, func(tx pgx.Tx) (err error) {
		currentDelete, err = repository.DeleteStaged(ctx, tx, ids, "owner-b")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(currentDelete) != 1 {
		t.Fatalf("current owner deleted %d rows; want 1", len(currentDelete))
	}
	var staged int
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM check_staging WHERE monitor_id = $1`, m.ID).Scan(&staged)
	})
	if staged != 0 {
		t.Fatalf("staged rows = %d; want 0", staged)
	}
}

func transition(m *model.Monitor, org string, seq int, from, to string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"id": uuid.NewString(), "monitor_id": m.ID, "org_id": org, "seq": seq, "from": from, "to": to,
		"cause": "timeout", "at": time.Now().UTC(), "regions": map[string]bool{"us-central1": false}, "consecutive_failures": 3})
	return raw
}

func TestTransitionsOpenAndCloseIncidents(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	m, _ := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("Homepage"), Target: ptr("https://example.com")})

	down := transition(m, c.OrgID, 1, "pending", "down")
	for range 2 { // a redelivery changes nothing
		if err := e.s.OnTransition(ctx, down); err != nil {
			t.Fatal(err)
		}
	}
	incidents, _ := e.s.ListIncidents(ctx, c)
	if len(incidents) != 1 || incidents[0].Key != "INC-1" || incidents[0].Source != "monitor" || incidents[0].Status != "investigating" {
		t.Fatalf("incidents %+v", incidents)
	}
	got, _ := e.s.GetMonitor(ctx, c, m.ID)
	if got.Status != "down" || got.ConsecutiveFailures != 3 {
		t.Fatalf("status not materialized: %+v", got)
	}
	// An older transition arriving late doesn't roll the status back.
	if err := e.s.OnTransition(ctx, transition(m, c.OrgID, 0+1, "pending", "up")); err != nil {
		t.Fatal(err)
	}
	if err := e.s.OnTransition(ctx, transition(m, c.OrgID, 2, "down", "up")); err != nil {
		t.Fatal(err)
	}
	inc, _ := e.s.GetIncident(ctx, c, incidents[0].ID)
	if inc.Status != "resolved" || inc.ResolvedAt == nil {
		t.Fatalf("incident not closed: %+v", inc)
	}
	tl, _ := e.s.Timeline(ctx, c, inc.ID)
	if len(tl) != 2 {
		t.Fatalf("timeline %+v", tl)
	}
	pm, created, err := e.s.SavePostmortem(ctx, c, inc.ID, service.PostmortemInput{Author: "Ada", Impact: ptr("Down 5m"),
		RootCause: ptr("DNS"), ActionItems: []string{"Add a second resolver", " "}})
	if err != nil || !created || len(pm.ActionItems) != 1 || len(pm.Timeline) != 2 {
		t.Fatalf("postmortem: %v %+v", err, pm)
	}
	if got, err := e.s.GetPostmortem(ctx, c, inc.ID); err != nil || got.RootCause != "DNS" {
		t.Fatalf("postmortem read: %v", err)
	}
}

func TestDeliveriesDriveTheFeedAndChannelHealth(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	ch, err := e.s.CreateChannel(ctx, c, service.ChannelInput{Kind: "webhook", Target: "https://hooks.example.com/x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.CreateRule(ctx, c, service.RuleInput{Name: ptr("Down"), Signal: ptr("uptime"), Thresholds: &model.Thresholds{Crit: 1},
		Notify: &model.Notify{ChannelIDs: []string{ch.ID}}}); code(err) != "channel_unverified" {
		t.Fatalf("rule on an unverified channel: %v", err)
	}
	if _, err := e.s.VerifyChannel(ctx, c, ch.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.VerifyChannel(ctx, c, ch.ID); code(err) != "rate_limited" {
		t.Fatalf("second verify: %v", err)
	}
	deliver := func(kind, state string) {
		raw, _ := json.Marshal(map[string]any{"id": uuid.NewString(), "org_id": c.OrgID, "kind": kind, "channel_id": ch.ID, "state": state,
			"attempts": 4, "at": time.Now().UTC(), "sev": "sev1", "monitor_name": "Homepage", "message": "Homepage is down"})
		if err := e.s.OnDelivery(ctx, raw); err != nil {
			t.Fatal(err)
		}
	}
	deliver("verify", "delivered")
	got, _ := e.s.GetChannel(ctx, c, ch.ID)
	if got.Health != "verified" {
		t.Fatalf("verify: %+v", got)
	}
	for range 5 {
		deliver("alert", "failed")
	}
	got, _ = e.s.GetChannel(ctx, c, ch.ID)
	if got.Health != "degraded" || got.FailureNote == "" {
		t.Fatalf("five failures: %+v", got)
	}
	deliver("alert", "delivered")
	got, _ = e.s.GetChannel(ctx, c, ch.ID)
	if got.Health != "verified" {
		t.Fatalf("recovered: %+v", got)
	}
	feed, _ := e.s.AlertFeed(ctx, c)
	if len(feed) != 6 {
		t.Fatalf("feed has %d rows", len(feed))
	}
}

type sender struct {
	p    *bus.Producer
	sent []kgo.Message
	fail error         // Write answers with it when set
	pool *pgxpool.Pool // when set, a Write while a connection is held fails the test
	t    *testing.T
	// stall, when set, makes Write signal on entered and wait for stall to close.
	stall   chan struct{}
	entered chan struct{}
}

func TestWebhookChannelCreateAndRotateSecret(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")

	created, err := e.s.CreateChannel(ctx, c, service.ChannelInput{Kind: "webhook", Target: "https://hooks.example.com/x"})
	if err != nil {
		t.Fatal(err)
	}
	if created.SigningSecret == "" {
		t.Fatal("expected signing_secret on create")
	}

	got, err := e.s.GetChannel(ctx, c, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SigningSecret != "" {
		t.Fatalf("get leaked signing_secret: %q", got.SigningSecret)
	}

	list, err := e.s.ListChannels(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range list {
		if ch.SigningSecret != "" {
			t.Fatalf("list leaked signing_secret for %s", ch.ID)
		}
	}

	if _, err := e.s.InviteMember(ctx, c, "viewer@example.com", "viewer"); err != nil {
		t.Fatal(err)
	}
	viewer := e.signIn(t, "viewer@example.com")
	if _, err := e.s.RotateChannelSecret(ctx, viewer, created.ID); code(err) != "forbidden" {
		t.Fatalf("viewer rotate: %v", err)
	}

	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE channels SET health = 'verified', verified_once = true, verify_requested_at = now(), consecutive_failures = 3, failure_note = 'boom' WHERE id = $1`, created.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rotated, err := e.s.RotateChannelSecret(ctx, c, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.SigningSecret == "" {
		t.Fatal("expected signing_secret on rotate")
	}
	if rotated.SigningSecret == created.SigningSecret {
		t.Fatal("rotate returned same secret")
	}
	if rotated.Health != "unverified" {
		t.Fatalf("rotate should reset verification: health=%q", rotated.Health)
	}
	var stored string
	var health string
	var verifiedOnce bool
	var verifyRequestedAt *time.Time
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT secret, health, verified_once, verify_requested_at FROM channels WHERE id = $1`, created.ID).
			Scan(&stored, &health, &verifiedOnce, &verifyRequestedAt)
	}); err != nil {
		t.Fatal(err)
	}
	if stored != rotated.SigningSecret {
		t.Fatalf("stored secret not rotated: got %q want %q", stored, rotated.SigningSecret)
	}
	if stored == created.SigningSecret {
		t.Fatal("stored secret unchanged after rotate")
	}
	if health != "unverified" || verifiedOnce || verifyRequestedAt != nil {
		t.Fatalf("rotate should clear verification state: health=%q verified_once=%v verify_requested_at=%v", health, verifiedOnce, verifyRequestedAt)
	}

	supplied, err := e.s.CreateChannel(ctx, c, service.ChannelInput{Kind: "webhook", Target: "https://hooks.example.com/supplied", Secret: "caller-supplied-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if supplied.SigningSecret != "caller-supplied-secret" {
		t.Fatalf("caller-supplied secret not returned once: %q", supplied.SigningSecret)
	}

	email, err := e.s.CreateChannel(ctx, c, service.ChannelInput{Kind: "email", Target: "ops@example.com", Secret: "should-not-leak"})
	if err != nil {
		t.Fatal(err)
	}
	if email.SigningSecret != "" {
		t.Fatalf("email channel should not return signing_secret: %q", email.SigningSecret)
	}
	if _, err := e.s.RotateChannelSecret(ctx, c, email.ID); code(err) != "bad_shape" {
		t.Fatalf("rotate email: %v", err)
	}
	if _, err := e.s.RotateChannelSecret(ctx, c, "00000000-0000-0000-0000-000000000000"); code(err) != "not_found" {
		t.Fatalf("rotate missing: %v", err)
	}

	other := e.withOrg(t, "other@example.com", "Other")
	if _, err := e.s.RotateChannelSecret(ctx, other, created.ID); code(err) != "not_found" {
		t.Fatalf("cross-org rotate: %v", err)
	}
}

func (s *sender) Message(ctx context.Context, event, key, requestID string, data json.RawMessage) (kgo.Message, error) {
	return s.p.Message(ctx, event, key, requestID, data)
}

func (s *sender) Write(_ context.Context, msgs ...kgo.Message) error {
	if s.pool != nil && s.pool.Stat().AcquiredConns() != 0 {
		s.t.Errorf("kafka write while %d pooled connection(s) are held", s.pool.Stat().AcquiredConns())
	}
	if s.stall != nil {
		s.entered <- struct{}{}
		<-s.stall
	}
	if s.fail != nil {
		return s.fail
	}
	s.sent = append(s.sent, msgs...)
	return nil
}

func TestOutboxPublishesValidMessagesAndSnapshots(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	key, err := e.s.CreateKey(ctx, c, service.KeyInput{Kind: "ingestion_token", Name: "prod", Scope: "otlp"})
	if err != nil || !strings.HasPrefix(key.Key, "uk_live_") {
		t.Fatalf("key: %v %+v", err, key)
	}
	m, _ := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("Homepage"), Target: ptr("https://example.com")})
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE monitors SET next_run_at = now() - interval '1 second'`)
		return err
	})
	if err := e.s.RunChecks(ctx); err != nil {
		t.Fatal(err)
	}
	contract, err := bus.LoadContract()
	if err != nil {
		t.Fatal(err)
	}
	producer, _ := bus.NewProducer(bus.Config{Brokers: []string{"localhost:1"}}, contract, e.blobs)
	snd := &sender{p: producer}
	pub := &outbox.Publisher{DB: e.db, Producer: snd, Store: e.blobs, Interval: time.Second, Now: time.Now}
	for {
		n, err := pub.PublishBatch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	events := map[string]int{}
	for _, msg := range snd.sent {
		var env bus.Envelope
		_ = json.Unmarshal(msg.Value, &env)
		events[env.Type]++
		if env.DataRef == nil {
			t.Fatalf("%s went inline", env.Type)
		}
	}
	if events[bus.EventSyntheticResult] != 2 || events[bus.EventConfigChanged] == 0 {
		t.Fatalf("published %v", events)
	}
	keys, _, err := snapshot.Read[snapshot.IngestKey](ctx, e.blobs, snapshot.KindIngestKeys)
	if err != nil || len(keys) != 1 || keys[0].Hash != service.HashKey(key.Key) || keys[0].OrgID != c.OrgID {
		t.Fatalf("ingest key snapshot: %v %+v", err, keys)
	}
	mons, _, _ := snapshot.Read[snapshot.Monitor](ctx, e.blobs, snapshot.KindMonitors)
	if len(mons) != 1 || mons[0].ID != m.ID || mons[0].MinFailingRegions != 2 {
		t.Fatalf("monitor snapshot %+v", mons)
	}
	// Rotation keeps the old hash for 24 h; revocation drops the key.
	rotated, _ := e.s.RotateKey(ctx, c, key.ID)
	if rotated.Status != "rotation_grace" || rotated.Key == key.Key {
		t.Fatalf("rotate %+v", rotated)
	}
	if err := e.s.RevokeKey(ctx, c, key.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.s.RevokeKey(ctx, c, key.ID); code(err) != "already_revoked" {
		t.Fatalf("double revoke: %v", err)
	}
}

func TestPublicStatusPage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	m, _ := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("API"), Target: ptr("https://api.example.com")})
	if _, err := e.s.SaveStatusPage(ctx, c, model.StatusPageConfig{Name: "Acme status", Slug: "Bad Slug"}); code(err) != "invalid_slug" {
		t.Fatalf("slug: %v", err)
	}
	if _, err := e.s.SaveStatusPage(ctx, c, model.StatusPageConfig{Name: "Acme status", Slug: "acme",
		Components: []model.StatusComponentConfig{{ID: "draft_1", Name: "API", MonitorID: &m.ID}}}); err != nil {
		t.Fatal(err)
	}
	other := e.withOrg(t, "bob@example.com", "Bobco")
	if _, err := e.s.SaveStatusPage(ctx, other, model.StatusPageConfig{Name: "Bob", Slug: "acme"}); code(err) != "slug_taken" {
		t.Fatalf("slug taken: %v", err)
	}
	_ = e.s.OnTransition(ctx, transition(m, c.OrgID, 1, "pending", "down"))
	page, err := e.s.PublicStatusPage(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if page.Overall != "major_outage" || len(page.Components) != 1 || page.Components[0].UptimePct == nil || len(page.Incidents) != 1 {
		t.Fatalf("page %+v", page)
	}
	if _, err := e.s.PublicStatusPage(ctx, "nope"); code(err) != "not_found" {
		t.Fatalf("unknown slug: %v", err)
	}
}

// #406: bars are written per monitor at each flush and the public page
// reads them from Postgres; with ClickHouse (telemetry) unreachable the
// last good bars still show, and no seed call is made once a snapshot
// exists.
func TestPublicStatusPageBarsFromPostgresWithoutTelemetry(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "bars@example.com", "Barsco")
	m, err := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("API"), Target: ptr("https://api.example.com")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.SaveStatusPage(ctx, c, model.StatusPageConfig{Name: "Bars", Slug: "bars",
		Components: []model.StatusComponentConfig{{ID: "draft_1", Name: "API", MonitorID: &m.ID}}}); err != nil {
		t.Fatal(err)
	}
	// One answered pass, then flush: the flush tx must write the snapshot.
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE monitors SET next_run_at = now() - interval '5 seconds'`)
		return err
	})
	if err := e.s.RunChecks(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.s.FlushStaged(ctx); err != nil {
		t.Fatal(err)
	}
	// ClickHouse away now: the page must still show the stored bars and
	// make no telemetry call at all for a monitor that has a snapshot.
	e.telemetry.setUptimeErr(errors.New("clickhouse unreachable"))
	before := e.telemetry.uptimeCalls()
	page, err := e.s.PublicStatusPage(ctx, "bars")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Components) != 1 {
		t.Fatalf("components = %d; want 1", len(page.Components))
	}
	comp := page.Components[0]
	if len(comp.Days) != 90 {
		t.Fatalf("strip length = %d; want 90 days", len(comp.Days))
	}
	today := time.Now().UTC().Format("2006-01-02")
	foundToday := false
	for _, d := range comp.Days {
		if d.Date == today {
			foundToday = true
			// Both fake probe regions answered OK, so today must be 100%.
			if d.UptimePct == nil || *d.UptimePct != 100 {
				t.Fatalf("today pct = %v; want 100", d.UptimePct)
			}
		}
	}
	if !foundToday {
		t.Fatalf("bars missing today %s", today)
	}
	// The fake prober answers TotalMs 123 in both regions: the flushed
	// ok_total_ms latencies must surface as p95 123 (whole path).
	if comp.P95Ms == nil || *comp.P95Ms != 123 {
		t.Fatalf("p95 = %v; want 123 from flushed latencies", comp.P95Ms)
	}
	if got := e.telemetry.uptimeCalls(); got != before {
		t.Fatalf("telemetry called %d times with a stored snapshot; want 0", got-before)
	}
}

// #406 (reviewer blocking): an all-failed minute bucket has no passing
// latencies; folding it must not send a nil ok_total_ms (SQL NULL) into
// the NOT NULL column, which would roll back the whole flush finalize.
func TestRecordFlushAggregatesAllFailedBucket(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "down@example.com", "Downco")
	m, err := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("API"), Target: ptr("https://api.example.com")})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	rows := []repository.StagedResult{
		{TickID: "f1", MonitorID: m.ID, OrgID: c.OrgID, Region: "us-central1", ScheduledAt: base, CheckedAt: base.Add(time.Second), OK: false},
		{TickID: "f2", MonitorID: m.ID, OrgID: c.OrgID, Region: "us-east4", ScheduledAt: base, CheckedAt: base.Add(time.Second), OK: false},
	}
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return repository.RecordFlushAggregates(ctx, tx, rows)
	}); err != nil {
		t.Fatalf("all-failed bucket fold: %v", err)
	}
	checks, passing, err := e.s.CheckSLICounts(ctx, c.OrgID, m.ID, base, base.Add(time.Minute))
	if err != nil || checks != 2 || passing != 0 {
		t.Fatalf("counts = %d/%d (err %v); want 2/0", checks, passing, err)
	}
	// The latency array is stored (never NULL) and empty when all failed.
	var n int
	var isNull bool
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT ok_total_ms IS NULL, coalesce(array_length(ok_total_ms,1),0)
			FROM check_agg_minute WHERE org_id = $1 AND monitor_id = $2`, c.OrgID, m.ID).Scan(&isNull, &n)
	}); err != nil {
		t.Fatal(err)
	}
	if isNull || n != 0 {
		t.Fatalf("ok_total_ms null=%v len=%d; want non-null empty", isNull, n)
	}
}

// #406 seed path: a monitor with checks but no snapshot yet (history
// predating the flush snapshots) is seeded from telemetry on
// first view (failed attempts retry), then served from Postgres.
func TestPublicStatusPageSeedsBarsOnce(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "seed@example.com", "Seedco")
	m, err := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("API"), Target: ptr("https://api.example.com")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.SaveStatusPage(ctx, c, model.StatusPageConfig{Name: "Seed", Slug: "seed",
		Components: []model.StatusComponentConfig{{ID: "draft_1", Name: "API", MonitorID: &m.ID}}}); err != nil {
		t.Fatal(err)
	}
	// No flush ran, so no snapshot exists: first view seeds from the fake.
	// Give the fake a recognizable strip via its default 99.5 pct.
	page, err := e.s.PublicStatusPage(ctx, "seed")
	if err != nil {
		t.Fatal(err)
	}
	if page.Components[0].UptimePct == nil || *page.Components[0].UptimePct != 99.5 {
		t.Fatalf("seeded pct = %v; want 99.5", page.Components[0].UptimePct)
	}
	if len(page.Components[0].Days) != 90 {
		t.Fatalf("seeded strip = %d days; want 90", len(page.Components[0].Days))
	}
	if n := e.telemetry.uptimeCalls(); n != 1 {
		t.Fatalf("seed calls = %d; want 1", n)
	}
	e.telemetry.setUptimeErr(errors.New("clickhouse unreachable"))
	page, err = e.s.PublicStatusPage(ctx, "seed")
	if err != nil {
		t.Fatal(err)
	}
	if page.Components[0].UptimePct == nil || *page.Components[0].UptimePct != 99.5 {
		t.Fatalf("post-seed pct = %v; want stored 99.5", page.Components[0].UptimePct)
	}
	if len(page.Components[0].Days) != 90 {
		t.Fatalf("post-seed strip = %d days; want stored 90", len(page.Components[0].Days))
	}
	if n := e.telemetry.uptimeCalls(); n != 1 {
		t.Fatalf("telemetry calls after seed = %d; want still 1", n)
	}
}

// #406 audit round-1 blocking: the first flush after a seed must not
// destroy seeded history. Days before the earliest Postgres bucket keep
// their seeded values; Postgres wins from its earliest day onward.
func TestRefreshStatusBarsMergesSeededHistory(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "merge@example.com", "Mergeco")
	m, err := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("API"), Target: ptr("https://api.example.com")})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(24 * time.Hour)
	seedPct := 88.0
	seedDays := make([]model.UptimeDay, 90)
	for i := range seedDays {
		p := seedPct
		seedDays[i] = model.UptimeDay{Date: now.AddDate(0, 0, i-89).Format("2006-01-02"), UptimePct: &p}
	}
	seed := map[string]repository.StatusBar{m.ID: {Days: seedDays, UptimePct: &seedPct}}
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return repository.SaveStatusBars(ctx, tx, c.OrgID, seed, now)
	}); err != nil {
		t.Fatal(err)
	}
	// One passing check today (Postgres data starts today) — no flush
	// needed: compute scans staged rows too, so stage it directly.
	row := repository.StagedResult{TickID: "mg1", MonitorID: m.ID, OrgID: c.OrgID, Region: "us-central1",
		ScheduledAt: now.Add(time.Minute), CheckedAt: now.Add(time.Minute), OK: true, TotalMs: 42}
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return repository.StageResults(ctx, tx, []repository.StagedResult{row})
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return repository.RefreshStatusBars(ctx, tx, c.OrgID, []string{m.ID}, now.Add(time.Hour))
	}); err != nil {
		t.Fatal(err)
	}
	var merged map[string]repository.StatusBar
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		var err error
		merged, err = repository.StatusBars(ctx, tx, c.OrgID, []string{m.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	bar := merged[m.ID]
	if len(bar.Days) != 90 {
		t.Fatalf("merged strip = %d days; want 90", len(bar.Days))
	}
	// 89 days ago: seeded 88 survives (before earliest Postgres day=today).
	if d := bar.Days[0]; d.UptimePct == nil || *d.UptimePct != 88 {
		t.Fatalf("oldest day pct = %v; want seeded 88", d.UptimePct)
	}
	// Today: Postgres wins (the one staged passing check).
	last := bar.Days[len(bar.Days)-1]
	if last.UptimePct == nil || *last.UptimePct != 100 {
		t.Fatalf("today pct = %v; want Postgres 100", last.UptimePct)
	}
	if bar.P95Ms == nil || *bar.P95Ms != 42 {
		t.Fatalf("p95 = %v; want 42 (staged latency path)", bar.P95Ms)
	}
}

// #406 audit: the refresh monotonic guard and the seed DO NOTHING both
// refuse to regress a fresher snapshot.
func TestStatusBarUpsertGuards(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "guard@example.com", "Guardco")
	m, err := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("API"), Target: ptr("https://api.example.com")})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	mk := func(pct float64) map[string]repository.StatusBar {
		p := pct
		return map[string]repository.StatusBar{m.ID: {Days: []model.UptimeDay{{Date: "2026-01-01", UptimePct: &p}}, UptimePct: &p}}
	}
	// Fresh snapshot at T+1h.
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return repository.SaveStatusBars(ctx, tx, c.OrgID, mk(50), now.Add(time.Hour))
	}); err != nil {
		t.Fatal(err)
	}
	// A seed arriving later (computed earlier) must not clobber it.
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return repository.SaveStatusBars(ctx, tx, c.OrgID, mk(99), now)
	}); err != nil {
		t.Fatal(err)
	}
	// A stale refresh (computed_at earlier) must not regress it either.
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return repository.RefreshStatusBars(ctx, tx, c.OrgID, []string{m.ID}, now)
	}); err != nil {
		t.Fatal(err)
	}
	var out map[string]repository.StatusBar
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		var err error
		out, err = repository.StatusBars(ctx, tx, c.OrgID, []string{m.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if out[m.ID].UptimePct == nil || *out[m.ID].UptimePct != 50 {
		t.Fatalf("pct = %v; want untouched fresh 50", out[m.ID].UptimePct)
	}
}

func authUser(email string) auth.User {
	return auth.User{Email: email, Name: strings.Split(email, "@")[0]}
}
