package openai

import "testing"

func TestAFrameIsAHeartbeatOnlyWhenEveryLineIsOne(t *testing.T) {
	for name, tc := range map[string]struct {
		frame string
		want  bool
	}{
		"comment":              {": ping\n\n", true},
		"keepalive event":      {"event: keepalive\n\n", true},
		"keepalive with data":  {"event: keepalive\ndata: {\"type\":\"keepalive\"}\n\n", true},
		"data names keepalive": {"data: KeepAlive\n\n", true},
		"crlf":                 {"event: keepalive\r\n\r\n", true},
		"comment and event":    {": hi\nevent: keepalive\n\n", true},
		"output event":         {"event: response.output_text.delta\ndata: {}\n\n", false},
		"data without it":      {"data: {\"x\":1}\n\n", false},
		"another event":        {"event: ping\n\n", false},
		"unknown field":        {"id: 1\n\n", false},
		"keepalive then data":  {"event: keepalive\ndata: {\"x\":1}\n\n", false},
		"blank only":           {"\n\n", false},
		"empty":                {"", false},
	} {
		if got := isHeartbeatFrame([]byte(tc.frame)); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
