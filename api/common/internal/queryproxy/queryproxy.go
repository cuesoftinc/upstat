// Package queryproxy forwards the telemetry read roots to api/query
// (system-design.md §6.5, §7.1): the API host is api/common, but
// /v1/stats, /v1/logs and the other query reads live in api/query, so
// common passes them through untouched — the caller's session cookie,
// bearer token and body reach api/query exactly as sent, and its answer
// (status, headers, body) comes back as-is. This is the user surface,
// not the internal one: no internal token or ID token is added, because
// api/query authenticates the user itself.
package queryproxy

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/cuesoftinc/upstat/api/common/pkg/httpx"
)

// rootsList is every /v1 first segment api/query serves. Canonical copy:
// contracts/query-roots.json at the repo root, shared with the web proxy;
// parity is guarded by TestRootsMatchContractAndQueryRoutes. api/common
// registers none of these, so forwarding them shadows no common route.
var rootsList = []string{
	"query",
	"logs",
	"traces",
	"services",
	"metrics",
	"rum",
	"usage",
	"stats",
}

var roots = func() map[string]bool {
	m := make(map[string]bool, len(rootsList))
	for _, root := range rootsList {
		m[root] = true
	}
	return m
}()

// IsQueryPath reports whether path is under /v1/ and its first segment is
// a query root.
func IsQueryPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/v1/")
	if !ok {
		return false
	}
	root, _, _ := strings.Cut(rest, "/")
	return roots[root]
}

// Handler forwards query paths to api/query and passes every other
// request to Next unchanged.
type Handler struct {
	Target string
	Next   http.Handler

	parsed *url.URL
	proxy  *httputil.ReverseProxy
}

// New builds a Handler for target (QUERY_URL). The target must be a bare
// scheme://host[:port] origin: a path prefix would silently rewrite every
// forwarded path, so it is rejected like any other malformed target. An
// empty or malformed target is logged and leaves query roots answering
// 502 backend_unavailable, so the control plane stays up without
// api/query. A nil next falls back to a 404 handler.
func New(target string, next http.Handler) Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	h := Handler{Target: target, Next: next}
	if target == "" {
		slog.Warn("QUERY_URL is unset: query reads at the API host will answer 502 backend_unavailable")
		return h
	}
	parsed, err := url.Parse(target)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		// Log scheme/host only: userinfo in the target must not leak.
		scheme, host := "", ""
		if parsed != nil {
			scheme, host = parsed.Scheme, parsed.Host
		}
		slog.Error("query forwarding target is not a bare http(s) origin", "scheme", scheme, "host", host)
		return h
	}
	h.parsed = parsed
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Above api/query's own bounds (10s ClickHouse max_execution_time
	// inside a 30s client timeout, chdb.go) so a slow read surfaces
	// query's 504 instead of this proxy's 502.
	transport.ResponseHeaderTimeout = 45 * time.Second
	h.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(parsed)
			pr.Out.Host = parsed.Host
			pr.SetXForwarded()
			// The caller's headers (Authorization, Cookie, X-Org-Id,
			// X-Request-Id, ...) already ride on the out request; the
			// user's own credentials must reach api/query untouched.
			// A caller-supplied internal token must never ride along:
			// this is the user surface, not the internal one.
			pr.Out.Header.Del("X-Internal-Token")
		},
		ModifyResponse: func(resp *http.Response) error {
			// api/common is the sole CORS point at the API host: its CORS
			// wrapper has already set these headers on the outer response,
			// and api/query sets its own. Copying the upstream set next to
			// common's would duplicate Access-Control-Allow-Origin, which
			// browsers reject on credentialed responses. Strip the whole
			// upstream CORS set instead.
			for name := range resp.Header {
				if strings.HasPrefix(strings.ToLower(name), "access-control-") {
					resp.Header.Del(name)
				}
			}
			// Drop only the Origin token from upstream Vary: common's CORS
			// already varies on Origin, but other tokens (Accept-Encoding,
			// Cookie, ...) are the upstream's to keep.
			if vary := resp.Header.Values("Vary"); len(vary) > 0 {
				var kept []string
				for _, value := range vary {
					for _, token := range strings.Split(value, ",") {
						if token = strings.TrimSpace(token); token != "" && !strings.EqualFold(token, "Origin") {
							kept = append(kept, token)
						}
					}
				}
				resp.Header.Del("Vary")
				for _, token := range kept {
					resp.Header.Add("Vary", token)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			slog.WarnContext(r.Context(), "query forwarding failed", "path", r.URL.Path, "error", err)
			httpx.WriteError(w, http.StatusBadGateway, "backend_unavailable", "The Upstat API is not reachable", nil)
		},
		Transport: transport,
	}
	return h
}

var errNoTarget = errors.New("QUERY_URL is not set")

func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !IsQueryPath(r.URL.Path) {
		next := h.Next
		if next == nil {
			next = http.NotFoundHandler()
		}
		next.ServeHTTP(w, r)
		return
	}
	if h.proxy == nil {
		slog.WarnContext(r.Context(), "query forwarding failed", "path", r.URL.Path, "error", errNoTarget)
		httpx.WriteError(w, http.StatusBadGateway, "backend_unavailable", "The Upstat API is not reachable", nil)
		return
	}
	h.proxy.ServeHTTP(w, r)
}
