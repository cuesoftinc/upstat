package handler

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/cuesoftinc/upstat/api/common/pkg/httpx"
)

// IngestReads is api/common's internal surface for #404: analytics reads
// ingest watermarks and check SLI counts from Postgres so quiet-org passes
// make zero ClickHouse calls, and observability stamps the telemetry
// watermarks that make that skip effective. Guarded by a constant-time
// X-Internal-Token shared secret; the handler returns 503 when no token is
// configured (fail closed). On Cloud Run the analytics→common call must
// carry that shared token too — Google ID tokens are not verified here, and
// the analytics client fails open to querying with a loud warning if it has
// no token (documented residual in the #404 record).
type IngestReads struct {
	Token       string
	Watermarks  func(ctx context.Context, orgID string) (map[string]time.Time, error)
	CheckCounts func(ctx context.Context, orgID, monitorID string, from, to time.Time) (checks, passing int64, err error)
	// Stamp is the write side (#404 S-R1): observability reports accepted
	// OTLP signals here so check rules stop failing open. The timestamp is
	// always "now" — a caller cannot backdate or forge an org's ingest time.
	Stamp func(ctx context.Context, orgID, signal string) error
}

func (h IngestReads) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /internal/v1/ingest-watermarks", h.withAuth(h.watermarks))
	mux.HandleFunc("GET /internal/v1/check-counts", h.withAuth(h.checkCounts))
	mux.HandleFunc("POST /internal/v1/ingest-watermark", h.withAuth(h.stampWatermark))
}

func (h IngestReads) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.Token == "" {
			httpx.WriteError(w, http.StatusServiceUnavailable, "internal_unavailable", "internal token is not configured", nil)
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

func (h IngestReads) stampWatermark(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OrgID  string `json:"org_id"`
		Signal string `json:"signal"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	if err := dec.Decode(&body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_shape", "org_id and signal are required", nil)
		return
	}
	switch body.Signal {
	case "logs", "traces", "metrics":
	default:
		httpx.WriteError(w, http.StatusBadRequest, "bad_shape", "signal must be logs, traces or metrics", nil)
		return
	}
	if h.Stamp == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "internal_unavailable", "watermark stamping is not configured", nil)
		return
	}
	if body.OrgID == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_shape", "org_id is required", nil)
		return
	}
	if err := h.Stamp(r.Context(), body.OrgID, body.Signal); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal", "Something went wrong", nil)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
