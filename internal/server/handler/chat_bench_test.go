package handler

import (
	"context"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/tests"
)

// BenchmarkChatHotPath is the workload `make pgo` profiles: a JSON answer and
// an SSE stream through the whole route, pipeline and executor against a fake
// upstream. Keep it to the traffic a deployment sees most.
func BenchmarkChatHotPath(b *testing.B) {
	chunks := []string{
		`data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"role":"assistant","content":"hel"}}]}` + "\n\n",
		`data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"content":"lo"}}]}` + "\n\n",
		`data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}` + "\n\n",
		"data: [DONE]\n\n",
	}
	prompt := `[{"role":"system","content":"You are a coding assistant."},{"role":"user","content":"` + strings.Repeat("Explain this function. ", 40) + `"}]`

	b.Run("json", func(b *testing.B) {
		r := newChatRig(b, 1<<20, tests.Reply{ContentType: "application/json", Body: chatReply})
		body := `{"model":"` + chatModel + `","messages":` + prompt + `}`
		b.ReportAllocs()
		for b.Loop() {
			if rec := r.post(context.Background(), body, nil); rec.Code != 200 {
				b.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		}
	})
	b.Run("stream", func(b *testing.B) {
		r := newChatRig(b, 1<<20, tests.Reply{ContentType: "text/event-stream", Chunks: chunks})
		body := `{"model":"` + chatModel + `","stream":true,"messages":` + prompt + `}`
		b.ReportAllocs()
		for b.Loop() {
			if rec := r.post(context.Background(), body, nil); rec.Code != 200 {
				b.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		}
	})
}
