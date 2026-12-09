package pipeline

import (
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/tests"
)

// An OpenAI upstream's reasoning is not an Anthropic thinking block: no
// signature Anthropic signed exists for it, so a Claude client is never handed
// one it would replay into the next turn.
func TestAClaudeClientSeesNoReasoningFromAnOpenAIUpstream(t *testing.T) {
	think := `data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"reasoning_content":"another-model-thought"}}]}` + "\n\n"
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Chunks: []string{think, "data: [DONE]\n\n"}})
	r.conn("wire", "k1")
	out, rec := r.do("/v1/messages", `{"model":"wire/short","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "thinking") || strings.Contains(body, "another-model-thought") {
		t.Fatalf("another model's reasoning reached a Claude client: %s", body)
	}
	if !strings.Contains(body, "message_stop") {
		t.Fatalf("the answer did not finish: %s", body)
	}
}

// The route line names kinds an operator can act on. A Claude destination keeps
// only a thinking block Anthropic signed, so reasoning that crossed from another
// wire is always left out; naming it on every turn is noise.
func TestAClaudeDestinationNeverNamesEarlierReasoning(t *testing.T) {
	c := &call{dropped: []translate.Loss{translate.LossReasoning, translate.LossSeed}}
	c.dest.format = translate.FormatClaude
	note := c.droppedNote()
	if strings.Contains(note, "earlier reasoning") || !strings.Contains(note, "seed") {
		t.Errorf("a Claude destination's note is %q", note)
	}
	c.dest.format = translate.FormatOpenAI
	if note := c.droppedNote(); !strings.Contains(note, "earlier reasoning") {
		t.Errorf("a destination that cannot carry reasoning hid it: %q", note)
	}
}
