package pipeline

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/tests"
)

// An Ollama-format provider is often an OpenAI-compatible gateway in front of
// Ollama models, so it may answer in either shape whatever the address says.

const ollamaChat = `{"model":"oll/ol","messages":[{"role":"user","content":"hi"}]`

func TestAnOllamaProviderAnsweringWithOpenAIEventsStreamsToAnOllamaClient(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("oll", "k")
	out, rec := r.do("/v1/api/chat", ollamaChat+`,"stream":true}`)
	body := rec.Body.String()
	if out.Status != 200 || !out.Streamed {
		t.Fatalf("%+v %s", out, body)
	}
	if !strings.Contains(body, `"content":"hel"`) || !strings.Contains(body, `"content":"lo"`) || !strings.Contains(body, `"done":true`) {
		t.Fatalf("the events were not read as OpenAI chunks:\n%s", body)
	}
	if row := r.last(); row.Estimated || row.PromptTokens != 10 || row.CompletionTokens != 5 {
		t.Fatalf("usage was not read from the OpenAI chunk: %+v", row)
	}
}

func TestAnOllamaProviderAnsweringWithOpenAIEventsStreamsToAnOpenAIClient(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("oll", "k")
	out, rec := r.do("/v1/chat/completions", ollamaChat+`,"stream":true}`)
	body := rec.Body.String()
	if out.Status != 200 || !strings.Contains(body, `"content":"hel"`) || !strings.Contains(body, "[DONE]") {
		t.Fatalf("%d %s", out.Status, body)
	}
}

func TestAnOllamaProviderAnsweringWithAnOpenAIBodyIsReadForAnOllamaClient(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("oll", "k")
	out, _ := r.do("/v1/api/chat", ollamaChat+`,"stream":false}`)
	if out.Status != 200 || gjson.GetBytes(out.Body, "message.content").String() != "hello" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.PromptTokens != 10 || row.CompletionTokens != 5 {
		t.Fatalf("usage: %+v", row)
	}
}

func TestAnOllamaProviderAnsweringWithAnOpenAIBodyIsReadForAnOpenAIClient(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("oll", "k")
	out, _ := r.do("/v1/chat/completions", ollamaChat+`}`)
	if out.Status != 200 || gjson.GetBytes(out.Body, "choices.0.message.content").String() != "hello" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestAnOllamaProviderAnsweringInItsOwnShapeIsStillRead(t *testing.T) {
	const native = `{"model":"ol","created_at":"2026-01-01T00:00:00Z","message":{"role":"assistant","content":"native"},"done":true,"prompt_eval_count":4,"eval_count":2}`
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: native})
	r.conn("oll", "k")
	out, _ := r.do("/v1/chat/completions", ollamaChat+`}`)
	if out.Status != 200 || gjson.GetBytes(out.Body, "choices.0.message.content").String() != "native" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}
