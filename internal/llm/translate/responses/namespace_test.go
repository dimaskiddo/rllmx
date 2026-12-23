package responses

import (
	"regexp"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

const namespacedRequest = `{"model":"m","tool_choice":{"type":"custom","namespace":"fs","name":"patch"},
 "tools":[{"type":"namespace","name":"fs","description":"Files","tools":[
   {"type":"function","name":"read","description":"Reads","strict":true,"parameters":{"type":"object"}},
   {"type":"custom","name":"patch"}]},
  {"type":"namespace","name":"db","tools":[{"type":"function","name":"read","parameters":{"type":"object"}}]},
  {"type":"custom","name":"shell","format":{"type":"grammar","syntax":"lark","definition":"x"}}],
 "input":[
  {"type":"message","role":"user","content":"go"},
  {"type":"custom_tool_call","call_id":"c1","namespace":"fs","name":"patch","input":"*** p"},
  {"type":"custom_tool_call_output","call_id":"c1","output":"ok"}]}`

func TestNamespacedToolsGetOneFlatNameEachForAnotherUpstream(t *testing.T) {
	r := readResponses(t, namespacedRequest, rctx())
	if len(r.Tools) != 4 {
		t.Fatalf("%+v", r.Tools)
	}
	valid := regexp.MustCompile(`^[A-Za-z0-9_-]{1,60}$`)
	seen := map[string]bool{}
	for _, tool := range r.Tools {
		if seen[tool.Name] || !valid.MatchString(tool.Name) {
			t.Errorf("%q is repeated or not a tool name", tool.Name)
		}
		seen[tool.Name] = true
	}
	if d := r.Tools[0].Description; !strings.Contains(d, "Files") || !strings.Contains(d, "Reads") {
		t.Errorf("description %q", d)
	}
	patch := r.Tools[1].Name
	if got := r.Messages[1].ToolCalls[0]; got.Name != patch || got.Declared != "patch" {
		t.Errorf("history calls %+v, the tool is %q", got, patch)
	}
	if r.ToolChoice == nil || r.ToolChoice.Name != patch {
		t.Errorf("choice %+v, the tool is %q", r.ToolChoice, patch)
	}
}

func TestAResponsesUpstreamGetsTheNamespacesBackAsTheyCame(t *testing.T) {
	c := translate.NewCtx(translate.FormatResponses, translate.FormatResponses)
	out, err := ResponsesCodec{}.WriteRequest(readResponses(t, namespacedRequest, c), c)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"tools.#": "3", "tools.0.type": "namespace", "tools.0.name": "fs", "tools.0.description": "Files",
		"tools.0.tools.0.name": "read", "tools.0.tools.0.strict": "true", "tools.0.tools.1.type": "custom",
		"tools.1.name": "db", "tools.1.tools.0.name": "read",
		"tools.2.type": "custom", "tools.2.format.definition": "x",
		"input.1.type": "custom_tool_call", "input.1.name": "patch", "input.1.namespace": "fs",
		"input.2.type":     "custom_tool_call_output",
		"tool_choice.type": "custom", "tool_choice.name": "patch", "tool_choice.namespace": "fs",
	} {
		if got := gjson.GetBytes(out, path).String(); got != want {
			t.Errorf("%s = %q, want %q in %s", path, got, want, out)
		}
	}
}

func TestACallOfANamespacedToolIsNamedAsTheClientDeclaredIt(t *testing.T) {
	c := rctx()
	flat := readResponses(t, namespacedRequest, c).Tools[0].Name
	named := func(where string, item gjson.Result) {
		t.Helper()
		if item.Get("name").String() != "read" || item.Get("namespace").String() != "fs" {
			t.Errorf("%s: %s", where, item.Raw)
		}
	}

	whole, err := ResponsesCodec{}.WriteResponse(&translate.Response{Message: translate.Message{
		Role: translate.RoleAssistant, ToolCalls: []translate.ToolCall{{ID: "c2", Name: flat, Arguments: "{}"}},
	}}, c)
	if err != nil {
		t.Fatal(err)
	}
	named("whole", gjson.GetBytes(whole, "output.0"))

	w := ResponsesCodec{}.NewStreamWriter(c)
	frames := w.Write(translate.Chunk{ToolCalls: []translate.ToolCallDelta{{ID: "c3", Name: flat, Arguments: "{}"}}})
	frames = append(frames, w.Write(translate.Chunk{FinishReason: translate.FinishToolCalls})...)
	frames = append(frames, w.Close()...)
	items := 0
	for _, f := range frames {
		g := gjson.ParseBytes(f.Data)
		if item := g.Get("item"); item.Get("type").String() == "function_call" {
			items++
			named(f.Event, item)
		}
		if f.Event == "response.completed" {
			items++
			named(f.Event, g.Get("response.output.0"))
		}
	}
	if items != 3 {
		t.Fatalf("%d of the added, done and completed items were seen", items)
	}
}

func TestANamespacedCallFromAResponsesUpstreamKeepsItsNamespace(t *testing.T) {
	c := translate.NewCtx(translate.FormatResponses, translate.FormatResponses)
	flat := readResponses(t, namespacedRequest, c).Tools[2].Name

	chunks := ResponsesCodec{}.NewStreamReader(c).Read("", []byte(`{"type":"response.output_item.added","item":{"type":"function_call","id":"i","call_id":"c","namespace":"db","name":"read"}}`))
	if len(chunks) != 1 || chunks[0].ToolCalls[0].Name != flat {
		t.Errorf("stream: %+v, want %q", chunks, flat)
	}
	resp, err := ResponsesCodec{}.ReadResponse([]byte(`{"output":[{"type":"function_call","call_id":"c","namespace":"db","name":"read","arguments":"{}"}]}`), c)
	if err != nil {
		t.Fatal(err)
	}
	if calls := resp.Message.ToolCalls; len(calls) != 1 || calls[0].Name != flat {
		t.Errorf("whole: %+v, want %q", calls, flat)
	}
}

func TestAContradictoryNamespaceDeclarationIsRefused(t *testing.T) {
	for name, body := range map[string]string{
		"one name as two kinds": `{"model":"m","tools":[{"type":"namespace","name":"fs","tools":[{"type":"function","name":"a"}]}],
		 "input":[{"type":"additional_tools","tools":[{"type":"namespace","name":"fs","tools":[{"type":"custom","name":"a"}]}]}]}`,
		"a choice nothing declares": `{"model":"m","input":"x","tool_choice":{"type":"function","namespace":"fs","name":"ghost"}}`,
	} {
		if _, err := (ResponsesCodec{}).ReadRequest([]byte(body), rctx()); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestARepeatedNamespacedToolIsDeclaredOnce(t *testing.T) {
	group := `{"type":"namespace","name":"functions","tools":[{"type":"function","name":"exec"}]}`
	c := rctx()
	r := readResponses(t, `{"model":"m","tools":[`+group+`],"input":[{"type":"additional_tools","tools":[`+group+`]},{"role":"user","content":"x"}]}`, c)
	if len(r.Tools) != 1 {
		t.Fatalf("%+v", r.Tools)
	}
	// A model may answer with the name it knows instead of the flat one.
	for _, echo := range []string{"exec", "functions.exec"} {
		out, err := ResponsesCodec{}.WriteResponse(&translate.Response{Message: translate.Message{
			ToolCalls: []translate.ToolCall{{ID: "c", Name: echo, Arguments: "{}"}},
		}}, c)
		if err != nil {
			t.Fatal(err)
		}
		item := gjson.GetBytes(out, "output.0")
		if item.Get("name").String() != "exec" || item.Get("namespace").String() != "functions" {
			t.Errorf("%s: %s", echo, item.Raw)
		}
	}
}
