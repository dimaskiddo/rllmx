package pipeline

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"rllmx/app/llm/translate"
	"rllmx/app/store/document"
	"rllmx/tests"
)

func TestProviderThinkingReadsOnlyTheLevelsThePageWrites(t *testing.T) {
	for name, tc := range map[string]struct {
		row, provider, want string
	}{
		"high":                 {`{"providerThinking":{"p":{"mode":"high"}}}`, "p", "high"},
		"max":                  {`{"providerThinking":{"p":{"mode":"max"}}}`, "p", "max"},
		"another provider":     {`{"providerThinking":{"p":{"mode":"high"}}}`, "q", ""},
		"imported on":          {`{"providerThinking":{"p":{"mode":"on"}}}`, "p", ""},
		"imported off":         {`{"providerThinking":{"p":{"mode":"off"}}}`, "p", ""},
		"imported thinking":    {`{"providerThinking":{"p":{"mode":"thinking"}}}`, "p", ""},
		"auto":                 {`{"providerThinking":{"p":{"mode":"auto"}}}`, "p", ""},
		"ultra is not offered": {`{"providerThinking":{"p":{"mode":"ultra"}}}`, "p", ""},
		"no mode":              {`{"providerThinking":{"p":{}}}`, "p", ""},
		"not an object":        {`{"providerThinking":"high"}`, "p", ""},
		"missing":              {`{}`, "p", ""},
		"dotted id":            {`{"providerThinking":{"a.b":{"mode":"low"}}}`, "a.b", "low"},
	} {
		got := providerThinking(document.From(tc.row), tc.provider)
		if got.Level != tc.want || (tc.want != "" && got.Mode != "level") || (tc.want == "" && got.Set()) {
			t.Errorf("%s: %+v, want level %q", name, got, tc.want)
		}
	}
}

func overrideRig(t *testing.T, row string) *rig {
	t.Helper()
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("cbn", "tok")
	r.p.d.Settings = tests.Settings{JSON: row}
	return r
}

const highForCodeBuddy = `{"providerThinking":{"cbn":{"mode":"high"}}}`

func sentBody(t *testing.T, r *rig) []byte {
	t.Helper()
	calls := r.up.Calls()
	if len(calls) == 0 {
		t.Fatal("nothing reached the upstream")
	}
	return calls[0].Body
}

// The override is decided on the hub's own thinking, so what the client's
// format called its effort does not change who wins.
func TestTheProviderLevelBeatsWhateverTheClientSentInAnyFormat(t *testing.T) {
	for name, tc := range map[string]struct{ path, body string }{
		"chat effort":     {"/v1/chat/completions", `{"model":"cbn/gpt-5-cb","reasoning_effort":"low","messages":[{"role":"user","content":"hi"}]}`},
		"claude budget":   {"/v1/messages", `{"model":"cbn/gpt-5-cb","max_tokens":4000,"thinking":{"type":"enabled","budget_tokens":1500},"messages":[{"role":"user","content":"hi"}]}`},
		"claude disabled": {"/v1/messages", `{"model":"cbn/gpt-5-cb","max_tokens":4000,"thinking":{"type":"disabled"},"messages":[{"role":"user","content":"hi"}]}`},
		"responses":       {"/v1/responses", `{"model":"cbn/gpt-5-cb","reasoning":{"effort":"low"},"input":"hi"}`},
		"nothing sent":    {"/v1/chat/completions", `{"model":"cbn/gpt-5-cb","messages":[{"role":"user","content":"hi"}]}`},
	} {
		r := overrideRig(t, highForCodeBuddy)
		if out, _ := r.do(tc.path, tc.body); out.Status != 200 {
			t.Fatalf("%s: %d %s", name, out.Status, out.Body)
		}
		sent := sentBody(t, r)
		if got := gjson.GetBytes(sent, "reasoning_effort").String(); got != "high" {
			t.Errorf("%s: reasoning_effort %q, want high: %s", name, got, sent)
		}
		if gjson.GetBytes(sent, "thinking").Exists() || gjson.GetBytes(sent, "reasoning.effort").Exists() {
			t.Errorf("%s: a field of the client's format rode along: %s", name, sent)
		}
	}
}

func TestANameSuffixStillBeatsTheProviderLevel(t *testing.T) {
	r := overrideRig(t, highForCodeBuddy)
	if out, _ := r.do("/v1/chat/completions", `{"model":"cbn/gpt-5-cb(low)","messages":[{"role":"user","content":"hi"}]}`); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := gjson.GetBytes(sentBody(t, r), "reasoning_effort").String(); got != "low" {
		t.Errorf("reasoning_effort %q, want low", got)
	}
}

func TestAProviderWithNoLevelLeavesTheClientsThinkingAlone(t *testing.T) {
	for name, row := range map[string]string{
		"no row":      `{}`,
		"other":       `{"providerThinking":{"forced":{"mode":"high"}}}`,
		"unreadable":  `{"providerThinking":{"cbn":{"mode":"thinking"}}}`,
		"auto stored": `{"providerThinking":{"cbn":{"mode":"auto"}}}`,
	} {
		r := overrideRig(t, row)
		if out, _ := r.do("/v1/chat/completions", `{"model":"cbn/gpt-5-cb","reasoning_effort":"low","messages":[{"role":"user","content":"hi"}]}`); out.Status != 200 {
			t.Fatalf("%s: %d %s", name, out.Status, out.Body)
		}
		if got := gjson.GetBytes(sentBody(t, r), "reasoning_effort").String(); got != "low" {
			t.Errorf("%s: reasoning_effort %q, want the client's low", name, got)
		}
	}
}

func TestAComboMemberTakesItsOwnProvidersLevel(t *testing.T) {
	r := comboRig(t, []string{"cbn/gpt-5-cb"}, tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("cbn", "tok")
	r.p.d.Settings = tests.Settings{JSON: `{"providerThinking":{"cbn":{"mode":"medium"},"forced":{"mode":"max"}}}`}
	if out, _ := r.do("/v1/chat/completions", comboAsk); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := gjson.GetBytes(sentBody(t, r), "reasoning_effort").String(); got != "medium" {
		t.Errorf("reasoning_effort %q, want medium: %s", got, sentBody(t, r))
	}
}

func TestAnOverrideChangesTheCachedAnswerKey(t *testing.T) {
	c := &call{tctx: translate.NewCtx("openai", "openai"), req: &translate.Request{}}
	c.tctx.Thinking = translate.Thinking{Mode: "level", Level: "high"}
	a := c.requestKey(t.Context(), []byte("{}"))
	c.tctx.Thinking.Level = "low"
	if b := c.requestKey(t.Context(), []byte("{}")); a == b || strings.TrimSpace(a) == "" {
		t.Fatal("two levels shared a key")
	}
}
