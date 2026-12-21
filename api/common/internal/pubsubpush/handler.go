// Package pubsubpush receives Pub/Sub push deliveries (BUS_DRIVER=pubsub) and
// runs each through the same per-message routine the Kafka consumer runs, so
// retries, the failure recorder and idempotent inserts behave as before.
package pubsubpush

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"

	"github.com/cuesoftinc/upstat/api/common/internal/jobs"
	"github.com/cuesoftinc/upstat/api/common/pkg/bus"
)

// Path is the push route.
const Path = "/internal/pubsub"

// maxBody bounds a push body: Pub/Sub messages are at most 10 MB, and ours
// are small claim-check envelopes.
const maxBody = 10 << 20

// Handler serves POST /internal/pubsub.
type Handler struct {
	Verifier     jobs.TokenVerifier
	Audience     string // PUBSUB_PUSH_AUDIENCE
	InvokerEmail string // PUBSUB_PUSH_INVOKER_EMAIL
	Route        bus.Handling
	// Shutdown, when set, ends in-flight work as the process stops, so the
	// delivery is answered 5xx and redelivered (as an uncommitted Kafka offset).
	Shutdown context.Context
}

// pushBody is the standard push JSON; the type, request id and ordering key
// also travel as attributes, but the envelope in data carries what the
// routine needs.
type pushBody struct {
	Message struct {
		Data      []byte `json:"data"` // base64 on the wire
		MessageID string `json:"messageId"`
	} `json:"message"`
}

func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !jobs.Authorize(w, r, h.Verifier, "pubsub push", h.Audience, h.InvokerEmail) {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	var body pushBody
	if err == nil {
		err = json.Unmarshal(raw, &body)
	}
	if err != nil {
		// Redelivery cannot fix a body that does not parse: acknowledge, as for a contract violation.
		slog.Error("push body is not a Pub/Sub message; acknowledged and skipped", "error", err)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	ctx := r.Context()
	if h.Shutdown != nil {
		var cancel context.CancelCauseFunc
		ctx, cancel = context.WithCancelCause(ctx)
		defer cancel(nil)
		defer context.AfterFunc(h.Shutdown, func() { cancel(context.Cause(h.Shutdown)) })()
	}
	if !h.Route.Handle(ctx, body.Message.Data, slog.String("message_id", body.Message.MessageID)) {
		// The work did not finish (the request ended or the process is stopping): redeliver.
		http.Error(w, "interrupted", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
