package bus

import (
	"context"
	"errors"
	"fmt"

	"cloud.google.com/go/pubsub/v2"
)

// PubSubConfig is the Pub/Sub driver's settings (BUS_DRIVER=pubsub). There is
// no key or secret: the runtime service account is the identity (ADC), and
// PUBSUB_EMULATOR_HOST is honoured by the Google client.
type PubSubConfig struct {
	Project       string // project holding the topics
	TopicRequests string // topic for the requests lane
	TopicResults  string // topic for the results lane
	// PushAudience and PushInvokerEmail are what a push subscription's OIDC
	// token must carry (the service's URL, and the push service account).
	PushAudience     string
	PushInvokerEmail string
}

// Topic names the Pub/Sub topic for a lane (TopicFor).
func (c PubSubConfig) Topic(lane string) (string, bool) {
	switch lane {
	case TopicRequests:
		return c.TopicRequests, true
	case TopicResults:
		return c.TopicResults, true
	}
	return "", false
}

// pubsubWriter is the Pub/Sub driver of Writer.
type pubsubWriter struct {
	client *pubsub.Client
	pubs   map[string]*pubsub.Publisher // by lane
}

// NewPubSubProducer is the Pub/Sub producer (BUS_DRIVER=pubsub). Message
// ordering is on, so a message's key keeps its order on a subscription that
// asks for it.
func NewPubSubProducer(ctx context.Context, cfg PubSubConfig, contract *Contract, blobs Blobs) (*Producer, error) {
	client, err := pubsub.NewClient(ctx, cfg.Project)
	if err != nil {
		return nil, err
	}
	w := &pubsubWriter{client: client, pubs: map[string]*pubsub.Publisher{}}
	for _, lane := range []string{TopicRequests, TopicResults} {
		topic, _ := cfg.Topic(lane)
		pub := client.Publisher(topic)
		pub.EnableMessageOrdering = true
		w.pubs[lane] = pub
	}
	return &Producer{out: w, contract: contract, blobs: blobs}, nil
}

// Write publishes every message and returns once each is acknowledged, so
// the outbox marks a row published only after Pub/Sub has it; any failed
// result (or the caller's context ending first) is an error, the whole batch
// is sent again by the next pass, and the consumers are idempotent.
//
// A failed publish on an ordering key pauses the key until ResumePublish.
// Resuming is tied to the publish results, not to this call: if ctx ends
// before a result arrives, it can still fail later, and the key must not stay
// paused for every later message. It waits until every message this call
// queued on the key has settled, so none of them can publish ahead of the
// batch the next pass resends (resumeAfterSettling).
func (w *pubsubWriter) Write(ctx context.Context, msgs ...Message) error {
	type laneKey struct{ lane, key string }
	results := make([]*pubsub.PublishResult, 0, len(msgs))
	byKey := map[laneKey][]publishResult{}
	// Check every lane before publishing anything, so a bad message can't
	// return after earlier ones were queued without their key recovery.
	for _, m := range msgs {
		if _, ok := w.pubs[m.Topic]; !ok {
			return fmt.Errorf("%w: no topic for lane %s", ErrContract, m.Topic)
		}
	}
	for _, m := range msgs {
		pub := w.pubs[m.Topic]
		attrs := map[string]string{"type": m.Type, "schema_version": m.SchemaVersion}
		if m.RequestID != "" {
			attrs["request_id"] = m.RequestID
		}
		res := pub.Publish(ctx, &pubsub.Message{Data: m.Value, Attributes: attrs, OrderingKey: m.Key})
		if m.Key != "" {
			k := laneKey{m.Topic, m.Key}
			byKey[k] = append(byKey[k], res)
		}
		results = append(results, res)
	}
	for k, rs := range byKey {
		go resumeAfterSettling(rs, k.key, w.pubs[k.lane].ResumePublish)
	}
	var errs []error
	for _, res := range results {
		if _, err := res.Get(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// publishResult is the slice of *pubsub.PublishResult resumeAfterSettling needs.
type publishResult interface {
	Get(ctx context.Context) (string, error)
}

// resumeAfterSettling waits, however long it takes and whatever became of the
// caller, for every result on one ordering key, then resumes the key once if
// any failed. Resuming sooner would let a still-queued message on the key
// publish ahead of the batch that is resent.
func resumeAfterSettling(results []publishResult, key string, resume func(orderingKey string)) {
	failed := false
	for _, res := range results {
		if _, err := res.Get(context.Background()); err != nil {
			failed = true
		}
	}
	if failed {
		resume(key)
	}
}

func (w *pubsubWriter) Close() error {
	for _, p := range w.pubs {
		p.Stop()
	}
	return w.client.Close()
}
