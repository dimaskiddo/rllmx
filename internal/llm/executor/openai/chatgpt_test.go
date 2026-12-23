package openai

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestChatGPTDropsWhatThePlanEndpointRefusesAndStreams(t *testing.T) {
	out := shapeChatGPT([]byte(`{"model":"m","input":"hi","temperature":1,"max_output_tokens":5,"previous_response_id":"r","user":"u","stream":false,"store":true}`))
	for _, k := range chatgptDrops {
		if gjson.GetBytes(out, k).Exists() {
			t.Errorf("%s was kept: %s", k, out)
		}
	}
	if !gjson.GetBytes(out, "stream").Bool() || gjson.GetBytes(out, "store").Bool() {
		t.Fatalf("%s", out)
	}
	if gjson.GetBytes(out, "input.0.role").String() != "user" || gjson.GetBytes(out, "input.0.content").String() != "hi" {
		t.Fatalf("a string input is one user turn: %s", out)
	}
}

func TestChatGPTMovesClientToolsIntoAdditionalTools(t *testing.T) {
	out := shapeChatGPT([]byte(`{"input":[{"type":"message","role":"system","content":"s"}],"tools":[
		{"type":"function","name":"read"},{"type":"web_search"},{"type":"image_generation"},
		{"type":"namespace","name":"ns","tools":[{"type":"custom","name":"note"}]}]}`))
	if got := gjson.GetBytes(out, "tools").Raw; got != `[{"type":"web_search"}]` {
		t.Fatalf("hosted tools: %s", got)
	}
	first := gjson.GetBytes(out, "input.0")
	if first.Get("type").String() != "additional_tools" || first.Get("tools.#").Int() != 2 || first.Get("tools.1.name").String() != "note" {
		t.Fatalf("additional tools: %s", first.Raw)
	}
	if gjson.GetBytes(out, "input.1.role").String() != "developer" {
		t.Fatalf("the system role stays system: %s", out)
	}
}

func TestChatGPTDropsAForcedChoiceNamingARemovedTool(t *testing.T) {
	out := shapeChatGPT([]byte(`{"input":"x","tools":[{"type":"image_generation"}],"tool_choice":{"type":"function","name":"gone"}}`))
	if gjson.GetBytes(out, "tool_choice").Exists() {
		t.Fatalf("%s", out)
	}
	kept := shapeChatGPT([]byte(`{"input":"x","tools":[{"type":"function","name":"read"}],"tool_choice":{"type":"function","name":"read"}}`))
	if !gjson.GetBytes(kept, "tool_choice").Exists() {
		t.Fatalf("%s", kept)
	}
}
