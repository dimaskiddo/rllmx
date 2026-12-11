package pipeline

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/tests"
)

const (
	loopNudgeRow = `{"toolLoopMode":"nudge"}`
	loopBlockRow = `{"toolLoopMode":"block"}`
	// secretArg must never reach a log, a counter or a refusal.
	secretArg = "SECRET-PATH-9f3a"
)

var loopCaller = identity.Caller{ID: "k"}

// openAILoop is a chat request whose last three turns repeat one call.
func openAILoop(model string, repeats int) string {
	var b strings.Builder
	b.WriteString(`{"model":"` + model + `","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"read it"}`)
	for i := range repeats {
		id := `call_` + string(rune('a'+i))
		b.WriteString(`,{"role":"assistant","content":null,"tool_calls":[{"id":"` + id + `","type":"function","function":{"name":"read","arguments":"{\"path\":\"` + secretArg + `\",\"n\":1}"}}]}`)
		b.WriteString(`,{"role":"tool","tool_call_id":"` + id + `","content":"nope"}`)
	}
	b.WriteString(`]}`)
	return b.String()
}

func claudeLoop(model string, repeats int) string {
	var b strings.Builder
	b.WriteString(`{"model":"` + model + `","max_tokens":50,"system":"be brief","messages":[{"role":"user","content":"read it"}`)
	for i := range repeats {
		id := `toolu_` + string(rune('a'+i))
		b.WriteString(`,{"role":"assistant","content":[{"type":"tool_use","id":"` + id + `","name":"read","input":{"n":1,"path":"` + secretArg + `"}}]}`)
		b.WriteString(`,{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + id + `","content":"nope"}]}`)
	}
	b.WriteString(`]}`)
	return b.String()
}

func responsesLoop(model string, repeats int) string {
	var b strings.Builder
	b.WriteString(`{"model":"` + model + `","instructions":"be brief","input":[{"type":"message","role":"user","content":"read it"}`)
	for i := range repeats {
		id := `fc_` + string(rune('a'+i))
		b.WriteString(`,{"type":"function_call","call_id":"` + id + `","name":"read","arguments":"{\"path\":\"` + secretArg + `\",\"n\":1}"}`)
		b.WriteString(`,{"type":"function_call_output","call_id":"` + id + `","output":"nope"}`)
	}
	b.WriteString(`]}`)
	return b.String()
}

var loopFormats = []struct {
	name, path string
	body       func(string, int) string
}{
	{"openai", "/v1/chat/completions", openAILoop},
	{"claude", "/v1/messages", claudeLoop},
	{"responses", "/v1/responses", responsesLoop},
}

func loopRig(t *testing.T, row string) *rig {
	t.Helper()
	r := newRig(t,
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("wire", "k1")
	r.p.d.Settings = tests.Settings{JSON: row}
	return r
}

func TestAnOffSettingLeavesALoopAlone(t *testing.T) {
	for _, f := range loopFormats {
		r := loopRig(t, `{"toolLoopMode":"off"}`)
		out := r.runWith(loopCaller, f.path, f.body("wire/short", 4), nil)
		if out.Status != 200 {
			t.Fatalf("%s: %d %s", f.name, out.Status, out.Body)
		}
		if strings.Contains(string(r.up.Calls()[0].Body), "repeated the same tool call") {
			t.Fatalf("%s: off added the note", f.name)
		}
	}
	// A value nobody defined is off too.
	r := loopRig(t, `{"toolLoopMode":"destroy"}`)
	if out := r.runWith(loopCaller, "/v1/chat/completions", openAILoop("wire/short", 4), nil); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestNoStoredSettingNudgesALoop(t *testing.T) {
	r := loopRig(t, `{}`)
	out := r.runWith(loopCaller, "/v1/chat/completions", openAILoop("wire/short", 4), nil)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if n := strings.Count(string(r.up.Calls()[0].Body), "repeated the same tool call"); n != 1 {
		t.Fatalf("a row that never stored the setting added the note %d times", n)
	}
}

func TestBlockRefusesALoopInTheClientsFormatWithNoUpstreamCall(t *testing.T) {
	want := map[string]string{"openai": "error.type", "claude": "error.type", "responses": "error.type"}
	for _, f := range loopFormats {
		r := loopRig(t, loopBlockRow)
		out := r.runWith(loopCaller, f.path, f.body("wire/short", 3), nil)
		if out.Status != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", f.name, out.Status, out.Body)
		}
		if gjson.GetBytes(out.Body, want[f.name]).String() != "invalid_request_error" {
			t.Errorf("%s: not shaped as the client's error: %s", f.name, out.Body)
		}
		if !strings.Contains(string(out.Body), "repeated") || strings.Contains(string(out.Body), secretArg) {
			t.Errorf("%s: the refusal is wrong or repeats an argument: %s", f.name, out.Body)
		}
		if n := len(r.up.Calls()); n != 0 {
			t.Fatalf("%s: %d upstream calls for a blocked loop", f.name, n)
		}
		if row := r.last(); row.ErrorClass != "invalid_request" || row.Status != 400 {
			t.Errorf("%s: the usage row says %q %d", f.name, row.ErrorClass, row.Status)
		}
	}
}

func TestBlockLeavesAnOrdinaryConversationAlone(t *testing.T) {
	r := loopRig(t, loopBlockRow)
	if out := r.runWith(loopCaller, "/v1/chat/completions", openAILoop("wire/short", 2), nil); out.Status != 200 {
		t.Fatalf("two repeats: %d %s", out.Status, out.Body)
	}
	body := `{"model":"wire/short","messages":[{"role":"user","content":"hi"}]}`
	if out := r.runWith(loopCaller, "/v1/chat/completions", body, nil); out.Status != 200 {
		t.Fatalf("a plain chat: %d %s", out.Status, out.Body)
	}
}

func TestNudgeAddsOneSentenceToTheSystemPromptAndKeepsTheToolPairs(t *testing.T) {
	for _, f := range loopFormats {
		r := loopRig(t, loopNudgeRow)
		before := f.body("wire/short", 3)
		out := r.runWith(loopCaller, f.path, before, nil)
		if out.Status != 200 {
			t.Fatalf("%s: %d %s", f.name, out.Status, out.Body)
		}
		sent := string(r.up.Calls()[0].Body)
		if !strings.Contains(sent, "repeated the same tool call") {
			t.Fatalf("%s: the note never reached the upstream: %s", f.name, sent)
		}
		if n := strings.Count(sent, "repeated the same tool call"); n != 1 {
			t.Errorf("%s: the note is in the body %d times", f.name, n)
		}
		// Every call still has its result: three calls, three results, same ids.
		calls := gjson.GetBytes(r.up.Calls()[0].Body, `messages.#(tool_calls)#`).Array()
		results := gjson.GetBytes(r.up.Calls()[0].Body, `messages.#(role=="tool")#`).Array()
		if len(calls) != 3 || len(results) != 3 {
			t.Errorf("%s: %d calls and %d results after the nudge: %s", f.name, len(calls), len(results), sent)
		}
		if !strings.Contains(sent, "be brief") {
			t.Errorf("%s: the nudge replaced the operator's own system prompt", f.name)
		}
	}
}

func TestANudgedRequestIsKeptOutOfTheResponseCache(t *testing.T) {
	loop := openAILoop(nodeID+"/gpt-x", 3)
	// Control: with the check off, the same request is stored and then replayed,
	// so the cache is really in play and the nudge is what keeps it out.
	ctl := newCacheRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	ctl.p.d.Settings = tests.Settings{JSON: `{"responseCache":{"enabled":true,"ttlSeconds":600,"maxEntryKb":512},"toolLoopMode":"off"}`}
	ctl.send(ctl.use(loop))
	if second, _ := ctl.send(ctl.use(loop)); second.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("the control did not hit the cache: %v", second.Header)
	}

	r := newCacheRig(t,
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.p.d.Settings = tests.Settings{JSON: `{"responseCache":{"enabled":true,"ttlSeconds":600,"maxEntryKb":512},"toolLoopMode":"nudge"}`}
	for i := range 2 {
		out, _ := r.send(r.use(loop))
		if out.Status != 200 || out.Header.Get(CacheHeader) == "hit" {
			t.Fatalf("send %d: %d %v", i, out.Status, out.Header)
		}
	}
	if n := len(r.up.Calls()); n != 2 {
		t.Fatalf("%d upstream calls, want both to reach it", n)
	}
}

func TestTheNoteSurvivesAComboMembersFreshRead(t *testing.T) {
	r := comboRig(t, []string{"wire/short"}, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("wire", "k1")
	r.p.d.Settings = tests.Settings{JSON: loopNudgeRow}
	out := r.runWith(loopCaller, "/v1/chat/completions", openAILoop("chain", 3), nil)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if !strings.Contains(string(r.up.Calls()[0].Body), "repeated the same tool call") {
		t.Fatalf("the member's request lost the note: %s", r.up.Calls()[0].Body)
	}
}

func TestMalformedArgumentsPassThroughUnchanged(t *testing.T) {
	for _, args := range []string{`not json`, `[1,2]`, `{"a":1,"a":2}`, strings.Repeat("x", maxLoopArgs+1)} {
		var b strings.Builder
		b.WriteString(`{"model":"wire/short","messages":[{"role":"user","content":"go"}`)
		for i := range 4 {
			id := "c" + string(rune('a'+i))
			quoted, _ := jsonString(args)
			b.WriteString(`,{"role":"assistant","content":null,"tool_calls":[{"id":"` + id + `","type":"function","function":{"name":"read","arguments":` + quoted + `}}]}`)
			b.WriteString(`,{"role":"tool","tool_call_id":"` + id + `","content":"x"}`)
		}
		b.WriteString(`]}`)
		for _, row := range []string{loopBlockRow, loopNudgeRow} {
			r := loopRig(t, row)
			if out := r.runWith(loopCaller, "/v1/chat/completions", b.String(), nil); out.Status != 200 {
				t.Fatalf("%.20q under %s: %d %s", args, row, out.Status, out.Body)
			}
			if strings.Contains(string(r.up.Calls()[0].Body), "repeated the same tool call") {
				t.Fatalf("%.20q was nudged", args)
			}
		}
	}
}

func TestADifferentArgumentOrOrderOfKeysDecidesWhetherItIsTheSameCall(t *testing.T) {
	mk := func(argsPerTurn ...string) string {
		var b strings.Builder
		b.WriteString(`{"model":"wire/short","messages":[{"role":"user","content":"go"}`)
		for i, a := range argsPerTurn {
			id := "c" + string(rune('a'+i))
			q, _ := jsonString(a)
			b.WriteString(`,{"role":"assistant","content":null,"tool_calls":[{"id":"` + id + `","type":"function","function":{"name":"read","arguments":` + q + `}}]}`)
			b.WriteString(`,{"role":"tool","tool_call_id":"` + id + `","content":"x"}`)
		}
		b.WriteString(`]}`)
		return b.String()
	}
	status := func(body string) int {
		r := loopRig(t, loopBlockRow)
		return r.runWith(loopCaller, "/v1/chat/completions", body, nil).Status
	}
	if got := status(mk(`{"a":1,"b":2}`, `{ "b": 2, "a": 1 }`, `{"b":2,"a":1}`)); got != 400 {
		t.Errorf("the same call spelled three ways: %d", got)
	}
	if got := status(mk(`{"path":"a"}`, `{"path":"b"}`, `{"path":"c"}`)); got != 200 {
		t.Errorf("three different files: %d", got)
	}
	if got := status(mk(`{"stream":true}`, `{"stream":false}`, `{"stream":true}`)); got != 200 {
		t.Errorf("a stream argument was treated as noise: %d", got)
	}
	if got := status(mk(``, `{}`, ` {} `)); got != 400 {
		t.Errorf("empty arguments are an empty object: %d", got)
	}
}

func TestOnlyAHashLeavesTheCheck(t *testing.T) {
	r := loopRig(t, loopBlockRow)
	r.runWith(loopCaller, "/v1/chat/completions", openAILoop("wire/short", 3), nil)
	for _, line := range r.log.Lines() {
		if strings.Contains(line, secretArg) {
			t.Fatalf("an argument reached the log: %s", line)
		}
	}
	if joined := strings.Join(r.log.Lines(), "\n"); !strings.Contains(joined, "TOOL-LOOP block repeat×3") {
		t.Fatalf("the block left no line:\n%s", joined)
	}

	n := loopRig(t, loopNudgeRow)
	n.runWith(loopCaller, "/v1/chat/completions", openAILoop("wire/short", 3), nil)
	joined := strings.Join(n.log.Lines(), "\n")
	if !strings.Contains(joined, "LOOP nudge repeat×3") || strings.Contains(joined, secretArg) {
		t.Fatalf("the route line is wrong:\n%s", joined)
	}
}

func TestTheRouterOwnCallsAreNeverChecked(t *testing.T) {
	r := loopRig(t, loopBlockRow)
	out := r.handle(Input{Path: "/v1/chat/completions", Body: []byte(openAILoop("wire/short", 5)), Caller: loopCaller, RequestID: "rid", Internal: true})
	if out.Status != 200 {
		t.Fatalf("an internal call was blocked: %d %s", out.Status, out.Body)
	}
}

type loopMeterSpy struct{ got []string }

func (m *loopMeterSpy) ToolLoop(mode, kind string) { m.got = append(m.got, mode+"/"+kind) }

func TestAnInterventionIsCountedByModeAndKind(t *testing.T) {
	r := loopRig(t, loopBlockRow)
	spy := &loopMeterSpy{}
	r.p.d.LoopMeter = spy
	r.runWith(loopCaller, "/v1/chat/completions", openAILoop("wire/short", 3), nil)
	if len(spy.got) != 1 || spy.got[0] != "block/repeat" {
		t.Fatalf("%v", spy.got)
	}
	r.runWith(loopCaller, "/v1/chat/completions", `{"model":"wire/short","messages":[{"role":"user","content":"hi"}]}`, nil)
	if len(spy.got) != 1 {
		t.Fatalf("a request with no loop was counted: %v", spy.got)
	}
}

func jsonString(s string) (string, error) {
	b, err := codec.Marshal(s)
	return string(b), err
}
