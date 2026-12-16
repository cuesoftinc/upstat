package handler

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strconv"
	"time"

	"github.com/cuesoftinc/upstat/api/common/pkg/httpx"
)

// IngestReads is api/common's internal read surface for analytics (#404):
// ingest watermarks and check SLI counts from Postgres, so SLO/rule passes
// for quiet orgs make zero ClickHouse calls. Guarded by INTERNAL_TOKEN
// (X-Internal-Token), the same shared secret analytics uses for api/query
// off Cloud Run; on Cloud Run the Google ID-token verifier used by the
// jobs handler applies instead when a token is configured there — this
// handler accepts either the shared token or leaves authorization to the
// network policy on Cloud Run (the jobs guard remains the scheduler path).
type IngestReads struct {
	Token       string
	Watermarks  func(ctx context.Context, orgID string) (map[string]time.Time, error)
	CheckCounts func(ctx context.Context, orgID, monitorID string, from, to time.Time) (checks, passing int64, err error)
}

func (h IngestReads) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /internal/v1/ingest-watermarks", h.withAuth(h.watermarks))
	mux.HandleFunc("GET /internal/v1/check-counts", h.withAuth(h.checkCounts))
}

func (h IngestReads) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.Token == "" {
			httpx.WriteError(w, http.StatusServiceUnavailable, "sso_unavailable", "internal token is not configured", nil)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Internal-Token")), []byte(h.Token)) != 1 {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "invalid internal token", nil)
			return
		}
		next(w, r)
	}
}

func (h IngestReads) watermarks(w http.ResponseWriter, r *http.Request) {
	orgID := r.URL.Query().Get("org_id")
	if orgID == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_shape", "org_id is required", nil)
		return
	}
	out, err := h.Watermarks(r.Context(), orgID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal", "Something went wrong", nil)
		return
	}
	encoded := map[string]string{}
	for signal, at := range out {
		encoded[signal] = at.UTC().Format(time.RFC3339Nano)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"org_id": orgID, "watermarks": encoded})
}

func (h IngestReads) checkCounts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	orgID := q.Get("org_id")
	monitorID := q.Get("monitor_id")
	from, errFrom := time.Parse(time.RFC3339, q.Get("from"))
	to, errTo := time.Parse(time.RFC3339, q.Get("to"))
	if orgID == "" || monitorID == "" || errFrom != nil || errTo != nil || !to.After(from) {
		httpx.WriteError(w, http.StatusBadRequest, "bad_shape", "org_id, monitor_id, from and to (after from) are required", nil)
		return
	}
	checks, passing, err := h.CheckCounts(r.Context(), orgID, monitorID, from.UTC(), to.UTC())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal", "Something went wrong", nil)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{
		"checks": strconv.FormatInt(checks, 10), "passing": strconv.FormatInt(passing, 10),
	})
}
