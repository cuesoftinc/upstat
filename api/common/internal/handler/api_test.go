package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cuesoftinc/upstat/api/common/pkg/httpx"
	"github.com/cuesoftinc/upstat/api/common/pkg/session"
)

func TestMalformedIDsAreNotFound(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	session.SetAccessTTL(time.Hour)
	session.ConfigureSession(session.SessionSettings{CookieName: "sess", AllowedOrigin: func(string) bool { return true }})
	token, err := session.GenerateSessionToken("u1", "ada@example.com", "Ada")
	if err != nil {
		t.Fatal(err)
	}
	// The service is nil: a malformed id must be answered before any lookup.
	// Served through JSONFallback, as cmd/server wires it, so the handlers see
	// the path values the production stack gives them.
	mux := http.NewServeMux()
	(&API{}).Register(mux)
	app := httpx.JSONFallback(mux)
	for _, path := range []string{
		"/v1/monitors/not-a-uuid", "/v1/incidents/1/timeline", "/v1/synthetics/x/runs/y",
		"/v1/monitors/00000000-0000-0000-0000-00000000000g",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, rec.Code)
		}
	}
}

// TestErrorEnvelopeForFallbackAndUnauthorized covers the responses that
// bypass the handlers: the mux fallback (unknown route and wrong method) and
// the session middleware's rejection.
func TestErrorEnvelopeForFallbackAndUnauthorized(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	session.ConfigureSession(session.SessionSettings{CookieName: "sess"})
	mux := http.NewServeMux()
	(&API{}).Register(mux)
	fallback := httpx.JSONFallback(mux)

	cases := []struct {
		name, method, path string
		status             int
		body, allow        string
	}{
		{"unknown route", http.MethodGet, "/v1/no-such-route", http.StatusNotFound,
			`{"error":{"code":"not_found","message":"Not found","details":{}}}` + "\n", ""},
		{"anonymous", http.MethodGet, "/v1/orgs", http.StatusUnauthorized,
			`{"error":{"code":"unauthorized","message":"Authentication required","details":{}}}` + "\n", ""},
		{"wrong method", http.MethodDelete, "/v1/onboarding", http.StatusMethodNotAllowed,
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

func TestPostgresMalformedValueIsNotFound(t *testing.T) {
	rec := httptest.NewRecorder()
	(&API{}).fail(rec, httptest.NewRequest(http.MethodGet, "/", nil), errors.Join(errors.New("lookup"), &pgconn.PgError{Code: "22P02"}))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
}
