package pipeline

import (
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/tests"
)

const planEvents = `data: {"event_type":"step.start","index":0,"step":{"type":"thought"}}` + "\n\n" +
	`data: {"event_type":"step.delta","index":0,"delta":{"type":"thought_summary","content":{"text":"checking"}}}` + "\n\n" +
	`data: {"event_type":"step.delta","index":0,"delta":{"type":"thought_signature","signature":"T1"}}` + "\n\n" +
	`data: {"event_type":"step.stop","index":0}` + "\n\n" +
	`data: {"event_type":"step.start","index":1,"step":{"type":"model_output","content":[{"type":"text","text":"Reading it."}]}}` + "\n\n" +
	`data: {"event_type":"step.stop","index":1}` + "\n\n" +
	`data: {"event_type":"step.start","index":2,"step":{"type":"function_call","id":"call-1","name":"read_file","arguments":{"path":"a.txt"},"signature":"OWN"}}` + "\n\n" +
	`data: {"event_type":"step.stop","index":2}` + "\n\n" +
	`data: {"event_type":"interaction.completed","interaction":{"status":"requires_action","usage":{"total_input_tokens":11,"total_output_tokens":4,"total_thought_tokens":2,"total_tokens":17}}}` + "\n\n"

// A plain chat call, answered with an Interactions stream, comes back to the
// client as an ordinary completion with its tool call, and the call is billed.
func TestAChatCallToTheGoogleAIPlanAnswersAsACompletion(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Body: planEvents})
	r.conn("gaip", "PLAN-TOKEN")
	body := `{"model":"gaip/gm-plan","messages":[{"role":"user","content":"read it"}],` +
		`"tools":[{"type":"function","function":{"name":"read_file","description":"read","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}]}`
	out, _ := r.do("/v1/chat/completions", body)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	msg := gjson.GetBytes(out.Body, "choices.0.message")
	if msg.Get("content").String() != "Reading it." || msg.Get("tool_calls.0.function.name").String() != "read_file" || msg.Get("tool_calls.0.function.arguments").String() != `{"path":"a.txt"}` {
		t.Fatalf("%s", out.Body)
	}
	if gjson.GetBytes(out.Body, "choices.0.finish_reason").String() != "tool_calls" || gjson.GetBytes(out.Body, "usage.completion_tokens").Int() != 6 {
		t.Fatalf("%s", out.Body)
	}
	call := r.up.Calls()[0]
	if call.Path != "/v1beta/interactions:createPerUserQuota" || auth(call) != "Bearer PLAN-TOKEN" {
		t.Fatalf("%s %v", call.Path, call.Header)
	}
	sent := gjson.ParseBytes(call.Body)
	if !sent.Get("stream").Bool() || sent.Get("store").Bool() || sent.Get("input.0.content.0.text").String() != "read it" || sent.Get("tools.0.name").String() != "read_file" {
		t.Fatalf("%s", call.Body)
	}
}

func TestAnUpfrontPlanErrorIsTheClientsErrorInItsOwnFormat(t *testing.T) {
	r := newRig(t, tests.Reply{Status: 429, ContentType: "application/json", Body: `{"error":{"code":429,"message":"Please upgrade your tier"}}`})
	r.conn("gaip", "PLAN-TOKEN")
	out, _ := r.do("/v1/chat/completions", `{"model":"gaip/gm-plan","messages":[{"role":"user","content":"hi"}]}`)
	if out.Status != 400 || gjson.GetBytes(out.Body, "error.message").String() == "" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

// A client that keeps one signature per call hands back what the plan needs: the
// signed thought rides inside the call's signature and comes out as a thought step
// of its own before the call.
func TestASignedThoughtSurvivesAClientThatKeepsOnlyTheCallsSignature(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Body: planEvents}, tests.Reply{ContentType: "text/event-stream", Body: planEvents})
	r.conn("gaip", "PLAN-TOKEN")
	turn := `{"model":"gaip/gm-plan","messages":[{"role":"user","content":"read it"},` +
		`{"role":"assistant","content":"Reading it.","tool_calls":[{"id":"call-1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.txt\"}"},"extra_content":{"google":{"thought_signature":"gaip1:T1:OWN"}}}]},` +
		`{"role":"tool","tool_call_id":"call-1","content":"file text"}],` +
		`"tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}]}`
	if out, _ := r.do("/v1/chat/completions", turn); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	var types []string
	for _, s := range gjson.GetBytes(r.up.Calls()[0].Body, "input").Array() {
		types = append(types, s.Get("type").String())
	}
	input := gjson.GetBytes(r.up.Calls()[0].Body, "input").Array()
	want := []string{"user_input", "thought", "model_output", "function_call", "function_result"}
	if len(types) != len(want) {
		t.Fatalf("%v", types)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("%v", types)
		}
	}
	if input[1].Get("signature").String() != "T1" || input[3].Get("signature").String() != "OWN" || input[4].Get("call_id").String() != "call-1" || input[4].Get("result").String() != "file text" {
		t.Fatalf("%s", gjson.GetBytes(r.up.Calls()[0].Body, "input").Raw)
	}
}
