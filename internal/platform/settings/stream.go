package settings

import (
	"time"
)

// Stream is the validated view of the STREAM_* settings.
type Stream struct {
	Notices

	FirstChunk time.Duration
	Stall      time.Duration
	UsageWait  time.Duration
	Keepalive  time.Duration
	Peek       time.Duration
	// ResponsesJSONIdle bounds the silence while a Responses stream is collected
	// into one JSON answer, where the client waits on a single reply.
	ResponsesJSONIdle time.Duration
}

// LoadStream reads the STREAM_* settings. Each is a tuning value: an unreadable
// or out-of-range one uses its default and is reported.
func LoadStream(env Env) (*Stream, error) {
	s := &Stream{}
	s.FirstChunk = duration(env, "STREAM_FIRST_CHUNK_TIMEOUT", 5*time.Second, time.Hour, 200*time.Second, &s.Notices)
	s.Stall = duration(env, "STREAM_STALL_TIMEOUT", 5*time.Second, time.Hour, 6*time.Minute, &s.Notices)
	s.UsageWait = duration(env, "STREAM_USAGE_WAIT", 100*time.Millisecond, 30*time.Second, 3*time.Second, &s.Notices)
	s.Keepalive = duration(env, "STREAM_KEEPALIVE", 0, 5*time.Minute, 15*time.Second, &s.Notices)
	s.Peek = duration(env, "STREAM_EMPTY_PEEK_DEADLINE", time.Second, 10*time.Minute, 45*time.Second, &s.Notices)
	s.ResponsesJSONIdle = duration(env, "STREAM_RESPONSES_JSON_IDLE", 5*time.Second, time.Hour, 120*time.Second, &s.Notices)
	return s, nil
}
