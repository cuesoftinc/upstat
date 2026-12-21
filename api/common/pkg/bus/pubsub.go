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
// the outbox marks a row published only after Pub/Sub has it. After a failed
// publish on an ordering key the key is resumed, or it would refuse every
// later message; the whole batch is then sent again by the next pass, and
// the consumers are idempotent.
func (w *pubsubWriter) Write(ctx context.Context, msgs ...Message) error {
	type pending struct {
		lane, key string
		res       *pubsub.PublishResult
	}
	results := make([]pending, 0, len(msgs))
	for _, m := range msgs {
		pub, ok := w.pubs[m.Topic]
		if !ok {
			return fmt.Errorf("%w: no topic for lane %s", ErrContract, m.Topic)
		}
		attrs := map[string]string{"type": m.Type, "schema_version": m.SchemaVersion}
		if m.RequestID != "" {
			attrs["request_id"] = m.RequestID
		}
		results = append(results, pending{m.Topic, m.Key, pub.Publish(ctx, &pubsub.Message{Data: m.Value, Attributes: attrs, OrderingKey: m.Key})})
	}
	var errs []error
	resume := map[[2]string]bool{}
	for _, p := range results {
		if _, err := p.res.Get(ctx); err != nil {
			errs = append(errs, err)
			if p.key != "" {
				resume[[2]string{p.lane, p.key}] = true
			}
		}
	}
	for k := range resume {
		w.pubs[k[0]].ResumePublish(k[1])
	}
	return errors.Join(errs...)
}

func (w *pubsubWriter) Close() error {
	for _, p := range w.pubs {
		p.Stop()
	}
	return w.client.Close()
}
