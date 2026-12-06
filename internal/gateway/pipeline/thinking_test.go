package pipeline

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/store/document"
	"github.com/dimaskiddo/rllmx/tests"
)

func TestProviderThinkingReadsOnlyTheLevelsThePageWrites(t *testing.T) {
	for name, tc := range map[string]struct {
		row, provider, want, mode string
	}{
		"high":                 {row: `{"providerThinking":{"p":{"mode":"high"}}}`, provider: "p", want: "high"},
		"max":                  {row: `{"providerThinking":{"p":{"mode":"max"}}}`, provider: "p", want: "max"},
		"none":                 {row: `{"providerThinking":{"p":{"mode":"none"}}}`, provider: "p", mode: "none"},
		"another provider":     {row: `{"providerThinking":{"p":{"mode":"high"}}}`, provider: "q"},
		"imported on":          {row: `{"providerThinking":{"p":{"mode":"on"}}}`, provider: "p"},
		"imported off":         {row: `{"providerThinking":{"p":{"mode":"off"}}}`, provider: "p"},
		"imported thinking":    {row: `{"providerThinking":{"p":{"mode":"thinking"}}}`, provider: "p"},
		"auto":                 {row: `{"providerThinking":{"p":{"mode":"auto"}}}`, provider: "p"},
		"ultra is not offered": {row: `{"providerThinking":{"p":{"mode":"ultra"}}}`, provider: "p"},
		"no mode":              {row: `{"providerThinking":{"p":{}}}`, provider: "p"},
		"not an object":        {row: `{"providerThinking":"high"}`, provider: "p"},
		"missing":              {row: `{}`, provider: "p"},
		"dotted id":            {row: `{"providerThinking":{"a.b":{"mode":"low"}}}`, provider: "a.b", want: "low"},
	} {
		got := providerThinking(document.From(tc.row), tc.provider)
		if got.Level != tc.want || (tc.mode != "" && got.Mode != tc.mode) ||
			(tc.mode == "" && tc.want != "" && got.Mode != "level") || (tc.want == "" && tc.mode == "" && got.Set()) {
			t.Errorf("%s: %+v, want mode %q level %q", name, got, tc.mode, tc.want)
		}
	}
}

func TestAProviderSetToNoneTurnsThinkingOff(t *testing.T) {
	r := overrideRig(t, `{"providerThinking":{"cbn":{"mode":"none"}}}`)
	c := &call{p: r.p, req: &translate.Request{Thinking: translate.Thinking{Mode: "level", Level: "high"}}}
	caps := r.p.d.Caps.For("cbn", "gpt-5-cb")
	levels := r.p.d.Caps.Levels("cbn", "gpt-5-cb", nil)
	got := c.resolveThinking(t.Context(), destination{provider: "cbn", model: "gpt-5-cb"}, routing.Thinking{}, caps, levels)
	if got != (translate.Thinking{Mode: "none"}) {
		t.Errorf("thinking %+v, want none with no level", got)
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

// An auto in the name or in the client's own field names no level, so the
// client's effort beside it is followed.
func TestAnAutoSuffixFollowsTheEffortTheClientNamed(t *testing.T) {
	r := overrideRig(t, `{}`)
	if out, _ := r.do("/v1/chat/completions", `{"model":"cbn/gpt-5-cb(auto)","reasoning_effort":"low","messages":[{"role":"user","content":"hi"}]}`); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := gjson.GetBytes(sentBody(t, r), "reasoning_effort").String(); got != "low" {
		t.Errorf("reasoning_effort %q, want the client's low", got)
	}
}

func TestAnAutoSuffixMovesTheClientsLevelIntoWhatTheModelServes(t *testing.T) {
	r := overrideRig(t, `{}`)
	if out, _ := r.do("/v1/chat/completions", `{"model":"cbn/gpt-5-cb(auto)","reasoning_effort":"max","messages":[{"role":"user","content":"hi"}]}`); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := gjson.GetBytes(sentBody(t, r), "reasoning_effort").String(); got != "xhigh" {
		t.Errorf("reasoning_effort %q, want xhigh, the highest the model serves", got)
	}
}

func TestAnAutoSuffixFollowsAClientBudget(t *testing.T) {
	r := overrideRig(t, `{}`)
	c := &call{p: r.p, req: &translate.Request{Thinking: translate.Thinking{Mode: "budget", Budget: 1500}}}
	caps := r.p.d.Caps.For("cbn", "gpt-5-cb")
	levels := r.p.d.Caps.Levels("cbn", "gpt-5-cb", nil)
	got := c.resolveThinking(t.Context(), destination{provider: "cbn", model: "gpt-5-cb"}, routing.Thinking{Mode: routing.ThinkingAuto}, caps, levels)
	if got.Mode != "budget" || got.Budget != 1500 {
		t.Errorf("thinking %+v, want the client's budget", got)
	}
}

func TestAnAutoSuffixStillTakesTheProvidersLevel(t *testing.T) {
	r := overrideRig(t, highForCodeBuddy)
	if out, _ := r.do("/v1/chat/completions", `{"model":"cbn/gpt-5-cb(auto)","reasoning_effort":"low","messages":[{"role":"user","content":"hi"}]}`); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := gjson.GetBytes(sentBody(t, r), "reasoning_effort").String(); got != "high" {
		t.Errorf("reasoning_effort %q, want the provider's high", got)
	}
}

func TestAnAutoSuffixWithNothingFromTheClientKeepsTheWritersChoice(t *testing.T) {
	r := overrideRig(t, `{}`)
	c := &call{p: r.p, req: &translate.Request{}}
	caps := r.p.d.Caps.For("cbn", "gpt-5-cb")
	levels := r.p.d.Caps.Levels("cbn", "gpt-5-cb", nil)
	got := c.resolveThinking(t.Context(), destination{provider: "cbn", model: "gpt-5-cb"}, routing.Thinking{Mode: routing.ThinkingAuto}, caps, levels)
	if got.Mode != "auto" {
		t.Errorf("thinking %+v, want auto", got)
	}
	// A client that sends auto itself and nothing else gets the same.
	c.req.Thinking = translate.Thinking{Mode: "auto"}
	if got := c.resolveThinking(t.Context(), destination{provider: "cbn", model: "gpt-5-cb"}, routing.Thinking{}, caps, levels); got.Mode != "auto" {
		t.Errorf("thinking %+v, want auto", got)
	}
}
