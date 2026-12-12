package pipeline

import (
	"net/http"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/tests"
)

func TestAResponsesAnswerCollectedIntoJSONGetsTheTighterIdle(t *testing.T) {
	r := newRig(t)
	r.p.d.Timers = stream.Timers{FirstChunk: 200 * time.Second, Stall: 6 * time.Minute, UsageWait: time.Second}
	r.p.d.ResponsesIdle = 2 * time.Minute
	c := &call{p: r.p, dest: destination{format: translate.FormatResponses}}

	got := c.collectTimers()
	if got.FirstChunk != 2*time.Minute || got.Stall != 2*time.Minute || got.UsageWait != time.Second {
		t.Fatalf("%+v", got)
	}
	// Another wire keeps the shared bounds: only the Responses stream is held to it.
	c.dest.format = translate.FormatOpenAI
	if got := c.collectTimers(); got.FirstChunk != 200*time.Second || got.Stall != 6*time.Minute {
		t.Fatalf("the shared bounds changed for another wire: %+v", got)
	}
	// A provider that already sets a shorter stall keeps it.
	c.dest = destination{format: translate.FormatResponses, entry: upstream.Entry{Transport: upstream.Transport{StallTimeoutMs: 30000}}}
	if got := c.collectTimers(); got.Stall != 30*time.Second || got.FirstChunk != 2*time.Minute {
		t.Fatalf("%+v", got)
	}
	// Unset, the idle changes nothing; and a bound that was off becomes the idle.
	r.p.d.ResponsesIdle = 0
	if got := c.collectTimers(); got.FirstChunk != 200*time.Second {
		t.Fatalf("an unset idle changed the bound: %+v", got)
	}
	r.p.d.ResponsesIdle = 2 * time.Minute
	r.p.d.Timers = stream.Timers{}
	c.dest = destination{format: translate.FormatResponses}
	if got := c.collectTimers(); got.FirstChunk != 2*time.Minute || got.Stall != 2*time.Minute {
		t.Fatalf("a bound that was off stayed off: %+v", got)
	}
}

func TestAStalledResponsesStreamEndsAsA504ForAJSONClient(t *testing.T) {
	first := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\",\"model\":\"gm\"}}\n\n"
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Chunks: []string{first}, ThenSilent: true})
	r.p.d.Timers = stream.Timers{FirstChunk: time.Minute, Stall: time.Minute, UsageWait: 50 * time.Millisecond}
	r.p.d.ResponsesIdle = 150 * time.Millisecond
	r.conn("grk", "k1")
	start := time.Now()
	out, _ := r.do("/v1/chat/completions", `{"model":"grk/gm","messages":[{"role":"user","content":"hi"}]}`)
	if out.Status != http.StatusGatewayTimeout {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("took %v: the shared stall bound ran instead of the Responses idle", took)
	}
}
