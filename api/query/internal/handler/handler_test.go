package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cuesoftinc/upstat/api/common/pkg/httpx"
	"github.com/cuesoftinc/upstat/api/common/pkg/session"
	"github.com/cuesoftinc/upstat/api/common/pkg/snapshot"
	"github.com/cuesoftinc/upstat/api/common/pkg/store"
	"github.com/cuesoftinc/upstat/api/query/internal/telemetry"
)

type noRows struct{}

func (noRows) Rows(context.Context, string, string, map[string]string) ([]map[string]any, error) {
	return nil, nil
}

type uptimeRecorder struct {
	mu    sync.Mutex
	calls []map[string]string
}

func (r *uptimeRecorder) Rows(_ context.Context, _, _ string, params map[string]string) ([]map[string]any, error) {
	copied := make(map[string]string, len(params))
	for k, v := range params {
		copied[k] = v
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, copied)
	return nil, nil
}

func (r *uptimeRecorder) snapshot() []map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]string(nil), r.calls...)
}

// TestErrorEnvelopeForFallbackAndUnauthorized covers the responses that
// bypass the handlers: the mux fallback (unknown route and wrong method) and
// the session middleware's rejection.
func TestErrorEnvelopeForFallbackAndUnauthorized(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	session.ConfigureSession(session.SessionSettings{CookieName: "sess"})
	mux := http.NewServeMux()
	New(nil, nil, Internal{}).Register(mux)
	fallback := httpx.JSONFallback(mux)

	cases := []struct {
		name, method, path string
		status             int
		body, allow        string
	}{
		{"unknown route", http.MethodGet, "/v1/no-such-route", http.StatusNotFound,
			`{"error":{"code":"not_found","message":"Not found","details":{}}}` + "\n", ""},
		{"anonymous", http.MethodGet, "/v1/services", http.StatusUnauthorized,
			`{"error":{"code":"unauthorized","message":"Authentication required","details":{}}}` + "\n", ""},
		{"wrong method", http.MethodDelete, "/v1/logs", http.StatusMethodNotAllowed,
			`{"error":{"code":"method_not_allowed","message":"Method not allowed","details":{}}}` + "\n", "GET"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			fallback.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", got)
			}
			if got := rec.Body.String(); got != tc.body {
				t.Errorf("body = %q, want %q", got, tc.body)
			}
			if tc.allow != "" && !strings.Contains(rec.Header().Get("Allow"), tc.allow) {
				t.Errorf("Allow = %q, want it to contain %q", rec.Header().Get("Allow"), tc.allow)
			}
		})
	}
}

func TestUptimeDaysParsing(t *testing.T) {
	if got, ok := uptimeDays("", false); !ok || got != telemetry.DefaultUptimeDays {
		t.Fatalf("omitted days = (%d, %v), want (%d, true)", got, ok, telemetry.DefaultUptimeDays)
	}
	valid := []struct {
		raw  string
		want int
	}{
		{"1", 1},
		{"400", telemetry.MaxUptimeDays},
		{"401", telemetry.MaxUptimeDays},
		{"999999999999", telemetry.MaxUptimeDays},
		{"999999999999999999999999999999", telemetry.MaxUptimeDays},
	}
	for _, tc := range valid {
		got, ok := uptimeDays(tc.raw, true)
		if !ok || got != tc.want {
			t.Errorf("uptimeDays(%q) = (%d, %v), want (%d, true)", tc.raw, got, ok, tc.want)
		}
	}
	for _, raw := range []string{"", "abc", "0", "-1", "-999999999999999999999999"} {
		if got, ok := uptimeDays(raw, true); ok {
			t.Errorf("uptimeDays(%q) = (%d, true), want invalid", raw, got)
		}
	}
}

// TestInternalUptimeDaysValidation pins the boundary contract for #409:
// malformed input is rejected, oversized input is clamped, and omitted input
// keeps the historical 90-day default.
func TestInternalUptimeDaysValidation(t *testing.T) {
	clock := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	firstDay := func(n int) string {
		return clock.AddDate(0, 0, -(n - 1)).Truncate(24 * time.Hour).UTC().Format("2006-01-02 15:04:05.000000000")
	}
	clamped := firstDay(telemetry.MaxUptimeDays)

	cases := []struct {
		name, query string
		status      int
		body        string
		wantFirst   string
		wantCalls   int
	}{
		{"omitted", "", http.StatusOK, "m1", firstDay(telemetry.DefaultUptimeDays), 2},
		{"one day", "&days=1", http.StatusOK, "m1", firstDay(1), 2},
		{"retention ceiling", "&days=400", http.StatusOK, "m1", clamped, 2},
		{"over ceiling", "&days=401", http.StatusOK, "m1", clamped, 2},
		{"huge", "&days=999999999999", http.StatusOK, "m1", clamped, 2},
		{"beyond uint64", "&days=999999999999999999999999999999", http.StatusOK, "m1", clamped, 2},
		{"explicit empty", "&days=", http.StatusBadRequest, "bad_shape", "", 0},
		{"malformed", "&days=abc", http.StatusBadRequest, "bad_shape", "", 0},
		{"zero", "&days=0", http.StatusBadRequest, "bad_shape", "", 0},
		{"negative", "&days=-1", http.StatusBadRequest, "bad_shape", "", 0},
		{"negative overflow", "&days=-999999999999999999999999", http.StatusBadRequest, "bad_shape", "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := &uptimeRecorder{}
			mux := http.NewServeMux()
			New(&telemetry.Service{CH: reader, Now: func() time.Time { return clock }}, nil, Internal{Token: "internal-secret"}).Register(mux)

			req := httptest.NewRequest(http.MethodGet, "/internal/v1/uptime?org_id=o1&monitor_ids=m1"+tc.query, nil)
			req.Header.Set("X-Internal-Token", "internal-secret")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body = %q", rec.Code, tc.status, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.body) {
				t.Errorf("body = %q, want it to contain %q", rec.Body.String(), tc.body)
			}
			if tc.status == http.StatusOK {
				var out map[string]telemetry.UptimeSummary
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					t.Fatalf("decode body: %v", err)
				}
				if _, ok := out["m1"]; !ok {
					t.Errorf("body = %q, want an m1 uptime summary", rec.Body.String())
				}
			}
			calls := reader.snapshot()
			if len(calls) != tc.wantCalls {
				t.Fatalf("telemetry calls = %d, want %d", len(calls), tc.wantCalls)
			}
			if tc.wantFirst != "" {
				if got := calls[0]["f"]; got != tc.wantFirst {
					t.Errorf("first day = %q, want %q", got, tc.wantFirst)
				}
			}
		})
	}
}

// TestRevokedAccessEndsWithinTheMaxAge proves a request re-reads the members
// snapshot once it is older than the max age, with no config event at all.
func TestRevokedAccessEndsWithinTheMaxAge(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	session.SetAccessTTL(time.Hour)
	session.ConfigureSession(session.SessionSettings{CookieName: "sess", AllowedOrigin: func(string) bool { return true }})
	token, err := session.GenerateSessionToken("u1", "ada@example.com", "Ada")
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	blobs := store.NewMemory("p")
	clock := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	grant := snapshot.UserAccess{UserID: "u1", ActiveOrgID: "o1", Memberships: []snapshot.Membership{{OrgID: "o1", Role: "admin"}}}
	if _, err := snapshot.Write(ctx, blobs, snapshot.KindMembers, []snapshot.UserAccess{grant}, clock); err != nil {
		t.Fatal(err)
	}
	access := snapshot.NewAccess(blobs)
	access.SetClock(func() time.Time { return clock })
	if err := access.Load(ctx); err != nil {
		t.Fatal(err)
	}
	api := New(&telemetry.Service{CH: noRows{}, Now: func() time.Time { return clock }}, access, Internal{})
	api.AccessMaxAge = 30 * time.Second
	mux := http.NewServeMux()
	api.Register(mux)
	get := func() int {
		req := httptest.NewRequest(http.MethodGet, "/v1/services", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := get(); code != http.StatusOK {
		t.Fatalf("member status = %d", code)
	}
	if _, err := snapshot.Write(ctx, blobs, snapshot.KindMembers, []snapshot.UserAccess{{UserID: "u1"}}, clock.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(10 * time.Second)
	if code := get(); code != http.StatusOK {
		t.Fatalf("inside the max age the cached grant still holds, got %d", code)
	}
	clock = clock.Add(30 * time.Second)
	if code := get(); code != http.StatusNotFound {
		t.Fatalf("past the max age a revoked member must lose access, got %d", code)
	}
}

// An instance that only serves internal calls has no config event to reload
// its monitor list, so a call past the max age rereads the snapshot: a monitor
// created since startup must resolve in a check: term.
func TestInternalCallRefreshesStaleMonitorList(t *testing.T) {
	ctx := context.Background()
	blobs := store.NewMemory("p")
	clock := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	write := func(items []snapshot.Monitor, at time.Time) {
		if _, err := snapshot.Write(ctx, blobs, snapshot.KindMonitors, items, at); err != nil {
			t.Fatal(err)
		}
	}
	write(nil, clock)
	access := snapshot.NewAccess(blobs)
	access.SetClock(func() time.Time { return clock })
	if err := access.Load(ctx); err != nil {
		t.Fatal(err)
	}
	api := New(&telemetry.Service{CH: noRows{}, Now: func() time.Time { return clock }}, access, Internal{Token: "internal-secret"})
	api.AccessMaxAge = 30 * time.Second
	mux := http.NewServeMux()
	api.Register(mux)
	call := func() {
		req := httptest.NewRequest(http.MethodGet, "/internal/v1/has-data?org_id=o1", nil)
		req.Header.Set("X-Internal-Token", "internal-secret")
		mux.ServeHTTP(httptest.NewRecorder(), req)
	}

	write([]snapshot.Monitor{{ID: "m1", OrgID: "o1", Name: "Homepage"}}, clock.Add(time.Second))
	clock = clock.Add(10 * time.Second)
	call()
	if access.Monitors("o1")["Homepage"] != "" {
		t.Fatal("snapshot reread inside the max age")
	}
	clock = clock.Add(30 * time.Second)
	call()
	if access.Monitors("o1")["Homepage"] != "m1" {
		t.Fatalf("monitors = %v; want the new monitor after the max age", access.Monitors("o1"))
	}
}
