package config

import "testing"

func TestKeyPrefix(t *testing.T) {
	for in, want := range map[string]string{
		"":         "",
		"upstat:":  "upstat:",
		"upstat":   "upstat:",
		"a:b":      "a:b:",
		"upstat::": "upstat::",
	} {
		if got := keyPrefix(in); got != want {
			t.Errorf("keyPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLoadNormalisesRedisKeyPrefix(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("STORAGE_BUCKET", "b")
	for in, want := range map[string]string{"stg": "stg:", "stg:": "stg:"} {
		t.Setenv("REDIS_KEY_PREFIX", in)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Redis.Prefix != want {
			t.Errorf("REDIS_KEY_PREFIX=%q gave %q, want %q", in, cfg.Redis.Prefix, want)
		}
	}
}
