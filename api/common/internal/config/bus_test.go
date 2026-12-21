package config

import (
	"strings"
	"testing"
)

func baseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("STORAGE_BUCKET", "b")
}

func TestBusDriverDefaultsToKafka(t *testing.T) {
	baseEnv(t)
	t.Setenv("KAFKA_BROKERS", "k:9092")
	t.Setenv("WAKE_ANALYTICS_URL", "https://analytics.example")
	cfg, err := Load()
	if err != nil || cfg.BusDriver != DriverKafka || cfg.Kafka.Brokers[0] != "k:9092" || cfg.Wake.Analytics == "" {
		t.Fatalf("cfg %+v, err %v; want the kafka driver with its settings", cfg, err)
	}
}

func TestPubSubReadsNoKafkaOrWake(t *testing.T) {
	baseEnv(t)
	t.Setenv("BUS_DRIVER", "pubsub")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "proj")
	t.Setenv("PUBSUB_PUSH_AUDIENCE", "https://common.example/")
	t.Setenv("PUBSUB_PUSH_INVOKER_EMAIL", "push@example.iam.gserviceaccount.com")
	t.Setenv("KAFKA_BROKERS", "k:9092")
	t.Setenv("WAKE_ANALYTICS_URL", "https://analytics.example")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Kafka.Brokers) != 0 || cfg.Wake != (Wake{}) {
		t.Fatalf("kafka %+v wake %+v; want neither read", cfg.Kafka, cfg.Wake)
	}
	ps := cfg.PubSub
	if ps.Project != "proj" || ps.TopicRequests != "upstat-requests" || ps.TopicResults != "upstat-results" || ps.PushAudience != "https://common.example" {
		t.Fatalf("pubsub %+v", ps)
	}
}

func TestBusDriverFailsStartupClearly(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"unknown driver", map[string]string{"BUS_DRIVER": "rabbit"}, "BUS_DRIVER must be"},
		{"no project", map[string]string{"BUS_DRIVER": "pubsub", "PUBSUB_PUSH_AUDIENCE": "a", "PUBSUB_PUSH_INVOKER_EMAIL": "e"}, "PUBSUB_PROJECT"},
		{"no audience", map[string]string{"BUS_DRIVER": "pubsub", "PUBSUB_PROJECT": "p", "PUBSUB_PUSH_INVOKER_EMAIL": "e"}, "PUBSUB_PUSH_AUDIENCE"},
		{"no invoker", map[string]string{"BUS_DRIVER": "pubsub", "PUBSUB_PROJECT": "p", "PUBSUB_PUSH_AUDIENCE": "a"}, "PUBSUB_PUSH_INVOKER_EMAIL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			baseEnv(t)
			t.Setenv("GOOGLE_CLOUD_PROJECT", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v; want it to mention %q", err, tc.want)
			}
		})
	}
}
