package opencode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/llm"
)

func TestAStreamingCallAsksForAnEventStream(t *testing.T) {
	up := tests.NewUpstream(t, tests.Reply{Body: "{}"}, tests.Reply{Body: "{}"})
	o := freeLane(up)
	req := openCodeFreeReq(up, "glm-5")
	req.Stream = true
	if _, err := o.Execute(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := up.Calls()[0].Header.Get("Accept"); got != "text/event-stream" {
		t.Errorf("a stream asked for %q", got)
	}
	req.Stream = false
	if _, err := o.Execute(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := up.Calls()[1].Header.Get("Accept"); got != "*/*" {
		t.Errorf("a plain call asked for %q", got)
	}
}

func TestTheGoLaneSendsOneDerivedSessionPerConversation(t *testing.T) {
	up := tests.NewUpstream(t, tests.Reply{Body: "{}"}, tests.Reply{Body: "{}"}, tests.Reply{Body: "{}"})
	o := &OpenCodeKeyed{Default: &executor.Default{Client: up.Server.Client()}}
	call := func(conversation string) string {
		t.Helper()
		req := executor.Request{
			URL: up.URL, Key: "k", Model: "glm-5", Stream: true,
			Body: []byte(`{"model":"glm-5"}`), Auth: llm.Bearer(), Session: conversation,
		}
		if _, err := o.Execute(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		c := up.Calls()[len(up.Calls())-1]
		if got := c.Header.Get("Accept"); got != "text/event-stream" {
			t.Errorf("the Go lane asked for %q", got)
		}
		return c.Header.Get("x-opencode-session")
	}
	first := call("conv-1")
	if !regexp.MustCompile(`^ses_[0-9a-f]{32}$`).MatchString(first) {
		t.Fatalf("%q is not the Go lane's shape", first)
	}
	sum := sha256.Sum256([]byte("opencode-go\x00opencode\x00conv-1"))
	if want := "ses_" + hex.EncodeToString(sum[:16]); first != want {
		t.Errorf("id %q, want the reference's own derivation %q", first, want)
	}
	if again := call("conv-1"); again != first {
		t.Error("one conversation got two ids")
	}
	if call("conv-2") == first {
		t.Error("two conversations share an id")
	}
}

func TestTheZenLaneMintsItsSessionFromTheClock(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	up := tests.NewUpstream(t, tests.Reply{Body: "{}"}, tests.Reply{Body: "{}"})
	keyed := &OpenCodeKeyed{
		Default: &executor.Default{Client: up.Server.Client()},
		Zen:     true,
		Now:     func() time.Time { return now },
	}
	req := executor.Request{
		URL: up.URL, Key: "k", Model: "glm-5",
		Body: []byte(`{"model":"glm-5"}`), Auth: llm.Bearer(), Session: "conv-1",
	}
	if _, err := keyed.Execute(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	zen := up.Calls()[0].Header.Get("x-opencode-session")
	if got, counter := sessionTime(t, zen); got != now.UnixMilli()&(opencodeTimeBits-1) || counter != 1 {
		t.Errorf("Zen's session %q does not carry the clock", zen)
	}

	free := freeLane(up)
	free.Now = func() time.Time { return now }
	freq := openCodeFreeReq(up, "glm-5")
	freq.Stream = true
	if _, err := free.Execute(context.Background(), freq); err != nil {
		t.Fatal(err)
	}
	if got := up.Calls()[1].Header.Get("x-opencode-session"); got == zen {
		t.Error("the two lanes share one conversation's id")
	}
}

func TestAZenRefusalRetiresTheConversationsSession(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	up := tests.NewUpstream(t, tests.Reply{Status: http.StatusForbidden, Body: "{}"}, tests.Reply{Body: "{}"})
	keyed := &OpenCodeKeyed{
		Default: &executor.Default{Client: up.Server.Client()},
		Zen:     true,
		Now:     func() time.Time { return now },
	}
	req := executor.Request{
		URL: up.URL, Key: "k", Model: "glm-5",
		Body: []byte(`{"model":"glm-5"}`), Auth: llm.Bearer(), Session: "conv-1",
	}
	for range 2 {
		if _, err := keyed.Execute(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	calls := up.Calls()
	if calls[0].Header.Get("x-opencode-session") == calls[1].Header.Get("x-opencode-session") {
		t.Error("a refused Zen id was sent again")
	}
}

func TestAZenRateLimitKeepsTheConversationsSession(t *testing.T) {
	up := tests.NewUpstream(t, tests.Reply{Status: http.StatusTooManyRequests, Body: "{}"}, tests.Reply{Body: "{}"})
	keyed := &OpenCodeKeyed{
		Default: &executor.Default{Client: up.Server.Client()},
		Zen:     true,
		Now:     func() time.Time { return time.UnixMilli(1_700_000_000_000) },
	}
	req := executor.Request{
		URL: up.URL, Key: "k", Model: "glm-5",
		Body: []byte(`{"model":"glm-5"}`), Auth: llm.Bearer(), Session: "conv-1",
	}
	for range 2 {
		if _, err := keyed.Execute(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	calls := up.Calls()
	if calls[0].Header.Get("x-opencode-session") != calls[1].Header.Get("x-opencode-session") {
		t.Error("a rate limit retired a session the gate had not refused")
	}
}

func TestTheFreeLaneSendsTheKeyAnAccountHasAndThePublicWordOtherwise(t *testing.T) {
	for name, tc := range map[string]struct{ key, want string }{
		"an account key": {"sk-real", "Bearer sk-real"},
		"no key":         {"", "Bearer public"},
	} {
		up := tests.NewUpstream(t, tests.Reply{Body: "{}"})
		req := openCodeFreeReq(up, "glm-5")
		req.Key = tc.key
		if _, err := freeLane(up).Execute(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		if got := up.Calls()[0].Header.Get("Authorization"); got != tc.want {
			t.Errorf("%s: Authorization = %q, want %q", name, got, tc.want)
		}
	}
}
