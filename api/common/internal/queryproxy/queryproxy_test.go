package queryproxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cuesoftinc/upstat/api/common/pkg/httpx"
)

func TestRootsMatchContractAndQueryRoutes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "query-roots.json"))
	if err != nil {
		t.Fatalf("read canonical query roots: %v", err)
	}
	var contract struct {
		Roots []string `json:"roots"`
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatalf("parse canonical query roots: %v", err)
	}
	if len(contract.Roots) != len(rootsList) {
		t.Fatalf("canonical roots = %v, queryproxy roots = %v", contract.Roots, rootsList)
	}
	for i, root := range contract.Roots {
		if rootsList[i] != root {
			t.Fatalf("canonical roots = %v, queryproxy roots = %v", contract.Roots, rootsList)
		}
	}

	handlerSource, err := os.ReadFile(filepath.Join("..", "..", "..", "query", "internal", "handler", "handler.go"))
	if err != nil {
		t.Fatalf("read api/query routes: %v", err)
	}
	served := map[string]bool{}
	for _, line := range strings.Split(string(handlerSource), "\n") {
		// Routes look like: mux.Handle("GET /v1/logs", ...)
		_, afterMethod, ok := strings.Cut(line, "mux.Handle(\"")
		if !ok {
			continue
		}
		route, _, _ := strings.Cut(afterMethod, "\"")
		if _, rest, ok := strings.Cut(route, "/v1/"); ok {
			root, _, _ := strings.Cut(rest, "/")
			served[root] = true
		}
	}
	for _, root := range contract.Roots {
		if !served[root] {
			t.Errorf("canonical root %q has no api/query user route (served: %v)", root, served)
		}
	}
}

func TestForwardsEveryQueryRoot(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"method":` + strconv.Quote(r.Method) + `,"path":` + strconv.Quote(r.URL.Path) +
			`,"query":` + strconv.Quote(r.URL.RawQuery) + `,"auth":` + strconv.Quote(r.Header.Get("Authorization")) +
			`,"cookie":` + strconv.Quote(r.Header.Get("Cookie")) + `,"org":` + strconv.Quote(r.Header.Get("X-Org-Id")) +
			`,"internal":` + strconv.Quote(r.Header.Get("X-Internal-Token")) +
			`,"body":` + strconv.Quote(string(body)) + `}`))
	}))
	defer upstream.Close()

	downstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	h := New(upstream.URL, downstream)

	cases := []struct {
		method, path, body string
	}{
		{"POST", "/v1/query", `{"q":"up"}`},
		{"GET", "/v1/logs?q=error&limit=5", ""},
		{"GET", "/v1/logs/patterns?q=error", ""},
		{"GET", "/v1/traces?limit=3", ""},
		{"GET", "/v1/traces/abc123", ""},
		{"GET", "/v1/services", ""},
		{"GET", "/v1/metrics/summary", ""},
		{"GET", "/v1/rum/summary?property=p1", ""},
		{"GET", "/v1/rum/vitals", ""},
		{"GET", "/v1/rum/errors", ""},
		{"GET", "/v1/rum/drilldown?event=page_view", ""},
		{"GET", "/v1/usage", ""},
		{"GET", "/v1/stats?property=p1&name=page_view&period=day", ""},
	}
	for _, tc := range cases {
		name, rawQuery, _ := strings.Cut(tc.path, "?")
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer user-token")
		req.Header.Set("Cookie", "upstat_session=abc")
		req.Header.Set("X-Org-Id", "org-1")
		req.Header.Set("X-Internal-Token", "caller-must-not-forward")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s %s: status %d, body %s", tc.method, tc.path, rec.Code, rec.Body)
			continue
		}
		got := rec.Body.String()
		for _, want := range []string{
			`"method":` + strconv.Quote(tc.method),
			`"path":` + strconv.Quote(name),
			`"query":` + strconv.Quote(rawQuery),
			`"auth":"Bearer user-token"`,
			`"cookie":"upstat_session=abc"`,
			`"org":"org-1"`,
			`"internal":""`,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("%s %s: upstream saw %s, missing %s", tc.method, tc.path, got, want)
			}
		}
		if tc.body != "" && !strings.Contains(got, `"body":`+strconv.Quote(tc.body)) {
			t.Errorf("%s %s: upstream saw %s, missing body %s", tc.method, tc.path, got, tc.body)
		}
	}
}

func TestUpstreamErrorPassesThroughVerbatim(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":"rate_limited","message":"slow down","details":{}}}`))
	}))
	defer upstream.Close()
	h := New(upstream.URL, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/stats", nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want upstream 429 verbatim", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "7" {
		t.Errorf("Retry-After %q, want %q from upstream", got, "7")
	}
	if !strings.Contains(rec.Body.String(), `"code":"rate_limited"`) {
		t.Errorf("body %s, want upstream envelope verbatim", rec.Body)
	}
}

func TestNonQueryPathsFallThrough(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	h := New("http://127.0.0.1:1", next)
	for _, path := range []string{
		"/v1/monitors", "/v1/auth/me", "/health", "/v1/statsextra", "/v1",
		"/v1/LOGS", "/v1//logs", "/v1/logsextra",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusTeapot {
			t.Errorf("%s: status %d, want fallthrough to next handler", path, rec.Code)
		}
	}
}

func TestUnsetOrMalformedTargetIsBackendUnavailable(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})
	for _, target := range []string{
		"", "://bad", "localhost:8083", "ftp://query.internal",
		"http://query.internal:8083/api",       // path prefix would rewrite every forwarded path
		"http://query.internal:8083/",          // bare trailing slash is still a path (config.Load trims it in prod)
		"http://query.internal:8083?x=1",       // stray query
		"http://user:pass@query.internal:8083", // userinfo
		"http://query.internal:8083#frag",      // fragment only
	} {
		h := New(target, next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/stats", nil))
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"backend_unavailable"`) {
			t.Errorf("target %q: status %d body %s, want 502 backend_unavailable", target, rec.Code, rec.Body)
		}
	}
}

func TestForwardedResponseHasSingleCORSHeaders(t *testing.T) {
	allowAll := func(string) bool { return true }
	upstream := httptest.NewServer(httpx.CORS(allowAll, true, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			// A different upstream origin value proves the surviving
			// header is common's (outer), not merely a dedupe of equals.
			w.Header().Set("Access-Control-Allow-Origin", "https://upstream.example")
			w.Header().Add("Vary", "Accept-Encoding")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		})))
	defer upstream.Close()

	// The exact production composition: common's CORS outside the proxy,
	// api/query's CORS outside its mux.
	app := httpx.CORS(allowAll, true, New(upstream.URL, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })))
	req := httptest.NewRequest(http.MethodGet, "/v1/stats", nil)
	req.Header.Set("Origin", "https://sibling.example")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body)
	}
	for _, header := range []string{
		"Access-Control-Allow-Origin",
		"Access-Control-Allow-Credentials",
		"Access-Control-Expose-Headers",
	} {
		if got := rec.Header().Values(header); len(got) != 1 {
			t.Errorf("%s = %v, want exactly one value", header, got)
		}
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://sibling.example" {
		t.Errorf("Access-Control-Allow-Origin = %q, want common's (outer) value for the caller's origin", got)
	}
	// Common varies on Origin; the upstream's other Vary tokens survive.
	if got := rec.Header().Values("Vary"); len(got) != 2 || got[0] != "Origin" || got[1] != "Accept-Encoding" {
		t.Errorf("Vary = %v, want [Origin Accept-Encoding]", got)
	}
}

func TestPreflightAnsweredByCommonCORS(t *testing.T) {
	seen := atomic.Bool{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		seen.Store(true)
	}))
	defer upstream.Close()

	allowAll := func(string) bool { return true }
	app := httpx.CORS(allowAll, true, New(upstream.URL, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })))
	req := httptest.NewRequest(http.MethodOptions, "/v1/stats", nil)
	req.Header.Set("Origin", "https://sibling.example")
	req.Header.Set("Access-Control-Request-Method", "GET")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status %d, want 204 from common's CORS preflight handling", rec.Code)
	}
	if seen.Load() {
		t.Error("preflight reached the upstream; common's CORS should answer it before the proxy")
	}
	if got := rec.Header().Values("Access-Control-Allow-Origin"); len(got) != 1 || got[0] != "https://sibling.example" {
		t.Errorf("Access-Control-Allow-Origin = %v, want exactly the caller's origin", got)
	}
}

func TestNilNextFallsThroughToNotFound(t *testing.T) {
	h := New("http://127.0.0.1:1", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/monitors", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("status %d, want 404 from the nil-Next fallback", rec.Code)
	}
	// A zero-value Handler (no New) must not panic either.
	rec = httptest.NewRecorder()
	Handler{}.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/monitors", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("zero-value handler: status %d, want 404", rec.Code)
	}
}

func TestUpstreamDownIsBackendUnavailable(t *testing.T) {
	h := New("http://127.0.0.1:1", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/logs", nil))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"backend_unavailable"`) {
		t.Errorf("status %d body %s, want 502 backend_unavailable", rec.Code, rec.Body)
	}
}
