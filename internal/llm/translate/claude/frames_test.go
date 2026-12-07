package claude

import (
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// claudeCodec is the Claude codec through the registry: the format is this
// package, and a test asks for it the way production does.
func claudeCodec(t testing.TB) translate.Codec {
	t.Helper()
	c, ok := translate.Lookup(translate.FormatClaude)
	if !ok {
		t.Fatal("the claude codec is not registered")
	}
	return c
}

func TestTheClaudeDeltaFrameIsTheBytesTheMapFrameWrote(t *testing.T) {
	for _, c := range []struct{ kind, field, text string }{
		{"text_delta", "text", "hello"},
		{"text_delta", "text", "q\"<>&\n\u2028 \xff"},
		{"thinking_delta", "thinking", "hmm"},
	} {
		want := claudeFrame("content_block_delta", translate.Obj{"index": 3, "delta": translate.Obj{"type": c.kind, c.field: c.text}})
		got := claudeDeltaFrame(3, c.kind, c.field, c.text)
		if string(got.Data) != string(want.Data) || got.Event != want.Event {
			t.Errorf("%s:\n got  %s\n want %s", c.kind, got.Data, want.Data)
		}
	}
}

func TestAToolCallThatClosesWithNoArgumentsIsAnEmptyObject(t *testing.T) {
	r := ClaudeCodec{}.NewStreamReader(cctx())
	read := func(event, data string) []translate.Chunk { return r.Read(event, []byte(data)) }
	read("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t1","name":"Read"}}`)
	if got := read("content_block_stop", `{"type":"content_block_stop","index":1}`); len(got) != 1 || len(got[0].ToolCalls) != 1 || got[0].ToolCalls[0].Arguments != "{}" {
		t.Fatalf("a call with no arguments: %+v", got)
	}
	// A call that carried deltas gets nothing extra: its own bytes are the object.
	r2 := ClaudeCodec{}.NewStreamReader(cctx())
	r2.Read("content_block_start", []byte(`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t2","name":"Read"}}`))
	r2.Read("content_block_delta", []byte(`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"p\":1}"}}`))
	if got := r2.Read("content_block_stop", []byte(`{"type":"content_block_stop","index":1}`)); len(got) != 0 {
		t.Fatalf("a call with arguments was given another: %+v", got)
	}
	// A text block stopping says nothing.
	r3 := ClaudeCodec{}.NewStreamReader(cctx())
	r3.Read("content_block_start", []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`))
	if got := r3.Read("content_block_stop", []byte(`{"type":"content_block_stop","index":0}`)); len(got) != 0 {
		t.Fatalf("a text block: %+v", got)
	}
}
