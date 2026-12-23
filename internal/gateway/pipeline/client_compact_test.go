package pipeline

import (
	"net/http"
	"strings"
	"testing"
)

func TestCompactModelFor(t *testing.T) {
	hdr := func(kv ...string) http.Header {
		h := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			h.Set(kv[i], kv[i+1])
		}
		return h
	}
	ok := []string{"X-Claude-Code-Compaction", "auto", "X-Rllmx-Compact-Model", "cx/m"}
	cases := []struct {
		name, tool, path string
		h                http.Header
		want             string
	}{
		{"claude on messages", ClientClaude, "/v1/messages", hdr(ok...), "cx/m"},
		{"other client", ClientCodex, "/v1/messages", hdr(ok...), ""},
		{"other path", ClientClaude, "/v1/chat/completions", hdr(ok...), ""},
		{"no trigger", ClientClaude, "/v1/messages", hdr("X-Rllmx-Compact-Model", "cx/m"), ""},
		{"bad trigger", ClientClaude, "/v1/messages", hdr("X-Claude-Code-Compaction", "x", "X-Rllmx-Compact-Model", "cx/m"), ""},
		{"other class", ClientClaude, "/v1/messages", hdr(append(ok, "X-Claude-Code-Request-Class", "chat")...), ""},
		{"compaction class", ClientClaude, "/v1/messages", hdr(append(ok, "X-Claude-Code-Request-Class", "compaction")...), "cx/m"},
		{"legacy header", ClientClaude, "/v1/messages", hdr("X-Claude-Code-Compaction", "manual", "X-9Router-Compact-Model", "old/m"), "old/m"},
		{"own header wins", ClientClaude, "/v1/messages", hdr(append(ok, "X-9Router-Compact-Model", "old/m")...), "cx/m"},
		{"comma", ClientClaude, "/v1/messages", hdr("X-Claude-Code-Compaction", "auto", "X-Rllmx-Compact-Model", "a,b"), ""},
		{"non ascii", ClientClaude, "/v1/messages", hdr("X-Claude-Code-Compaction", "auto", "X-Rllmx-Compact-Model", "é"), ""},
		{"too long", ClientClaude, "/v1/messages", hdr("X-Claude-Code-Compaction", "auto", "X-Rllmx-Compact-Model", strings.Repeat("a", 513)), ""},
		{"only context mark", ClientClaude, "/v1/messages", hdr("X-Claude-Code-Compaction", "auto", "X-Rllmx-Compact-Model", "[1m]"), ""},
	}
	for _, c := range cases {
		if got := compactModelFor(c.h, c.tool, c.path); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}
