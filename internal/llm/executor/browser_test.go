package executor

import (
	"context"
	"net/http"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/tests/llm"
)

func TestALaneGoesThroughTheClientOfTheProfileItDeclares(t *testing.T) {
	plain, plainFresh := &http.Client{}, &http.Client{}
	chrome, chromeFresh := &http.Client{}, &http.Client{}
	d := &Default{
		Client: plain, Fresh: plainFresh,
		Browser: map[network.Profile]Browser{network.ProfileChromeAuto: {Client: chrome, Fresh: chromeFresh}},
	}

	declared := d.Lane(upstream.Entry{TLSProfile: "chrome_auto"})
	if declared.Client != chrome || declared.Fresh != chromeFresh {
		t.Fatal("a declared profile did not take the browser client and its replay twin")
	}
	if d.Client != plain || d.Fresh != plainFresh {
		t.Fatal("the shared executor was changed: every other provider would leave as a browser")
	}
	for name, entry := range map[string]upstream.Entry{
		"no profile":          {},
		"none":                {TLSProfile: "none"},
		"a profile not built": {TLSProfile: "edge_auto"},
		"an unknown word":     {TLSProfile: "ja3:771,4865,0,29,0"},
	} {
		if got := d.Lane(entry); got != d || got.Client != plain {
			t.Errorf("%s: the lane left the shared client", name)
		}
	}
}

func TestSwitchingFingerprintingOffLeavesEveryLaneOnTheSharedClient(t *testing.T) {
	plain := &http.Client{}
	d := &Default{Client: plain}
	if got := d.Lane(upstream.Entry{TLSProfile: "chrome_auto"}); got != d || got.Client != plain {
		t.Fatal("a declared profile took a client that was never built")
	}
}

// roundTripFunc stands in for a transport and counts what leaves through it.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestExecuteSendsADeclaringLanesCallThroughItsBrowserClient(t *testing.T) {
	var shared, browser int
	answer := func(count *int) *http.Client {
		return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			*count++
			return &http.Response{StatusCode: 200, Body: http.NoBody, Header: http.Header{}, Request: r}, nil
		})}
	}
	d := &Default{
		Client:  answer(&shared),
		Browser: map[network.Profile]Browser{network.ProfileChromeAuto: {Client: answer(&browser), Fresh: answer(&browser)}},
	}
	for entry, wantShared := range map[string]int{"": 1, "chrome_auto": 0} {
		shared, browser = 0, 0
		resp, err := d.Execute(context.Background(), Request{
			URL: "https://provider.example/v1/chat", Key: llm.Secret, Auth: llm.Bearer(),
			Entry: upstream.Entry{TLSProfile: entry},
		})
		if err != nil {
			t.Fatalf("%q: %v", entry, err)
		}
		resp.Body.Close()
		if shared != wantShared || browser != 1-wantShared {
			t.Errorf("%q: %d calls on the shared client and %d on the browser one", entry, shared, browser)
		}
	}
}

func TestTheClaudeLoginGoesThroughTheClaudeCodeClient(t *testing.T) {
	plain, claude, chrome := &http.Client{}, &http.Client{}, &http.Client{}
	d := &Default{Client: plain, Browser: map[network.Profile]Browser{
		network.ProfileClaudeCode: {Client: claude, Fresh: claude},
		network.ProfileChromeAuto: {Client: chrome, Fresh: chrome},
	}}
	if got := d.Lane(upstream.Entry{TLSProfile: "claude_code"}); got.Client != claude {
		t.Fatal("the Claude Code profile did not take its own client")
	}
	if got := d.Lane(upstream.Entry{TLSProfile: "chrome_auto"}); got.Client != chrome {
		t.Fatal("a browser profile took the Claude Code client")
	}
	if got := d.Lane(upstream.Entry{}); got.Client != plain {
		t.Fatal("a provider with no profile left the shared client")
	}
}
