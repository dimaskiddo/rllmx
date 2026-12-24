package pipeline

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/combo"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/tests"
)

const firstTokenSettings = `{"comboStrategies":{"chain":{"firstTokenTimeoutMs":1000,"firstTokenGraceMs":60000}}}`

// firstTokenRig is a two-member combo with a one-second first-token timer. The
// first member's reply is what the test scripts to be slow.
func firstTokenRig(t *testing.T, first tests.Reply) *rig {
	t.Helper()
	r := comboRig(t, []string{"forced/fm", "wire/short"}, first,
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.p.d.Settings = tests.Settings{JSON: firstTokenSettings}
	r.p.d.Grace = combo.NewGrace()
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	return r
}

func TestASlowMemberBeforeHeadersFailsOverAtTheTimer(t *testing.T) {
	r := firstTokenRig(t, tests.Reply{Hang: true})
	start := time.Now()
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 || gjson.GetBytes(out.Body, "choices.0.message.content").String() != "hello" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if took := time.Since(start); took < time.Second || took > 4*time.Second {
		t.Fatalf("failed over after %v, want about the 1s timer", took)
	}
	if n := len(r.up.Calls()); n != 2 {
		t.Fatalf("%d upstream calls, want both members", n)
	}
	if row := r.last(); row.Provider != "wire" || row.ComboName != "chain" {
		t.Fatalf("%+v", row)
	}
	for _, h := range r.hlt.all() {
		if !h.ok && h.provider == "forced" {
			t.Fatalf("a first-token timeout reached the breaker: %+v", h)
		}
	}
}

func TestASilentStreamMemberFailsOverAtTheTimer(t *testing.T) {
	r := firstTokenRig(t, tests.Reply{ContentType: "text/event-stream", Silent: true})
	r.up.Reset(tests.Reply{ContentType: "text/event-stream", Silent: true},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	out, rec := r.do("/v1/chat/completions", comboStreamAsk)
	if !out.Streamed || !strings.Contains(rec.Body.String(), `"content":"hel"`) {
		t.Fatalf("%+v %s", out, rec.Body.String())
	}
	if n := len(r.up.Calls()); n != 2 {
		t.Fatalf("%d upstream calls", n)
	}
}

func TestTheLastMemberIgnoresTheFirstTokenTimer(t *testing.T) {
	r := comboRig(t, []string{"forced/fm"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()[:1], Pause: 1500 * time.Millisecond})
	r.p.d.Settings = tests.Settings{JSON: firstTokenSettings}
	r.p.d.Grace = combo.NewGrace()
	r.conn("forced", "k1")
	out, rec := r.do("/v1/chat/completions", comboStreamAsk)
	if out.Status != 200 || !strings.Contains(rec.Body.String(), `"content":"hel"`) {
		t.Fatalf("%+v %s", out, rec.Body.String())
	}
	if n := len(r.up.Calls()); n != 1 {
		t.Fatalf("%d calls", n)
	}
}

func TestAStreamThatStartedInTimeIsNeverCut(t *testing.T) {
	// The first chunk arrives inside the timer; the rest keep coming until well
	// past it, with each gap inside the stall bound.
	r := firstTokenRig(t, tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks(), Pause: 250 * time.Millisecond})
	r.p.d.Settings = tests.Settings{JSON: `{"comboStrategies":{"chain":{"firstTokenTimeoutMs":1000,"firstTokenGraceMs":60000}}}`}
	start := time.Now()
	out, rec := r.do("/v1/chat/completions", comboStreamAsk)
	body := rec.Body.String()
	if !out.Streamed || !strings.Contains(body, `"content":"hel"`) || !strings.Contains(body, `"content":"lo"`) {
		t.Fatalf("the stream was cut after it began: %+v %s", out, body)
	}
	if n := len(r.up.Calls()); n != 1 {
		t.Fatalf("a committed stream was retried: %d calls", n)
	}
	if time.Since(start) < 900*time.Millisecond {
		t.Fatalf("the stream ended in %v, before it could outlast the timer", time.Since(start))
	}
}

func TestATimedOutMemberIsSkippedForTheGracePeriod(t *testing.T) {
	r := firstTokenRig(t, tests.Reply{Hang: true})
	r.do("/v1/chat/completions", comboAsk)
	before := len(r.up.Calls())
	start := time.Now()
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 || time.Since(start) > 900*time.Millisecond {
		t.Fatalf("%d after %v", out.Status, time.Since(start))
	}
	if n := len(r.up.Calls()) - before; n != 1 {
		t.Fatalf("the held member was tried again: %d calls", n)
	}
}

func TestAGraceOfZeroTriesTheMemberAgain(t *testing.T) {
	r := firstTokenRig(t, tests.Reply{Hang: true})
	r.up.Reset(tests.Reply{Hang: true}, tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{Hang: true}, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.p.d.Settings = tests.Settings{JSON: `{"comboStrategies":{"chain":{"firstTokenTimeoutMs":1000,"firstTokenGraceMs":0}}}`}
	r.do("/v1/chat/completions", comboAsk)
	before := len(r.up.Calls())
	r.do("/v1/chat/completions", comboAsk)
	if n := len(r.up.Calls()) - before; n != 2 {
		t.Fatalf("%d calls, want the member and then the next", n)
	}
}

func TestACombosEveryMemberInGraceIsTriedAgain(t *testing.T) {
	r := firstTokenRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	now := r.p.d.Now()
	r.p.d.Grace.Hold("chain", "forced/fm", now.Add(time.Hour))
	r.p.d.Grace.Hold("chain", "wire/short", now.Add(time.Hour))
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if r.last().Provider != "forced" {
		t.Fatalf("the full chain was not tried in order: %+v", r.last())
	}
}

func TestAClientLeavingDuringTheTimerEndsTheWalk(t *testing.T) {
	r := firstTokenRig(t, tests.Reply{Hang: true})
	before := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	rec := httptest.NewRecorder()
	open := func(http.Header) (stream.Client, error) { return stream.NewSSE(rec, stream.Options{}) }
	in := Input{Path: "/v1/chat/completions", Body: []byte(comboAsk), Caller: identity.Caller{ID: "key-1", Name: "ci"}, RequestID: "rid-1"}
	out := r.p.Handle(ctx, in, open)
	if out.Status != statusClientClosed {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if n := len(r.up.Calls()); n != 1 {
		t.Fatalf("a hang-up moved the walk on: %d calls", n)
	}
	if r.p.d.Grace.Held("chain", "forced/fm", time.Now()) {
		t.Fatal("a hang-up held the member")
	}
	time.Sleep(1500 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutines %d -> %d", before, after)
	}
}

func TestASlowNonStreamingMemberFailsOver(t *testing.T) {
	r := firstTokenRig(t, tests.Reply{ContentType: "application/json", Body: okJSON, Pause: 0, Hang: true})
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 || r.last().Provider != "wire" {
		t.Fatalf("%d %+v", out.Status, r.last())
	}
}

func TestAMemberCutByTheTimerKeepsWhatItReportedBeforeTheCut(t *testing.T) {
	// The first member reports its prompt tokens at once and then says nothing:
	// the timer ends it, the second member answers, and the one row carries both.
	usage := `data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[],"usage":{"prompt_tokens":7,"completion_tokens":1,"total_tokens":8}}` + "\n\n"
	r := firstTokenRig(t, tests.Reply{ContentType: "text/event-stream", Chunks: []string{usage}, ThenSilent: true})
	r.up.Reset(tests.Reply{ContentType: "text/event-stream", Chunks: []string{usage}, ThenSilent: true},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	out, _ := r.do("/v1/chat/completions", comboStreamAsk)
	if row := r.last(); !out.Streamed || row.PromptTokens != 17 || row.CompletionTokens != 6 {
		t.Fatalf("the row holds %d + %d tokens, want the cut member's 7 + 1 and the answer's 10 + 5", row.PromptTokens, row.CompletionTokens)
	}
}
