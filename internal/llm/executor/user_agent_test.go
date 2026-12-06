package executor

import (
	"net/http"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
)

// A call that names no client leaves as the runtime its provider's CLI runs on,
// with no user agent at all when that CLI sends none, and as a browser when the
// data declares nothing.
func TestAProvidersRuntimeNamesAnUnnamedCall(t *testing.T) {
	for _, tc := range []struct {
		name      string
		declared  string
		transport map[string]string
		want      string
		absent    bool
	}{
		{name: "undeclared", want: network.EdgeUserAgent()},
		{name: "declared", declared: "Bun/1.4.4", want: "Bun/1.4.4"},
		{name: "none", declared: upstream.UserAgentNone, absent: true},
		{name: "transport wins", declared: "Bun/1.4.4", transport: map[string]string{"User-Agent": "opencode/1.18.31"}, want: "opencode/1.18.31"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := upstream.Entry{UserAgent: tc.declared, Transport: upstream.Transport{Headers: tc.transport}}
			h := http.Header{}
			Headers(h, Request{Entry: e}, nil)
			got := h.Values("User-Agent")
			if tc.absent {
				if len(got) != 1 || got[0] != "" {
					t.Fatalf("the call carried %q", got)
				}
				return
			}
			if len(got) != 1 || got[0] != tc.want {
				t.Fatalf("the call carried %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAnOperatorUserAgentStillWinsOverTheRuntime(t *testing.T) {
	e := upstream.Entry{UserAgent: "Bun/1.4.4"}
	h := http.Header{}
	Headers(h, Request{Entry: e, Overrides: map[string]string{"User-Agent": "Operator/9"}}, nil)
	if got := h.Get("User-Agent"); got != "Operator/9" {
		t.Fatalf("the call carried %q", got)
	}
}
