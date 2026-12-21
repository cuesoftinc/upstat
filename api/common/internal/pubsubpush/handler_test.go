package pubsubpush

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/cuesoftinc/upstat/api/common/contract"
	"github.com/cuesoftinc/upstat/api/common/internal/jobs"
	"github.com/cuesoftinc/upstat/api/common/pkg/bus"
)

const (
	audience = "https://common.example"
	invoker  = "push@example.iam.gserviceaccount.com"
)

type fakeVerifier struct {
	claims *jobs.Claims
	err    error
}

func (f fakeVerifier) Verify(context.Context, string, string) (*jobs.Claims, error) {
	return f.claims, f.err
}

func example(t *testing.T, event string) []byte {
	t.Helper()
	names, _ := fs.Glob(contract.Schemas, "examples/*.json")
	for _, name := range names {
		raw, _ := contract.Schemas.ReadFile(name)
		var env bus.Envelope
		_ = json.Unmarshal(raw, &env)
		if env.Type == event {
			return raw
		}
	}
	t.Fatalf("no example for %s", event)
	return nil
}

func push(envelope []byte) []byte {
	body, _ := json.Marshal(map[string]any{
		"message":      map[string]any{"data": base64.StdEncoding.EncodeToString(envelope), "messageId": "1", "attributes": map[string]string{"type": "x"}},
		"subscription": "projects/p/subscriptions/upstat-common-results",
	})
	return body
}

func setup(t *testing.T, h bus.Handler, v jobs.TokenVerifier) (Handler, *atomic.Int32) {
	t.Helper()
	c, err := bus.LoadContract()
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	router := bus.NewRouter(bus.TopicResults, map[string]bus.Handler{bus.EventTransition: func(ctx context.Context, d json.RawMessage) error {
		calls.Add(1)
		return h(ctx, d)
	}}, nil, c, nil)
	return Handler{Verifier: v, Audience: audience, InvokerEmail: invoker, Route: router}, &calls
}

func good() jobs.TokenVerifier {
	return fakeVerifier{claims: &jobs.Claims{Email: invoker, EmailVerified: true}}
}

func do(h http.Handler, ctx context.Context, auth string, body []byte) int {
	req := httptest.NewRequest(http.MethodPost, Path, bytes.NewReader(body)).WithContext(ctx)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func ok(context.Context, json.RawMessage) error { return nil }

func TestAuthRejectsWithoutTheRightToken(t *testing.T) {
	body := push(example(t, bus.EventTransition))
	cases := []struct {
		name, auth string
		v          jobs.TokenVerifier
		want       int
	}{
		{"no token", "", good(), http.StatusUnauthorized},
		{"bad token", "Bearer t", fakeVerifier{err: errors.New("wrong audience")}, http.StatusUnauthorized},
		{"other account", "Bearer t", fakeVerifier{claims: &jobs.Claims{Email: "x@example.com", EmailVerified: true}}, http.StatusForbidden},
		{"unverified email", "Bearer t", fakeVerifier{claims: &jobs.Claims{Email: invoker}}, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, calls := setup(t, ok, tc.v)
			if got := do(h, context.Background(), tc.auth, body); got != tc.want || calls.Load() != 0 {
				t.Fatalf("status %d, handler ran %d times; want %d and 0", got, calls.Load(), tc.want)
			}
		})
	}
}

func TestUnconfiguredFailsClosed(t *testing.T) {
	h, calls := setup(t, ok, good())
	h.Audience = ""
	if got := do(h, context.Background(), "Bearer t", push(example(t, bus.EventTransition))); got != http.StatusServiceUnavailable || calls.Load() != 0 {
		t.Fatalf("status %d, handler ran %d times; want 503 and 0", got, calls.Load())
	}
}

func TestAcknowledgesWhatKafkaWouldCommit(t *testing.T) {
	cases := []struct {
		name      string
		body      []byte
		wantCalls int32
	}{
		{"handled", push(example(t, bus.EventTransition)), 1},
		{"contract violation", push([]byte(`{"type":"upstat.monitor.transition","version":"1.0","id":"c0ffee00-0000-4000-8000-000000000001","produced_at":"2026-10-28T12:00:00Z","data":{"nonsense":true}}`)), 0},
		{"unknown type", push([]byte(`{"type":"acme.import.ready"}`)), 0},
		{"another lane's type", push(example(t, bus.EventSyntheticResult)), 0},
		{"body is not JSON", []byte(`not json`), 0},
		{"data is not base64", []byte(`{"message":{"data":"@@@"}}`), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, calls := setup(t, ok, good())
			if got := do(h, context.Background(), "Bearer t", tc.body); got != http.StatusNoContent || calls.Load() != tc.wantCalls {
				t.Fatalf("status %d, handler ran %d times; want 204 and %d", got, calls.Load(), tc.wantCalls)
			}
		})
	}
}

// Only work cut short is answered 5xx, so Pub/Sub redelivers it.
func TestAnswers5xxOnlyWhenTheContextEndsMidWork(t *testing.T) {
	failing := func(context.Context, json.RawMessage) error { return errors.New("db away") }
	body := push(example(t, bus.EventTransition))

	t.Run("request cancelled", func(t *testing.T) {
		h, _ := setup(t, failing, good())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if got := do(h, ctx, "Bearer t", body); got != http.StatusServiceUnavailable {
			t.Fatalf("status %d; want 503", got)
		}
	})
	t.Run("process shutting down", func(t *testing.T) {
		shutdown, stop := context.WithCancel(context.Background())
		h, _ := setup(t, func(ctx context.Context, _ json.RawMessage) error {
			stop()
			<-ctx.Done()
			return ctx.Err()
		}, good())
		h.Shutdown = shutdown
		if got := do(h, context.Background(), "Bearer t", body); got != http.StatusServiceUnavailable {
			t.Fatalf("status %d; want 503", got)
		}
	})
}
