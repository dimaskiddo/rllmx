package settings

import (
	"strings"
	"testing"
	"time"
)

func streamValues(first, stall, wait string) Env {
	return testEnv(map[string]any{
		"stream.first_chunk_timeout": first, "stream.stall_timeout": stall, "stream.usage_wait": wait,
	})
}

func TestLoadStreamReadsTheDefaults(t *testing.T) {
	s, err := LoadStream(streamValues("200s", "360s", "3s"))
	if err != nil {
		t.Fatal(err)
	}
	if s.FirstChunk != 200*time.Second || s.Stall != 360*time.Second || s.UsageWait != 3*time.Second || s.Keepalive != 15*time.Second {
		t.Fatalf("%+v", s)
	}
}

func TestAKeepaliveOutOfRangeKeepsItsDefaultAndZeroTurnsItOff(t *testing.T) {
	s, err := LoadStream(testEnv(map[string]any{"stream.keepalive": "6m"}))
	if err != nil {
		t.Fatal(err)
	}
	if s.Keepalive != 15*time.Second || len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "STREAM_KEEPALIVE") {
		t.Fatalf("%+v %v", s, s.Warnings)
	}
	off, _ := LoadStream(testEnv(map[string]any{"stream.keepalive": "0s"}))
	if off.Keepalive != 0 {
		t.Fatalf("0 was not accepted: %v", off.Keepalive)
	}
}

// Every stream setting is a tuning value: one that is out of range or unreadable
// keeps the default and is reported, and the stream still runs.
func TestLoadStreamWarnsAndKeepsTheDefaults(t *testing.T) {
	cases := map[string][3]string{
		"STREAM_FIRST_CHUNK_TIMEOUT":  {"1s", "360s", "3s"},
		"STREAM_STALL_TIMEOUT":        {"200s", "2h", "3s"},
		"STREAM_USAGE_WAIT":           {"200s", "360s", "50ms"},
		"STREAM_USAGE_WAIT ":          {"200s", "360s", "31s"},
		"STREAM_FIRST_CHUNK_TIMEOUT ": {"not a duration", "360s", "3s"},
	}
	for name, v := range cases {
		s, err := LoadStream(streamValues(v[0], v[1], v[2]))
		if err != nil {
			t.Errorf("%s: a tuning value stopped the start: %v", name, err)
			continue
		}
		if len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], strings.TrimSpace(name)) {
			t.Errorf("%s: warnings = %v", name, s.Warnings)
		}
	}
	s, _ := LoadStream(streamValues("1s", "2h", "3s"))
	if s.FirstChunk != 200*time.Second || s.Stall != 6*time.Minute {
		t.Fatalf("defaults = %+v", s)
	}
}

func TestTheResponsesJSONIdleIsTighterThanTheStallAndKeepsItsRange(t *testing.T) {
	s, err := LoadStream(testEnv(map[string]any{}))
	if err != nil || s.ResponsesJSONIdle != 120*time.Second || len(s.Warnings) != 0 {
		t.Fatalf("%+v %v", s, err)
	}
	s, _ = LoadStream(testEnv(map[string]any{"stream.responses_json_idle": "30s"}))
	if s.ResponsesJSONIdle != 30*time.Second {
		t.Fatalf("a valid value was not read: %v", s.ResponsesJSONIdle)
	}
	s, _ = LoadStream(testEnv(map[string]any{"stream.responses_json_idle": "1s"}))
	if s.ResponsesJSONIdle != 120*time.Second || len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "STREAM_RESPONSES_JSON_IDLE") {
		t.Fatalf("%v %v", s.ResponsesJSONIdle, s.Warnings)
	}
}
