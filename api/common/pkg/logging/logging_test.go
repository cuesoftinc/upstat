package logging

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestAGroupedAttributeNamedLevelOrMsgIsLeftAlone(t *testing.T) {
	var out bytes.Buffer
	New(&out, "info").WithGroup("job").Info("ran", "level", "high", "msg", "kept")
	var rec struct {
		Severity string            `json:"severity"`
		Message  string            `json:"message"`
		Job      map[string]string `json:"job"`
	}
	if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Severity != "INFO" || rec.Message != "ran" || rec.Job["level"] != "high" || rec.Job["msg"] != "kept" {
		t.Fatalf("grouped attribute rewritten: %q", out.String())
	}
}

func TestTheLevelFloorFollowsLogLevel(t *testing.T) {
	cases := []struct {
		env      string
		debugOut bool
		infoOut  bool
	}{
		{"", false, true},
		{"info", false, true},
		{"DEBUG", true, true},
		{"warn", false, false},
		{"nonsense", false, true},
	}
	for _, c := range cases {
		var out bytes.Buffer
		log := New(&out, c.env)
		log.Debug("d")
		if (out.Len() > 0) != c.debugOut {
			t.Fatalf("LOG_LEVEL=%q: debug written %v, want %v", c.env, out.Len() > 0, c.debugOut)
		}
		out.Reset()
		log.Info("i")
		if (out.Len() > 0) != c.infoOut {
			t.Fatalf("LOG_LEVEL=%q: info written %v, want %v", c.env, out.Len() > 0, c.infoOut)
		}
	}
}
