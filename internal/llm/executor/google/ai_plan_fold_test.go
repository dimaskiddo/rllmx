package google

import (
	"io"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

func fold(events ...string) ([]gjson.Result, *folder) {
	f := newFolder("gemini-4-hydrogen", "gaip-test")
	var out []gjson.Result
	for _, e := range events {
		for _, c := range f.push(gjson.Parse(e)) {
			out = append(out, gjson.ParseBytes(c))
		}
	}
	return out, f
}

func parts(chunks []gjson.Result) []gjson.Result {
	var out []gjson.Result
	for _, c := range chunks {
		out = append(out, c.Get("candidates.0.content.parts").Array()...)
	}
	return out
}

const completed = `{"event_type":"interaction.completed","interaction":{"status":"completed","usage":{"total_input_tokens":10,"total_cached_tokens":2,"total_output_tokens":5,"total_thought_tokens":3,"total_tokens":18}}}`

func TestATextAnswerIsFoldedIntoGeminiChunksWithItsUsage(t *testing.T) {
	chunks, f := fold(
		`{"event_type":"interaction.created"}`,
		`{"event_type":"step.start","index":0,"step":{"type":"model_output","content":[{"type":"text","text":"Hel"}]}}`,
		`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"lo"}}`,
		`{"event_type":"step.stop","index":0}`,
		completed)
	if !f.completed || f.err.Exists() {
		t.Fatalf("%v %v", f.completed, f.err.Raw)
	}
	var text string
	for _, p := range parts(chunks) {
		text += p.Get("text").String()
	}
	last := chunks[len(chunks)-1]
	if text != "Hello" || last.Get("candidates.0.finishReason").String() != "STOP" || last.Get("modelVersion").String() != "gemini-4-hydrogen" || last.Get("responseId").String() != "gaip-test" {
		t.Fatalf("%q %s", text, last.Raw)
	}
	u := last.Get("usageMetadata")
	if u.Get("promptTokenCount").Int() != 10 || u.Get("cachedContentTokenCount").Int() != 2 || u.Get("candidatesTokenCount").Int() != 5 || u.Get("thoughtsTokenCount").Int() != 3 || u.Get("totalTokenCount").Int() != 18 {
		t.Fatalf("%s", u.Raw)
	}
}

func TestAThoughtIsAReasoningPartAndItsSignatureRidesOnTheNextCall(t *testing.T) {
	chunks, _ := fold(
		`{"event_type":"step.start","index":0,"step":{"type":"thought"}}`,
		`{"event_type":"step.delta","index":0,"delta":{"type":"thought_summary","content":{"text":"thinking"}}}`,
		`{"event_type":"step.delta","index":0,"delta":{"type":"thought_signature","signature":"T1"}}`,
		`{"event_type":"step.stop","index":0}`,
		`{"event_type":"step.start","index":1,"step":{"type":"function_call","id":"c1","name":"read","signature":"OWN"}}`,
		`{"event_type":"step.delta","index":1,"delta":{"type":"arguments_delta","arguments":"{\"p\":"}}`,
		`{"event_type":"step.delta","index":1,"delta":{"type":"arguments_delta","arguments":"1}"}}`,
		`{"event_type":"step.stop","index":1}`,
		completed)
	ps := parts(chunks)
	if len(ps) != 2 || !ps[0].Get("thought").Bool() || ps[0].Get("text").String() != "thinking" {
		t.Fatalf("%v", ps)
	}
	call := ps[1]
	if call.Get("functionCall.id").String() != "c1" || call.Get("functionCall.name").String() != "read" || call.Get("functionCall.args.p").Int() != 1 || call.Get("thoughtSignature").String() != "gaip1:T1:OWN" {
		t.Fatalf("%s", call.Raw)
	}
}

func TestACallWithNoSignatureAtAllCarriesTheSkipMarker(t *testing.T) {
	chunks, _ := fold(
		`{"event_type":"step.start","index":0,"step":{"type":"function_call","id":"c1","name":"read","arguments":{"a":1}}}`,
		`{"event_type":"step.stop","index":0}`,
		completed)
	call := parts(chunks)[0]
	if call.Get("functionCall.args.a").Int() != 1 || call.Get("thoughtSignature").String() != translate.SkipSignature {
		t.Fatalf("%s", call.Raw)
	}
}

func TestAThoughtWithNoCallAfterItStaysReplayableAsABareSignature(t *testing.T) {
	chunks, _ := fold(
		`{"event_type":"step.start","index":0,"step":{"type":"thought","signature":"T9"}}`,
		`{"event_type":"step.stop","index":0}`,
		completed)
	ps := parts(chunks)
	if len(ps) != 1 || ps[0].Get("thoughtSignature").String() != "T9" {
		t.Fatalf("%v", ps)
	}
}

func TestADeltaThatComesBeforeItsStepOpensOneFromTheDeltaKind(t *testing.T) {
	chunks, _ := fold(
		`{"event_type":"step.delta","index":3,"delta":{"type":"text","text":"early"}}`,
		`{"event_type":"step.delta","index":4,"delta":{"type":"arguments_delta","arguments":"{}"}}`,
		`{"event_type":"step.stop","index":3}`, `{"event_type":"step.stop","index":4}`,
		completed)
	ps := parts(chunks)
	if len(ps) != 2 || ps[0].Get("text").String() != "early" || ps[1].Get("functionCall").Exists() == false {
		t.Fatalf("%v", ps)
	}
}

func TestStillOpenStepsAreClosedInOrderWhenTheInteractionCompletes(t *testing.T) {
	chunks, _ := fold(
		`{"event_type":"step.start","index":2,"step":{"type":"function_call","id":"b","name":"second"}}`,
		`{"event_type":"step.start","index":1,"step":{"type":"function_call","id":"a","name":"first"}}`,
		completed)
	ps := parts(chunks)
	if len(ps) != 2 || ps[0].Get("functionCall.name").String() != "first" || ps[1].Get("functionCall.name").String() != "second" {
		t.Fatalf("%v", ps)
	}
}

func TestTheStatusOfTheInteractionDecidesTheFinishReason(t *testing.T) {
	for status, want := range map[string]string{"completed": "STOP", "requires_action": "STOP", "incomplete": "MAX_TOKENS"} {
		chunks, f := fold(`{"event_type":"interaction.completed","interaction":{"status":"` + status + `"}}`)
		if !f.completed || chunks[len(chunks)-1].Get("candidates.0.finishReason").String() != want {
			t.Errorf("%s: %v", status, chunks)
		}
	}
	for _, status := range []string{"failed", "cancelled", "", "nonsense"} {
		_, f := fold(`{"event_type":"interaction.completed","interaction":{"status":"` + status + `"}}`)
		if f.completed || !f.err.Exists() || f.err.Get("code").Int() != 502 {
			t.Errorf("%q: an unfinished interaction was read as a success: %v %s", status, f.completed, f.err.Raw)
		}
	}
	_, f := fold(`{"event_type":"interaction.completed","interaction":{"status":"failed","error":{"code":429,"message":"quota"}}}`)
	if f.err.Get("code").Int() != 429 || f.err.Get("message").String() != "quota" {
		t.Fatalf("%s", f.err.Raw)
	}
}

func TestAnErrorEventClosesWhatIsOpenAndIsKept(t *testing.T) {
	chunks, f := fold(
		`{"event_type":"step.start","index":0,"step":{"type":"function_call","id":"a","name":"f"}}`,
		`{"event_type":"error","error":{"code":503,"message":"gone"}}`)
	if f.err.Get("message").String() != "gone" || len(parts(chunks)) != 1 {
		t.Fatalf("%s %v", f.err.Raw, chunks)
	}
	_, g := fold(`{"event_type":"error"}`)
	if !g.err.Exists() {
		t.Fatal("an error event with no body was lost")
	}
}

func TestEventsThatCarryNothingToRenderAreIgnored(t *testing.T) {
	chunks, f := fold(`{"event_type":"interaction.status_update"}`, `[]`, `"x"`, `{"event_type":"step.start","step":{"type":"model_output"}}`, `{"event_type":"step.delta","index":0}`)
	if len(chunks) != 0 || f.completed || f.err.Exists() {
		t.Fatalf("%v", chunks)
	}
}

func readAll(t *testing.T, body string) (frames []gjson.Result, closed bool) {
	t.Helper()
	tr := &trackedBody{Reader: strings.NewReader(body)}
	r := newFoldReader(tr, "m", "gaip-test")
	raw, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	for _, block := range strings.Split(strings.TrimSpace(string(raw)), "\n\n") {
		if data, ok := strings.CutPrefix(block, "data: "); ok {
			frames = append(frames, gjson.Parse(data))
		}
	}
	return frames, tr.closed
}

type trackedBody struct {
	io.Reader
	closed bool
}

func (b *trackedBody) Close() error { b.closed = true; return nil }

func TestTheStreamIsReadAsGeminiFramesAndStopsAtTheEndOfTheInteraction(t *testing.T) {
	body := "event: x\n" +
		`data: {"event_type":"step.start","index":0,"step":{"type":"model_output","content":[{"type":"text","text":"hi"}]}}` + "\r\n\r\n" +
		`data: {"event_type":"step.stop","index":0}` + "\n\n" +
		"data: " + completed + "\n\n" +
		`data: {"event_type":"step.start","index":9,"step":{"type":"model_output","content":[{"type":"text","text":"after the end"}]}}` + "\n\n"
	frames, closed := readAll(t, body)
	if len(frames) != 2 || frames[0].Get("candidates.0.content.parts.0.text").String() != "hi" || frames[1].Get("candidates.0.finishReason").String() != "STOP" {
		t.Fatalf("%v", frames)
	}
	if !closed {
		t.Fatal("the upstream body was left open at the end")
	}
}

func TestAStreamThatEndsBeforeTheInteractionIsAnErrorFrameNotAnAnswer(t *testing.T) {
	frames, _ := readAll(t, `data: {"event_type":"step.start","index":0,"step":{"type":"model_output","content":[{"type":"text","text":"hi"}]}}`+"\n\n")
	last := frames[len(frames)-1]
	if !last.Get("error").Exists() || last.Get("error.status").String() == "" || last.Get("error.message").String() == "" {
		t.Fatalf("%v", frames)
	}
}

func TestAnErrorEventMidStreamEndsItWithAnErrorFrame(t *testing.T) {
	frames, _ := readAll(t, `data: {"event_type":"error","error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"slow"}}`+"\n\n"+"data: "+completed+"\n\n")
	if len(frames) != 1 || frames[0].Get("error.message").String() != "slow" || frames[0].Get("error.status").String() != "RESOURCE_EXHAUSTED" {
		t.Fatalf("%v", frames)
	}
}

func TestALineThatIsNotAnEventIsSkipped(t *testing.T) {
	frames, _ := readAll(t, ": comment\ndata: not json\ndata: [DONE]\ndata:\n\n"+"data: "+completed+"\n\n")
	if len(frames) != 1 {
		t.Fatalf("%v", frames)
	}
}

func FuzzFoldReader(f *testing.F) {
	for _, s := range []string{planStream, "data: {}\n\n", "data: [DONE]\n", "", "data: " + completed, "data:\x00\xff\n", `data: {"event_type":"step.delta","index":-1,"delta":{"type":"text","text":"x"}}`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		r := newFoldReader(io.NopCloser(strings.NewReader(body)), "m", "id")
		raw, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		for _, block := range strings.Split(strings.TrimSpace(string(raw)), "\n\n") {
			if block == "" {
				continue
			}
			data, ok := strings.CutPrefix(block, "data: ")
			if !ok || !gjson.Valid(data) {
				t.Fatalf("a frame that is not Gemini SSE: %q", block)
			}
		}
	})
}
