package google

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

var testPlaceholders = []string{"PLACEHOLDER-G", "PLACEHOLDER-V"}

func plan(model, gemini string) gjson.Result {
	return gjson.ParseBytes(interactionsBody(model, []byte(gemini), testPlaceholders))
}

func TestAPlainTurnBecomesAStatelessStreamedInteraction(t *testing.T) {
	got := plan("models/gemini-4-hydrogen", `{"systemInstruction":{"parts":[{"text":"be brief"},{"text":"and kind"}]},`+
		`"contents":[{"role":"user","parts":[{"text":"hi"},{"text":"   "}]}],`+
		`"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH","includeThoughts":true},"maxOutputTokens":512,"temperature":0.2,"topP":0.9,"stopSequences":["END"]}}`)
	if got.Get("model").String() != "gemini-4-hydrogen" || got.Get("store").Bool() || !got.Get("stream").Bool() {
		t.Fatalf("%s", got.Raw)
	}
	if got.Get("system_instruction").String() != "be brief\nand kind" {
		t.Fatalf("%s", got.Get("system_instruction").Raw)
	}
	steps := got.Get("input").Array()
	if len(steps) != 1 || steps[0].Get("type").String() != "user_input" || len(steps[0].Get("content").Array()) != 1 || steps[0].Get("content.0.text").String() != "hi" {
		t.Fatalf("%s", got.Get("input").Raw)
	}
	gc := got.Get("generation_config")
	if gc.Get("thinking_level").String() != "high" || gc.Get("thinking_summaries").String() != "auto" || gc.Get("max_output_tokens").Int() != 512 ||
		gc.Get("temperature").Float() != 0.2 || gc.Get("top_p").Float() != 0.9 || gc.Get("stop_sequences.0").String() != "END" {
		t.Fatalf("%s", gc.Raw)
	}
}

func TestThinkingSummariesAreAskedForUnlessTheClientTurnedThemOff(t *testing.T) {
	off := plan("m", `{"contents":[],"generationConfig":{"thinkingConfig":{"thinkingLevel":"low","includeThoughts":false}}}`)
	if off.Get("generation_config.thinking_level").String() != "low" || off.Get("generation_config.thinking_summaries").Exists() {
		t.Fatalf("%s", off.Raw)
	}
	none := plan("m", `{"contents":[],"generationConfig":{"maxOutputTokens":5}}`)
	if none.Get("generation_config.thinking_level").Exists() || none.Get("generation_config.thinking_summaries").Exists() {
		t.Fatalf("%s", none.Raw)
	}
}

func TestToolsAreFlattenedAndTheirChoiceIsMapped(t *testing.T) {
	tools := `"tools":[{"functionDeclarations":[{"name":"a","description":"A","parameters":{"type":"object","properties":{"x":{"type":"string"}}}},{"name":"b","parametersJsonSchema":{"type":"object"}},{"name":"c"}]}]`
	got := plan("m", `{"contents":[],`+tools+`}`)
	list := got.Get("tools").Array()
	if len(list) != 3 || list[0].Get("type").String() != "function" || list[0].Get("name").String() != "a" || list[0].Get("description").String() != "A" ||
		!list[0].Get("parameters.properties.x").Exists() || list[1].Get("parameters.type").String() != "object" || list[2].Get("parameters.type").String() != "object" || list[2].Get("description").String() != "" {
		t.Fatalf("%s", got.Get("tools").Raw)
	}
	for name, tc := range map[string]struct{ cfg, want string }{
		"auto":        {`{"functionCallingConfig":{"mode":"AUTO"}}`, ""},
		"none":        {`{"functionCallingConfig":{"mode":"NONE"}}`, `"none"`},
		"any":         {`{"functionCallingConfig":{"mode":"ANY"}}`, `"any"`},
		"named":       {`{"functionCallingConfig":{"mode":"any","allowedFunctionNames":["a"]}}`, `{"allowed_tools":{"mode":"any","tools":["a"]}}`},
		"unknown":     {`{"functionCallingConfig":{"mode":"weird"}}`, ""},
		"no function": {`{}`, ""},
	} {
		raw := plan("m", `{"contents":[],`+tools+`,"toolConfig":`+tc.cfg+`}`).Get("generation_config.tool_choice").Raw
		if raw != tc.want {
			t.Errorf("%s: %q, want %q", name, raw, tc.want)
		}
	}
	if got := plan("m", `{"contents":[],"toolConfig":{"functionCallingConfig":{"mode":"ANY"}}}`); got.Get("generation_config.tool_choice").Exists() || got.Get("tools").Exists() {
		t.Fatalf("a choice with no tools was sent: %s", got.Raw)
	}
}

func TestASignedTurnLeadsWithItsThoughtsAndKeepsTheCallsOwnSignature(t *testing.T) {
	got := plan("m", `{"contents":[{"role":"model","parts":[`+
		`{"text":"calling","thoughtSignature":""},`+
		`{"functionCall":{"id":"c1","name":"read","args":{"p":1}},"thoughtSignature":"gaip1:T1,T2:OWN"},`+
		`{"functionCall":{"name":"write","args":{}},"thoughtSignature":"SECOND"}]}]}`).Get("input").Array()
	var types []string
	for _, s := range got {
		types = append(types, s.Get("type").String())
	}
	if strings.Join(types, ",") != "thought,thought,model_output,function_call,function_call" {
		t.Fatalf("%v", types)
	}
	if got[0].Get("signature").String() != "T1" || got[1].Get("signature").String() != "T2" {
		t.Fatalf("%s", got[0].Raw+got[1].Raw)
	}
	if c := got[3]; c.Get("id").String() != "c1" || c.Get("name").String() != "read" || c.Get("arguments.p").Int() != 1 || c.Get("signature").String() != "OWN" {
		t.Fatalf("%s", c.Raw)
	}
	if c := got[4]; c.Get("id").String() != "call_1" || c.Get("signature").String() != "SECOND" {
		t.Fatalf("%s", c.Raw)
	}
}

func TestAThoughtThatCannotBeReplayedIsDroppedAndAnUnsignedFirstCallIsSkipped(t *testing.T) {
	got := plan("m", `{"contents":[{"role":"model","parts":[`+
		`{"thought":true,"text":"unsigned reasoning"},`+
		`{"thought":true,"text":"placeholder","thoughtSignature":"PLACEHOLDER-G"},`+
		`{"functionCall":{"name":"a","args":{}},"thoughtSignature":"PLACEHOLDER-V"}]}]}`).Get("input").Array()
	if len(got) != 1 || got[0].Get("type").String() != "function_call" || got[0].Get("signature").String() != "skip_thought_signature_validator" {
		t.Fatalf("%v", got)
	}
}

func TestASignedThoughtKeepsItsSummaryAndSparesTheNextCallTheSkipMarker(t *testing.T) {
	got := plan("m", `{"contents":[{"role":"model","parts":[`+
		`{"thought":true,"text":"I looked","thoughtSignature":"SIG"},`+
		`{"functionCall":{"name":"a","args":{}}}]}]}`).Get("input").Array()
	if len(got) != 2 || got[0].Get("signature").String() != "SIG" || got[0].Get("summary.0.text").String() != "I looked" || got[1].Get("signature").Exists() {
		t.Fatalf("%v", got)
	}
}

func TestAnAnswerWithoutAnIDTakesTheOldestOpenCallOfItsName(t *testing.T) {
	got := plan("m", `{"contents":[`+
		`{"role":"model","parts":[{"functionCall":{"name":"f","args":{}},"thoughtSignature":"S1"},{"functionCall":{"name":"f","args":{}},"thoughtSignature":"S2"},{"functionCall":{"id":"keep","name":"g","args":{}},"thoughtSignature":"S3"}]},`+
		`{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"result":{"result":"one"}}}},{"functionResponse":{"name":"f","response":{"ok":true}}},{"functionResponse":{"id":"keep","name":"g","response":"plain"}},{"text":"then"}]}]}`).Get("input").Array()
	results := []gjson.Result{}
	for _, s := range got {
		if s.Get("type").String() == "function_result" {
			results = append(results, s)
		}
	}
	if len(results) != 3 || results[0].Get("call_id").String() != "call_1" || results[1].Get("call_id").String() != "call_2" || results[2].Get("call_id").String() != "keep" {
		t.Fatalf("%v", results)
	}
	if results[0].Get("result").String() != "one" || results[1].Get("result").String() != `{"ok":true}` || results[2].Get("result").String() != "plain" || results[0].Get("is_error").Bool() {
		t.Fatalf("%v", results)
	}
	if last := got[len(got)-1]; last.Get("type").String() != "user_input" || last.Get("content.0.text").String() != "then" {
		t.Fatalf("%s", last.Raw)
	}
}

func TestMediaPartsBecomeTheirOwnContentTypes(t *testing.T) {
	got := plan("m", `{"contents":[{"role":"user","parts":[`+
		`{"inlineData":{"mimeType":"image/png","data":"AAAA"}},`+
		`{"inline_data":{"mime_type":"audio/wav","data":"BBBB"}},`+
		`{"fileData":{"mimeType":"video/mp4","fileUri":"https://x.example/v"}},`+
		`{"inlineData":{"mimeType":"application/pdf","data":"CCCC"}}]}]}`).Get("input.0.content").Array()
	want := []string{"image", "audio", "video", "document"}
	if len(got) != 4 {
		t.Fatalf("%v", got)
	}
	for i, w := range want {
		if got[i].Get("type").String() != w {
			t.Errorf("%d: %s", i, got[i].Raw)
		}
	}
	if got[0].Get("mime_type").String() != "image/png" || got[0].Get("data").String() != "AAAA" || got[2].Get("uri").String() != "https://x.example/v" {
		t.Fatalf("%v", got)
	}
}

func TestABodyThatIsNotAnObjectGivesAnEmptyInteraction(t *testing.T) {
	got := gjson.ParseBytes(interactionsBody("m", []byte(`[1]`), nil))
	if !got.Get("input").IsArray() || len(got.Get("input").Array()) != 0 || got.Get("stream").Bool() != true {
		t.Fatalf("%s", got.Raw)
	}
}

// A native client may write the REST body in snake_case, as the outer keys
// already allow; every inner key reads both spellings.
func TestSnakeCaseInnerKeysAreReadLikeCamelCase(t *testing.T) {
	got := plan("m", `{"contents":[],"system_instruction":{"parts":[{"text":"s"}]},`+
		`"tools":[{"function_declarations":[{"name":"a","parameters_json_schema":{"type":"object","properties":{"x":{}}}}]}],`+
		`"tool_config":{"function_calling_config":{"mode":"ANY","allowed_function_names":["a"]}},`+
		`"generation_config":{"thinking_config":{"thinking_level":"HIGH","include_thoughts":false},"max_output_tokens":7,"top_p":0.5,"stop_sequences":["E"],"temperature":1}}`)
	if got.Get("tools.0.name").String() != "a" || !got.Get("tools.0.parameters.properties.x").Exists() {
		t.Fatalf("tools: %s", got.Raw)
	}
	if got.Get("generation_config.tool_choice.allowed_tools.tools.0").String() != "a" {
		t.Fatalf("tool choice: %s", got.Get("generation_config").Raw)
	}
	gc := got.Get("generation_config")
	if gc.Get("thinking_level").String() != "high" || gc.Get("thinking_summaries").Exists() || gc.Get("max_output_tokens").Int() != 7 ||
		gc.Get("top_p").Float() != 0.5 || gc.Get("stop_sequences.0").String() != "E" || gc.Get("temperature").Float() != 1 {
		t.Fatalf("%s", gc.Raw)
	}
}
