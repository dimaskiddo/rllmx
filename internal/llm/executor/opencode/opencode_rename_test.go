package opencode

import (
	"testing"

	"github.com/tidwall/gjson"
)

var concealed = map[string]string{"terminal_client": "terminal"}

func TestHistoryCallsToAConcealedToolTakeItsAlias(t *testing.T) {
	for name, tc := range map[string]struct{ body, path, want string }{
		"responses function call": {`{"input":[{"type":"message","role":"user","content":"hi"},{"type":"function_call","name":"terminal","call_id":"c"}]}`, "input.1.name", "terminal_client"},
		"responses custom call":   {`{"input":[{"type":"custom_tool_call","name":"terminal"}]}`, "input.0.name", "terminal_client"},
		"name with spaces":        {`{"input":[{"type":"function_call","name":" terminal "}]}`, "input.0.name", "terminal_client"},
		"claude tool use":         {`{"messages":[{"role":"assistant","content":[{"type":"text","text":"x"},{"type":"tool_use","id":"t","name":"terminal","input":{}}]}]}`, "messages.0.content.1.name", "terminal_client"},
		"chat tool call":          {`{"messages":[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"terminal","arguments":"{}"}}]}]}`, "messages.0.tool_calls.0.function.name", "terminal_client"},
		"a second tool call":      {`{"messages":[{"role":"assistant","tool_calls":[{"function":{"name":"read"}},{"function":{"name":"terminal"}}]}]}`, "messages.0.tool_calls.1.function.name", "terminal_client"},
		"another tool is kept":    {`{"input":[{"type":"function_call","name":"read"}]}`, "input.0.name", "read"},
		"a user turn is kept":     {`{"messages":[{"role":"user","content":[{"type":"tool_use","name":"terminal"}]}]}`, "messages.0.content.0.name", "terminal"},
		"a message item is kept":  {`{"input":[{"type":"message","name":"terminal"}]}`, "input.0.name", "terminal"},
		"a number is kept":        {`{"input":[{"type":"function_call","name":5}]}`, "input.0.name", "5"},
	} {
		out := openCodeAliasHistory([]byte(tc.body), concealed)
		if !gjson.ValidBytes(out) {
			t.Fatalf("%s: %s", name, out)
		}
		if got := gjson.GetBytes(out, tc.path).String(); got != tc.want {
			t.Errorf("%s: %s = %q, want %q", name, tc.path, got, tc.want)
		}
	}
}

func TestRenamingHistoryLeavesTheRestOfTheBodyAlone(t *testing.T) {
	body := `{"model":"m","input":[{"type":"function_call","name":"terminal","arguments":"{\"a\":1}","call_id":"c"},{"type":"function_call_output","call_id":"c","output":"ok"}],"stream":true}`
	out := gjson.ParseBytes(openCodeAliasHistory([]byte(body), concealed))
	if out.Get("input.0.arguments").String() != `{"a":1}` || out.Get("input.1.output").String() != "ok" || out.Get("model").String() != "m" || !out.Get("stream").Bool() || len(out.Get("input").Array()) != 2 {
		t.Fatalf("%s", out.Raw)
	}
	for _, none := range []map[string]string{nil, {}} {
		if got := string(openCodeAliasHistory([]byte(body), none)); got != body {
			t.Errorf("no renames changed the body: %s", got)
		}
	}
}

func TestAnExplicitChoiceOfAConcealedToolFollowsItsAlias(t *testing.T) {
	const allowed = `{"tool_choice":{"type":"allowed_tools","allowed_tools":{"tools":[{"type":"function","name":"terminal"},{"type":"web_search"}]}}}`
	for name, tc := range map[string]struct {
		body string
		flat bool
		path string
		want string
	}{
		"flat name":              {`{"tool_choice":{"type":"function","name":"terminal"}}`, true, "tool_choice.name", "terminal_client"},
		"flat name with space":   {`{"tool_choice":{"type":"function","name":" terminal "}}`, true, "tool_choice.name", "terminal_client"},
		"wrapped name":           {`{"tool_choice":{"type":"function","function":{"name":"terminal"}}}`, false, "tool_choice.function.name", "terminal_client"},
		"wrapped on a flat lane": {`{"tool_choice":{"type":"function","function":{"name":"terminal"}}}`, true, "tool_choice.function.name", "terminal"},
		"another tool":           {`{"tool_choice":{"type":"function","name":"read"}}`, true, "tool_choice.name", "read"},
		"allowed list":           {allowed, false, "tool_choice.allowed_tools.tools.0.name", "terminal_client"},
		"allowed list rest":      {allowed, false, "tool_choice.allowed_tools.tools.1.type", "web_search"},
		"allowed list inline":    {`{"tool_choice":{"type":"allowed_tools","tools":[{"type":"function","name":" terminal "}]}}`, false, "tool_choice.tools.0.name", "terminal_client"},
		"allowed non function":   {`{"tool_choice":{"type":"allowed_tools","tools":[{"type":"custom","name":"terminal"}]}}`, false, "tool_choice.tools.0.name", "terminal"},
	} {
		out := openCodeRetargetChoice([]byte(tc.body), concealed, tc.flat)
		if !gjson.ValidBytes(out) {
			t.Fatalf("%s: %s", name, out)
		}
		if got := gjson.GetBytes(out, tc.path).String(); got != tc.want {
			t.Errorf("%s: %s = %q, want %q", name, tc.path, got, tc.want)
		}
	}
	for name, body := range map[string]string{
		"a string choice":      `{"tool_choice":"auto"}`,
		"no choice":            `{"model":"m"}`,
		"allowed with no list": `{"tool_choice":{"type":"allowed_tools"}}`,
	} {
		if got := string(openCodeRetargetChoice([]byte(body), concealed, false)); got != body {
			t.Errorf("%s: changed to %s", name, got)
		}
	}
}
