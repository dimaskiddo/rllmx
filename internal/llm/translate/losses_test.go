package translate_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// loaded is one request that carries every kind of content a writer might leave
// out, each under a marker no other field can contain.
func loaded(inlineImage bool) *translate.Request {
	topk, seed := 7919, int64(5381)
	fp, pp := 0.7373, 0.6161
	img := translate.Part{Type: translate.PartImage, MediaType: "image/png", Data: "SU1HTUFSSw=="}
	if !inlineImage {
		img = translate.Part{Type: translate.PartImage, URL: "https://img.example/IMGMARK.png"}
	}
	return &translate.Request{
		Model: "m",
		Messages: []translate.Message{
			{Role: translate.RoleUser, Content: []translate.Part{
				{Type: translate.PartText, Text: "hello"}, img,
				{Type: translate.PartAudio, MediaType: "audio/wav", Data: "QVVESU9NQVJL"},
				{Type: translate.PartFile, MediaType: "application/pdf", Name: "doc.pdf", Data: "RklMRURBVEE="},
			}},
			{Role: translate.RoleAssistant, Reasoning: "REASONMARK", Content: translate.TextPart("ok"), ToolCalls: []translate.ToolCall{{ID: "c1", Name: "calc", Arguments: `{}`}}},
			{Role: translate.RoleTool, ToolCallID: "c1", Content: translate.TextPart("done")},
			{Role: translate.RoleUser, Content: translate.TextPart("again")},
		},
		Tools: []translate.Tool{
			{Name: "calc", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)},
			{Raw: json.RawMessage(`{"type":"web_search_20250305","name":"HOSTMARK"}`)},
		},
		Params: translate.Params{TopK: &topk, Seed: &seed, FrequencyPenalty: &fp, PresencePenalty: &pp, Stop: []string{"STOPMARK"},
			ResponseFormat: json.RawMessage(`{"type":"json_schema","json_schema":{"name":"n","schema":{"type":"object","properties":{"SCHEMAPROP":{"type":"string"}}}}}`)},
		Thinking: translate.Thinking{Mode: "level", Level: "high"},
	}
}

// markers say which loss a body lacks when its marker is missing. A kind with
// more than one writer spelling lists every marker the body must hold.
var markers = map[translate.Loss]string{
	translate.LossAudio:          "QVVESU9NQVJL",
	translate.LossFile:           "RklMRURBVEE",
	translate.LossHostedTool:     "HOSTMARK",
	translate.LossResponseFormat: "SCHEMAPROP",
	translate.LossStop:           "STOPMARK",
	translate.LossReasoning:      "REASONMARK",
	translate.LossTopK:           "7919",
	translate.LossSeed:           "5381",
	translate.LossPenalty:        "0.7373",
}

// The table of what each writer leaves out is measured, not believed: writing
// the loaded request to every writer must lose exactly the kinds the table lists
// for it, so a writer that starts or stops carrying a field fails here until the
// table, and the document built from it, follow.
func TestTheWriterDropTableMatchesWhatTheWritersDo(t *testing.T) {
	caps := upstream.Capability{Vision: true, VisionSet: true, AudioInput: true, PDF: true, Reasoning: true}
	for _, format := range translate.Formats() {
		codec, _ := translate.Lookup(format)
		ctx := translate.NewCtx(translate.FormatOpenAI, format)
		ctx.Caps = caps
		body, err := codec.WriteRequest(loaded(true), ctx)
		if err != nil {
			// A writer that refuses is not dropping; the refusal is its table.
			if format != translate.FormatCursor {
				t.Errorf("%s refused the loaded request: %v", format, err)
			}
			continue
		}
		var got []translate.Loss
		for kind, marker := range markers {
			if !strings.Contains(string(body), marker) {
				got = append(got, kind)
			}
		}
		slices.Sort(got)
		want := translate.WriterDrops(format)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: the writer loses %v, the table says %v", format, got, want)
		}
	}
}

func TestLossesReportsOnlyWhatTheClientSentAndTheDestinationCannotCarry(t *testing.T) {
	full := upstream.Capability{Vision: true, VisionSet: true, AudioInput: true, PDF: true}
	blind := upstream.Capability{Vision: false, VisionSet: true}

	text := &translate.Request{Messages: []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart("hi")}}}
	if got := translate.Losses(text, translate.FormatOpenAI, translate.FormatKiro, full); len(got) != 0 {
		t.Errorf("a plain text request loses %v", got)
	}

	cases := []struct {
		name         string
		req          *translate.Request
		client, dest string
		caps         upstream.Capability
		want         []translate.Loss
	}{
		{"a model that cannot read an image, audio or a document", loaded(true), translate.FormatOpenAI, translate.FormatOpenAI, blind,
			[]translate.Loss{translate.LossAudio, translate.LossFile, translate.LossImage, translate.LossTopK}},
		{"the same wire with a model that reads everything loses only top_k", loaded(true), translate.FormatOpenAI, translate.FormatOpenAI,
			upstream.Capability{Vision: true, VisionSet: true, AudioInput: true, PDF: true, VideoInput: true},
			[]translate.Loss{translate.LossTopK}},
		{"claude to responses loses the server tool, the audio and the sampling it cannot send", loaded(true), translate.FormatClaude, translate.FormatResponses,
			upstream.Capability{Vision: true, VisionSet: true, AudioInput: true, PDF: true},
			[]translate.Loss{translate.LossAudio, translate.LossPenalty, translate.LossHostedTool, translate.LossSeed, translate.LossStop, translate.LossTopK}},
		{"a hosted tool stays on its own wire", &translate.Request{Tools: []translate.Tool{{Raw: json.RawMessage(`{"type":"web_search_20250305"}`)}}},
			translate.FormatClaude, translate.FormatClaude, full, nil},
		{"a hosted tool is lost on another wire", &translate.Request{Tools: []translate.Tool{{Raw: json.RawMessage(`{"type":"web_search_20250305"}`)}}},
			translate.FormatClaude, translate.FormatOpenAI, full, []translate.Loss{translate.LossHostedTool}},
		{"a video the model cannot read", &translate.Request{Messages: []translate.Message{{Role: translate.RoleUser, Content: []translate.Part{{Type: translate.PartFile, MediaType: "video/mp4", Data: "AA=="}}}}},
			translate.FormatGemini, translate.FormatGemini, full, []translate.Loss{translate.LossVideo}},
		{"a video the model reads still vanishes in a writer that drops files", &translate.Request{Messages: []translate.Message{{Role: translate.RoleUser, Content: []translate.Part{{Type: translate.PartFile, MediaType: "video/mp4", Data: "AA=="}}}}},
			translate.FormatOpenAI, translate.FormatOllama, upstream.Capability{VideoInput: true}, []translate.Loss{translate.LossVideo}},
		{"a video the model reads is kept by a writer that carries files", &translate.Request{Messages: []translate.Message{{Role: translate.RoleUser, Content: []translate.Part{{Type: translate.PartFile, MediaType: "video/mp4", Data: "AA=="}}}}},
			translate.FormatOpenAI, translate.FormatGemini, upstream.Capability{VideoInput: true}, nil},
		{"an image to cursor is refused by the writer", &translate.Request{Messages: []translate.Message{{Role: translate.RoleUser, Content: []translate.Part{{Type: translate.PartImage, URL: "https://x/y.png"}}}}},
			translate.FormatOpenAI, translate.FormatCursor, full, []translate.Loss{translate.LossImage}},
	}
	for _, tc := range cases {
		got := translate.Losses(tc.req, tc.client, tc.dest, tc.caps)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A signed thinking block is written back unchanged on its own wire, so a
// Claude history that resends one must not be reported as losing it.
func TestSignedEarlierReasoningIsNotCountedLostOnItsOwnWire(t *testing.T) {
	signed := func() *translate.Request {
		return &translate.Request{Messages: []translate.Message{
			{Role: translate.RoleUser, Content: translate.TextPart("q")},
			{Role: translate.RoleAssistant, Reasoning: "hmm", ReasoningSignature: "sig", Content: translate.TextPart("a")},
			{Role: translate.RoleUser, Content: translate.TextPart("more")},
		}}
	}
	unsigned := signed()
	unsigned.Messages[1].ReasoningSignature = ""

	for _, tc := range []struct {
		name         string
		req          *translate.Request
		client, dest string
		want         bool
	}{
		{"signed on its own wire", signed(), translate.FormatClaude, translate.FormatClaude, false},
		{"unsigned on its own wire", unsigned, translate.FormatClaude, translate.FormatClaude, true},
		{"another client's signature", signed(), translate.FormatResponses, translate.FormatClaude, true},
		{"a writer that drops it", signed(), translate.FormatClaude, translate.FormatKiro, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := slices.Contains(translate.Losses(tc.req, tc.client, tc.dest, upstream.Capability{Reasoning: true}), translate.LossReasoning)
			if got != tc.want {
				t.Errorf("LossReasoning reported=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestOnlyTheKindsThatChangeTheAnswerAreRefusable(t *testing.T) {
	all := []translate.Loss{translate.LossImage, translate.LossAudio, translate.LossFile, translate.LossVideo, translate.LossHostedTool,
		translate.LossResponseFormat, translate.LossStop, translate.LossReasoning, translate.LossTopK, translate.LossSeed, translate.LossPenalty}
	got := translate.Refusable(all)
	for _, hint := range []translate.Loss{translate.LossReasoning, translate.LossTopK, translate.LossSeed, translate.LossPenalty} {
		if slices.Contains(got, hint) {
			t.Errorf("%q is a hint and strict mode refused it", hint)
		}
	}
	if len(got) != len(all)-4 {
		t.Errorf("refusable %v", got)
	}
}

func FuzzLossesNeverPanics(f *testing.F) {
	f.Add("image/png", "video/mp4", "https://x/y", `{"type":"web_search_20250305"}`, `{"type":"json_object"}`, "claude", "openai")
	f.Fuzz(func(t *testing.T, imageType, fileType, url, raw, format, client, dest string) {
		r := &translate.Request{
			Messages: []translate.Message{{Role: translate.RoleUser, Content: []translate.Part{
				{Type: translate.PartImage, URL: url, MediaType: imageType},
				{Type: translate.PartFile, MediaType: fileType},
				{Type: translate.PartAudio},
			}}},
			Tools:  []translate.Tool{{Raw: json.RawMessage(raw)}},
			Params: translate.Params{ResponseFormat: json.RawMessage(format)},
		}
		_ = translate.Refusable(translate.Losses(r, client, dest, upstream.Capability{}))
	})
}

// A server tool is a declaration for the wire it was written on, so a request
// that crosses to another wire leaves it behind instead of handing the upstream
// a type it refuses. Inside one family it is kept.
func TestAHostedToolIsDroppedWhenTheRequestChangesToolWire(t *testing.T) {
	claudeBody := []byte(`{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_20250305","name":"web_search"},{"name":"f","description":"d","input_schema":{"type":"object","properties":{}}}]}`)
	for _, tc := range []struct {
		to   string
		kept bool
	}{
		{translate.FormatClaude, true},
		{translate.FormatCommandCode, false},
		{translate.FormatOpenAI, false},
		{translate.FormatResponses, false},
		{translate.FormatGemini, false},
		{translate.FormatOllama, false},
	} {
		codec, _ := translate.Lookup(tc.to)
		ctx := translate.NewCtx(translate.FormatClaude, tc.to)
		src, _ := translate.Lookup(translate.FormatClaude)
		req, err := src.ReadRequest(claudeBody, ctx)
		if err != nil {
			t.Fatal(err)
		}
		translate.Prepare(req, ctx)
		out, err := codec.WriteRequest(req, ctx)
		if err != nil {
			t.Fatalf("%s: %v", tc.to, err)
		}
		if got := strings.Contains(string(out), "web_search_20250305"); got != tc.kept {
			t.Errorf("claude to %s: server tool kept=%v, want %v\n%s", tc.to, got, tc.kept, out)
		}
		if !strings.Contains(string(out), `"f"`) {
			t.Errorf("claude to %s: the ordinary function was lost", tc.to)
		}
	}
}

func TestOpenAIHostedToolsStayOnTheOpenAIWires(t *testing.T) {
	if !translate.SameToolWire(translate.FormatOpenAI, translate.FormatResponses) || !translate.SameToolWire(translate.FormatResponses, translate.FormatOpenAI) {
		t.Error("the two OpenAI APIs declare hosted tools differently")
	}
	if translate.SameToolWire(translate.FormatOpenAI, translate.FormatClaude) || translate.SameToolWire(translate.FormatGemini, translate.FormatOpenAI) {
		t.Error("two different wires were treated as one")
	}
}

// Dropping a hosted tool must not leave the request choosing it by name: the
// upstream would be told to call a function it was never sent.
func TestADroppedHostedToolIsNotLeftAsTheNamedToolChoice(t *testing.T) {
	body := []byte(`{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"}],` +
		`"tools":[{"type":"web_search_20250305","name":"web_search"},{"name":"f","description":"d","input_schema":{"type":"object","properties":{}}}],` +
		`"tool_choice":{"type":"tool","name":"web_search"}}`)
	for _, to := range []string{translate.FormatOpenAI, translate.FormatResponses, translate.FormatGemini} {
		src, _ := translate.Lookup(translate.FormatClaude)
		codec, _ := translate.Lookup(to)
		ctx := translate.NewCtx(translate.FormatClaude, to)
		req, err := src.ReadRequest(body, ctx)
		if err != nil {
			t.Fatal(err)
		}
		translate.Prepare(req, ctx)
		out, err := codec.WriteRequest(req, ctx)
		if err != nil {
			t.Fatalf("%s: %v", to, err)
		}
		if strings.Contains(string(out), "web_search") {
			t.Errorf("%s: the dropped tool is still named: %s", to, out)
		}
	}

	// A named choice of a tool the request still carries is left alone.
	keep := []byte(`{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"}],` +
		`"tools":[{"name":"f","description":"d","input_schema":{"type":"object","properties":{}}}],"tool_choice":{"type":"tool","name":"f"}}`)
	src, _ := translate.Lookup(translate.FormatClaude)
	codec, _ := translate.Lookup(translate.FormatOpenAI)
	ctx := translate.NewCtx(translate.FormatClaude, translate.FormatOpenAI)
	req, _ := src.ReadRequest(keep, ctx)
	translate.Prepare(req, ctx)
	out, _ := codec.WriteRequest(req, ctx)
	if !strings.Contains(string(out), `"name":"f"`) {
		t.Errorf("a kept tool lost its named choice: %s", out)
	}
}
