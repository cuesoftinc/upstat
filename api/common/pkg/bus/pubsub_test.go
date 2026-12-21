package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/pubsub/v2"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"

	"github.com/cuesoftinc/upstat/api/common/contract"
	"github.com/cuesoftinc/upstat/api/common/pkg/testenv"
)

type memBlobs struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (b *memBlobs) Bucket() string { return "b" }
func (b *memBlobs) Prefix() string { return "upstat/test" }
func (b *memBlobs) Put(_ context.Context, key string, data []byte, _ string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.m[key] = data
	return nil
}
func (b *memBlobs) Get(_ context.Context, key string) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if d, ok := b.m[key]; ok {
		return d, nil
	}
	return nil, errors.New("not found")
}

func exampleData(t *testing.T, event string) json.RawMessage {
	t.Helper()
	names, _ := fs.Glob(contract.Schemas, "examples/*.json")
	for _, name := range names {
		raw, _ := contract.Schemas.ReadFile(name)
		var env Envelope
		_ = json.Unmarshal(raw, &env)
		if env.Type == event {
			return env.Data
		}
	}
	t.Fatalf("no example for %s", event)
	return nil
}

// TestPubSubRoundTrip publishes through the driver to a topic on the
// emulator and pulls from an ordered subscription (PUBSUB_EMULATOR_HOST).
func TestPubSubRoundTrip(t *testing.T) {
	testenv.Require(t, "PUBSUB_EMULATOR_HOST")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	n := rand.Int63()
	cfg := PubSubConfig{Project: "upstat-test", TopicRequests: fmt.Sprintf("requests-%d", n), TopicResults: fmt.Sprintf("results-%d", n)}
	admin, err := pubsub.NewClient(ctx, cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	proj := "projects/" + cfg.Project
	subID := fmt.Sprintf("sub-%d", n)
	for _, topic := range []string{cfg.TopicRequests, cfg.TopicResults} {
		if _, err := admin.TopicAdminClient.CreateTopic(ctx, &pubsubpb.Topic{Name: proj + "/topics/" + topic}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := admin.SubscriptionAdminClient.CreateSubscription(ctx, &pubsubpb.Subscription{
		Name: proj + "/subscriptions/" + subID, Topic: proj + "/topics/" + cfg.TopicRequests, EnableMessageOrdering: true,
	}); err != nil {
		t.Fatal(err)
	}

	c, err := LoadContract()
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewPubSubProducer(ctx, cfg, c, &memBlobs{m: map[string][]byte{}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	const count = 5
	var msgs []Message
	for i := 0; i < count; i++ {
		m, err := p.Message(ctx, EventSyntheticResult, "monitor-1", fmt.Sprintf("req-%d", i), exampleData(t, EventSyntheticResult))
		if err != nil {
			t.Fatal(err)
		}
		msgs = append(msgs, m)
	}
	if err := p.Write(ctx, msgs...); err != nil {
		t.Fatal(err)
	}

	rctx, stop := context.WithCancel(ctx)
	defer stop()
	var got []*pubsub.Message
	var mu sync.Mutex
	err = admin.Subscriber(subID).Receive(rctx, func(_ context.Context, m *pubsub.Message) {
		m.Ack()
		mu.Lock()
		defer mu.Unlock()
		got = append(got, m)
		if len(got) == count {
			stop()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != count {
		t.Fatalf("pulled %d messages; want %d", len(got), count)
	}
	for i, m := range got {
		if m.OrderingKey != "monitor-1" {
			t.Fatalf("message %d ordering key %q; want the monitor id", i, m.OrderingKey)
		}
		if want := fmt.Sprintf("req-%d", i); m.Attributes["request_id"] != want {
			t.Fatalf("message %d came in position %d out of order (request_id %q)", i, i, m.Attributes["request_id"])
		}
		if m.Attributes["type"] != EventSyntheticResult || m.Attributes["schema_version"] != envelopeVersion {
			t.Fatalf("attributes %v; want type and schema_version", m.Attributes)
		}
		var env Envelope
		if err := json.Unmarshal(m.Data, &env); err != nil || env.Type != EventSyntheticResult || env.RequestID != m.Attributes["request_id"] || env.DataRef == nil {
			t.Fatalf("body %s (%v); want the envelope unchanged", m.Data, err)
		}
	}
}

// A write to a topic that does not exist fails (so the outbox keeps the
// row) and leaves the key usable.
func TestPubSubWriteFailureLeavesRowsUnpublished(t *testing.T) {
	testenv.Require(t, "PUBSUB_EMULATOR_HOST")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cfg := PubSubConfig{Project: "upstat-test", TopicRequests: "missing-requests", TopicResults: "missing-results"}
	c, _ := LoadContract()
	p, err := NewPubSubProducer(ctx, cfg, c, &memBlobs{m: map[string][]byte{}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	m, err := p.Message(ctx, EventSyntheticResult, "monitor-1", "req", exampleData(t, EventSyntheticResult))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Write(ctx, m); err == nil {
		t.Fatal("write to a missing topic succeeded; the outbox would mark the row published")
	}
	if err := p.Write(ctx, m); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second write = %v; want a topic error again, not a stuck key", err)
	}
}

type lateResult struct {
	settle chan struct{}
	err    error
}

func (r lateResult) Get(ctx context.Context) (string, error) {
	select {
	case <-r.settle:
		return "", r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// A publish whose caller gave up can still fail afterwards: the key is
// resumed when the results settle, not when the caller stops waiting.
func TestOrderingKeyResumesWhenALateResultFails(t *testing.T) {
	resumed := make(chan string, 2)
	res := lateResult{settle: make(chan struct{}), err: errors.New("unavailable")}
	go resumeAfterSettling([]publishResult{res}, "monitor-1", func(k string) { resumed <- k })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := res.Get(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("caller's Get = %v; want its own context error", err)
	}
	select {
	case k := <-resumed:
		t.Fatalf("key %q resumed before the publish settled", k)
	case <-time.After(50 * time.Millisecond):
	}
	close(res.settle)
	select {
	case k := <-resumed:
		if k != "monitor-1" {
			t.Fatalf("resumed %q", k)
		}
	case <-time.After(time.Second):
		t.Fatal("key not resumed after the publish failed")
	}
}

// Later bundles on the key may still be queued when the first fails: the key
// is resumed once, only after all of them have settled.
func TestOrderingKeyResumesOnceAfterAllResultsSettle(t *testing.T) {
	resumed := make(chan string, 2)
	failed := lateResult{settle: make(chan struct{}), err: errors.New("unavailable")}
	paused := lateResult{settle: make(chan struct{}), err: errors.New("publishing paused")}
	go resumeAfterSettling([]publishResult{failed, paused}, "monitor-1", func(k string) { resumed <- k })

	close(failed.settle) // the first bundle fails while the second is still queued
	select {
	case k := <-resumed:
		t.Fatalf("key %q resumed while a later bundle on it was unsettled", k)
	case <-time.After(50 * time.Millisecond):
	}
	close(paused.settle)
	select {
	case <-resumed:
	case <-time.After(time.Second):
		t.Fatal("key not resumed after every result settled")
	}
	select {
	case k := <-resumed:
		t.Fatalf("key %q resumed twice", k)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestOrderingKeyIsLeftAloneWhenTheResultsSucceed(t *testing.T) {
	res := lateResult{settle: make(chan struct{})}
	close(res.settle)
	resumeAfterSettling([]publishResult{res, res}, "monitor-1", func(string) { t.Fatal("resumed a key whose publishes succeeded") })
}
