package gemini

import (
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

type memSignatures map[string]string

func (m memSignatures) Get(id string) (string, bool) { s, ok := m[id]; return s, ok }
func (m memSignatures) Put(id, sig string)           { m[id] = sig }

// An answer read for another client format is the only place its signature can
// be kept, and two answers must not share the id it is kept under.
func TestASignatureIsRememberedUnderAnIDNoOtherAnswerHas(t *testing.T) {
	body := []byte(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"run","args":{}},"thought_signature":"SIG"}]}}]}`)
	readers := map[string]func(*translate.Ctx) []string{
		"stream": func(c *translate.Ctx) []string {
			var ids []string
			for _, ch := range (GeminiCodec{}).NewStreamReader(c).Read("", body) {
				for _, tc := range ch.ToolCalls {
					ids = append(ids, tc.ID)
				}
			}
			return ids
		},
		"whole": func(c *translate.Ctx) []string {
			resp, err := GeminiCodec{}.ReadResponse(body, c)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, tc := range resp.Message.ToolCalls {
				ids = append(ids, tc.ID)
			}
			return ids
		},
	}
	seen := map[string]bool{}
	for name, read := range readers {
		for range 2 {
			c := translate.NewCtx(translate.FormatOpenAI, translate.FormatGemini)
			calls := memSignatures{}
			c.Calls = calls
			ids := read(c)
			if len(ids) != 1 {
				t.Fatalf("%s: %d calls", name, len(ids))
			}
			if calls[ids[0]] != "SIG" {
				t.Errorf("%s: the signature was not remembered for %q: %v", name, ids[0], calls)
			}
			if seen[ids[0]] {
				t.Errorf("%s: two answers made the call id %q", name, ids[0])
			}
			seen[ids[0]] = true
		}
	}
}

// Gemini 3 and later refuse a call with no signature. The marker is the value
// Google documents for a call whose signature is gone.
func TestAnUnsignedFirstCallCarriesTheSkipMarkerWhereAModelNeedsOne(t *testing.T) {
	const marker = "skip_thought_signature_validator"
	for name, tc := range map[string]struct {
		codec    translate.Codec
		provider string
		model    string
		first    string
		want     string
	}{
		"gemini 3":                         {GeminiCodec{}, "gemini", "gemini-3-pro-preview", "", marker},
		"gemini 4":                         {GeminiCodec{}, "gemini", "gemini-4-neon-high", "", marker},
		"helium":                           {GeminiCodec{}, "gemini", "gemini-helium", "", marker},
		"antigravity pro agent":            {CloudCodeCodec{}, "antigravity", "gemini-pro-agent", "", marker},
		"pro agent elsewhere":              {GeminiCodec{}, "gemini", "gemini-pro-agent", "", ""},
		"gemini 2.5 needs none":            {GeminiCodec{}, "gemini", "gemini-2.5-pro", "", ""},
		"gemini 2.5 drops a placeholder":   {GeminiCodec{}, "gemini", "gemini-2.5-pro", "STAND-IN", ""},
		"a placeholder becomes the marker": {GeminiCodec{}, "gemini", "gemini-3-pro-preview", "STAND-IN", marker},
		"a real signature is kept":         {GeminiCodec{}, "gemini", "gemini-3-pro-preview", "REAL", "REAL"},
		"vertex keeps a real signature":    {VertexCodec{}, "vertex", "gemini-3-pro-preview", "REAL", "REAL"},
		"vertex marks an unsigned call":    {VertexCodec{}, "vertex", "gemini-3-pro-preview", "", marker},
	} {
		c := translate.NewCtx(translate.FormatOpenAI, tc.codec.Name())
		c.Provider, c.Placeholders = tc.provider, []string{"STAND-IN"}
		r := &translate.Request{Model: tc.model, Messages: []translate.Message{
			user("go"),
			asst(translate.ToolCall{ID: "a", Name: "f", Arguments: "{}", Signature: tc.first}, translate.ToolCall{ID: "b", Name: "f", Arguments: "{}"}),
			result("a", "1"), result("b", "2"),
		}}
		out, err := tc.codec.WriteRequest(r, c)
		if err != nil {
			t.Fatal(err)
		}
		body := gjson.ParseBytes(out)
		if w := body.Get("request"); w.Exists() {
			body = w
		}
		if got := body.Get("contents.1.parts.0.thoughtSignature").String(); got != tc.want {
			t.Errorf("%s: first call %q, want %q", name, got, tc.want)
		}
		if got := body.Get("contents.1.parts.1.thoughtSignature").String(); got != "" {
			t.Errorf("%s: a parallel sibling was signed %q", name, got)
		}
	}
}
