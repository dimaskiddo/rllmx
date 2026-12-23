package openai

import (
	"context"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
)

// chatgptDrops are the fields the plan endpoint refuses; everything else passes.
var chatgptDrops = []string{
	"background", "conversation", "max_output_tokens", "max_tokens", "max_completion_tokens",
	"max_tool_calls", "metadata", "moderation", "multi_agent", "prompt",
	"prompt_cache_retention", "safety_identifier", "temperature", "top_logprobs",
	"top_p", "truncation", "user", "previous_response_id",
}

// maxToolDepth bounds how deep namespace wrappers are unwrapped.
const maxToolDepth = 5

// ChatGPT sends a Responses body to the public API a ChatGPT plan is billed on.
type ChatGPT struct {
	Default *executor.Default
}

// Execute shapes the body and sends it.
func (c *ChatGPT) Execute(ctx context.Context, req executor.Request) (executor.Response, error) {
	if req.Key == "" {
		return executor.Response{}, executor.ErrNoCredential
	}
	req.Body = shapeChatGPT(req.Body)
	return c.Default.Execute(ctx, req)
}

// shapeChatGPT drops what the endpoint refuses and moves client tools into an
// additional_tools input item, which is where the plan endpoint reads them.
func shapeChatGPT(b []byte) []byte {
	b = executor.SetValue(b, "stream", true)
	b = executor.SetValue(b, "store", false)
	for _, k := range chatgptDrops {
		b = executor.Remove(b, k)
	}
	b = chatgptInput(b)
	tools := gjson.GetBytes(b, "tools")
	if !tools.IsArray() {
		return b
	}
	hosted, client := splitTools(tools.Array(), 0)
	b = executor.SetRaw(b, "tools", "["+strings.Join(hosted, ",")+"]")
	names := map[string]bool{}
	for _, t := range client {
		names[cut(strings.TrimSpace(gjson.Get(t, "name").String()))] = true
	}
	b = fixToolChoice(b, names)
	if len(client) == 0 {
		return b
	}
	item := `{"type":"additional_tools","role":"developer","tools":[` + strings.Join(client, ",") + `]}`
	in := gjson.GetBytes(b, "input")
	if !in.IsArray() {
		return b
	}
	return executor.SetRaw(b, "input", "["+item+inputTail(in)+"]")
}

// chatgptInput reads a string input as one user turn, filters the tools of an
// existing additional_tools item and turns the system role into developer.
func chatgptInput(b []byte) []byte {
	in := gjson.GetBytes(b, "input")
	if in.Type == gjson.String {
		turn, _ := sjson.Set(`{"role":"user"}`, "content", in.String())
		return executor.SetRaw(b, "input", "["+turn+"]")
	}
	if !in.IsArray() {
		return executor.SetRaw(b, "input", "[]")
	}
	items := in.Array()
	out := make([]string, 0, len(items))
	for _, it := range items {
		raw := it.Raw
		if it.Get("type").String() == "additional_tools" {
			hosted, client := splitTools(it.Get("tools").Array(), 0)
			raw, _ = sjson.SetRaw(raw, "tools", "["+strings.Join(append(hosted, client...), ",")+"]")
		}
		if it.Get("role").String() == "system" {
			raw, _ = sjson.Set(raw, "role", "developer")
		}
		out = append(out, raw)
	}
	return executor.SetRaw(b, "input", "["+strings.Join(out, ",")+"]")
}

// splitTools keeps the tool types the endpoint accepts: hosted search runs on
// the server, function and custom tools run on the client. A namespace is
// unwrapped; any other type is dropped rather than failing the request.
func splitTools(tools []gjson.Result, depth int) (hosted, client []string) {
	if depth > maxToolDepth {
		return nil, nil
	}
	for _, t := range tools {
		switch t.Get("type").String() {
		case "namespace":
			h, c := splitTools(t.Get("tools").Array(), depth+1)
			hosted, client = append(hosted, h...), append(client, c...)
		case "web_search", "web_search_preview":
			hosted = append(hosted, t.Raw)
		case "function", "custom":
			client = append(client, t.Raw)
		}
	}
	return hosted, client
}

// inputTail is the existing input items, each led by a comma, for an item put in
// front of them.
func inputTail(in gjson.Result) string {
	var b strings.Builder
	for _, it := range in.Array() {
		b.WriteByte(',')
		b.WriteString(it.Raw)
	}
	return b.String()
}
