package pipeline

import (
	"context"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/gateway/saver"
	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/store/analytics"
	"github.com/dimaskiddo/rllmx/tests"
)

func logCall() *call {
	return &call{
		asked:        "fast",
		requested:    "openai/gpt-4o",
		format:       "claude",
		clientStream: true,
		dest:         destination{provider: "openai", model: "gpt-4o", format: "openai"},
		req: &translate.Request{
			Messages: []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart("SECRET-PROMPT-TEXT")}, {Role: translate.RoleUser, Content: translate.TextPart("two")}},
			Tools:    []translate.Tool{{Name: "bash"}},
			Thinking: translate.Thinking{Mode: "level", Level: "high"},
		},
		row: analytics.Record{ComboName: "my-combo", ConnectionID: "conn-1"},
	}
}

func TestTheRouteLineNamesTheAskedModelTheTargetAndTheComboWithoutAnyText(t *testing.T) {
	line := logCall().routeLine()
	for _, want := range []string{"POST fast → openai/gpt-4o", "FMT claude→openai", "STREAM", "2 MSG", "1 TOOL", "THINK high", `COMBO "my-combo"`, "ACC conn-1"} {
		if !strings.Contains(line, want) {
			t.Errorf("the route line lacks %q: %s", want, line)
		}
	}
	if strings.Contains(line, "SECRET-PROMPT-TEXT") {
		t.Fatalf("the route line carries prompt text: %s", line)
	}
}

// The line says the image was dropped only when the drop rule drops it: a model
// the tables say nothing about is sent the image, and the line must not claim
// otherwise.
func TestTheRouteLineSaysImageOmittedOnlyWhenTheImageIsDropped(t *testing.T) {
	reg, err := upstream.Default()
	if err != nil {
		t.Fatal(err)
	}
	caps, err := upstream.LoadCapabilities(reg)
	if err != nil {
		t.Fatal(err)
	}
	img := translate.Message{Role: translate.RoleUser, Content: []translate.Part{{Type: translate.PartImage, Data: "AAAA", MediaType: "image/png"}}}
	for name, tc := range map[string]struct {
		provider, model string
		omitted         bool
	}{
		"a model no table names":      {"forced", "never-heard-of-it", false},
		"a table that says no vision": {"deepseek", "deepseek-chat", true},
		"a vision model":              {"openai", "gpt-4o", false},
	} {
		c := logCall()
		c.p = &Pipeline{d: Deps{Caps: caps}}
		c.dest = destination{provider: tc.provider, model: tc.model, format: "openai"}
		c.req.Messages = append(c.req.Messages, img)
		if got := strings.Contains(c.routeLine(), "IMAGE omitted"); got != tc.omitted {
			t.Errorf("%s: omitted line %v, want %v: %s", name, got, tc.omitted, c.routeLine())
		}
	}
}

func TestTheRouteLineOfAPlainRequestHasNoComboOrThinking(t *testing.T) {
	c := logCall()
	c.row.ComboName, c.req.Thinking, c.req.Tools, c.clientStream = "", translate.Thinking{}, nil, false
	line := c.routeLine()
	for _, no := range []string{"COMBO", "THINK", "TOOL", "STREAM"} {
		if strings.Contains(line, no) {
			t.Errorf("the line says %q for a request that had none: %s", no, line)
		}
	}
	if !strings.Contains(line, "JSON") {
		t.Errorf("a request answered whole should say JSON: %s", line)
	}
}

func TestAClientChosenNameCannotBreakALogLine(t *testing.T) {
	c := logCall()
	c.asked = "evil\nFAKE LINE " + strings.Repeat("x", 500)
	line := c.routeLine()
	if strings.ContainsAny(line, "\r\n") || len(line) > 600 {
		t.Fatalf("a model name shaped the log: %d bytes, %q", len(line), line[:60])
	}
}

func TestTheFeatureLineNamesLevelsModesAndSkillsOnly(t *testing.T) {
	c := logCall()
	c.saverStats = saver.Stats{
		Saved: 120, Filters: []string{"git", "ls"},
		Prompts: []string{"caveman", "ponytail", "custom"}, Levels: []string{"ponytail=lite"},
		Headroom: true, CustomChars: 42, Skipped: []string{"rtk", "caveman"},
	}
	c.skillStats = skill.Stats{Skills: []string{"simplifier"}, Via: map[string]string{"simplifier": "always"}, Reminded: []string{"reviewer"}}
	line := c.featureLine()
	want := "RTK ON (git,ls) · CAVEMAN SKIPPED · PONYTAIL ON · CUSTOMPROMPT ON (42c) · ALLOW REA OFF · WATERMARK-REMOVER OFF · HEADROOM ON · SKILLS simplifier reviewer"
	if line != want {
		t.Fatalf("feature line = %q, want %q", line, want)
	}
	// RTK is a switch with no routing mode: on with nothing compacted says ON,
	// never SKIPPED.
	c.saverStats = saver.Stats{Skipped: []string{"rtk"}}
	if got := c.featureLine(); !strings.HasPrefix(got, "RTK ON · CAVEMAN") {
		t.Fatalf("an idle RTK = %q", got)
	}
	if strings.Contains(line, "(always)") || strings.Contains(line, "skipped") {
		t.Errorf("a skill repeats its router or a status is lower-case: %q", line)
	}
	c.saverStats, c.skillStats = saver.Stats{}, skill.Stats{}
	if got := c.featureLine(); got != "RTK OFF · CAVEMAN OFF · PONYTAIL OFF · ALLOW REA OFF · WATERMARK-REMOVER OFF · HEADROOM OFF" {
		t.Fatalf("a request nothing acted on = %q", got)
	}
}

// The watermark remover rides the skill registry but is a fixed transform, so
// the usage row files it with the savers and never lists it among the skills.
func TestTheWatermarkRemoverIsFiledWithTheSavers(t *testing.T) {
	tests := []struct {
		name                  string
		st                    saver.Stats
		ss                    skill.Stats
		wantSavers, wantSkill string
	}{
		{"absent", saver.Stats{Filters: []string{"git"}}, skill.Stats{Skills: []string{"simplifier"}}, "git", "simplifier"},
		{"only the watermark", saver.Stats{}, skill.Stats{Skills: []string{"watermarks-remover"}}, "watermarks-remover", ""},
		{"both", saver.Stats{Filters: []string{"git"}, Prompts: []string{"caveman"}},
			skill.Stats{Skills: []string{"watermarks-remover", "simplifier"}}, "git,caveman,watermarks-remover", "simplifier"},
		{"already a saver", saver.Stats{Filters: []string{"watermarks-remover"}},
			skill.Stats{Skills: []string{"watermarks-remover"}}, "watermarks-remover", ""},
		{"reminded", saver.Stats{}, skill.Stats{Reminded: []string{"watermarks-remover", "reviewer"}}, "watermarks-remover", "reviewer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			savers, skills := featureNames(tt.st, tt.ss)
			if savers != tt.wantSavers || skills != tt.wantSkill {
				t.Fatalf("savers %q skills %q, want %q %q", savers, skills, tt.wantSavers, tt.wantSkill)
			}
		})
	}
}

func TestTheDoneLineReportsTimingTokensAndStatus(t *testing.T) {
	line := doneLine(analytics.Record{
		RequestID: "rid-9", Status: 200, LatencyMs: 840, TTFBMs: 120,
		PromptTokens: 100, CachedTokens: 10, CompletionTokens: 50,
	})
	for _, want := range []string{"id=rid-9", "DONE 840ms", "TTFT 120ms", "IN 100", "CACHE ↻10", "OUT 50", "200"} {
		if !strings.Contains(line, want) {
			t.Errorf("the done line lacks %q: %s", want, line)
		}
	}
	if got := doneLine(analytics.Record{Status: 200, ErrorClass: "content_filter"}); !strings.HasSuffix(got, "200 content_filter") {
		t.Errorf("a filtered answer's done line: %s", got)
	}
	if got := doneLine(analytics.Record{Status: 200, ErrorClass: "none"}); !strings.HasSuffix(got, " · 200") {
		t.Errorf("a plain answer's done line: %s", got)
	}
	if plain := doneLine(analytics.Record{Status: 502, LatencyMs: 5}); strings.Contains(plain, "CACHE") || strings.Contains(plain, "TTFT") {
		t.Errorf("a failed request invented a cache or first-token figure: %s", plain)
	}
}

func TestARequestLeavesARouteLineAndADoneLineAndNoPromptText(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn(nodeID, "k1")
	log := r.p.d.Log.(*tests.Log)
	r.do("/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"TOP-SECRET-QUESTION"}]}`)

	var route, done string
	for _, l := range log.Lines() {
		switch {
		case strings.HasPrefix(l, "POST "):
			route = l
		case strings.Contains(l, " DONE "):
			done = l
		}
		if strings.Contains(l, "TOP-SECRET-QUESTION") || strings.Contains(l, "k1") && strings.Contains(l, "Bearer") {
			t.Fatalf("a log line carries request text or a credential: %s", l)
		}
	}
	if !strings.Contains(route, "POST m → ") || !strings.Contains(route, "FMT openai→openai") || !strings.Contains(route, "1 MSG") || !strings.Contains(route, "JSON") {
		t.Errorf("route line: %q", route)
	}
	if !strings.Contains(done, "id=rid-1 DONE ") || !strings.Contains(done, "IN 10") || !strings.Contains(done, "OUT 5") || !strings.HasSuffix(done, " 200") {
		t.Errorf("done line: %q", done)
	}
}

func TestAComboRequestNamesTheComboAndWhatTheClientAsked(t *testing.T) {
	r := comboRig(t, []string{"forced/fm"}, tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	log := r.p.d.Log.(*tests.Log)
	r.do("/v1/chat/completions", comboAsk)

	for _, l := range log.Lines() {
		if strings.HasPrefix(l, "POST ") {
			if !strings.Contains(l, `COMBO "chain"`) || !strings.Contains(l, "→ forced/fm") || !strings.Contains(l, "POST chain →") {
				t.Fatalf("the route line of a combo request: %q", l)
			}
			return
		}
	}
	t.Fatalf("no route line was written: %v", log.Lines())
}

// The levels a model serves travel to the writer with the model, so a level the
// client named is clamped to one the model accepts instead of being sent and
// refused.
func TestTheTranslateContextCarriesTheLevelsTheModelServes(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	c := &call{p: r.p, tctx: translate.NewCtx("openai", "gemini-cli"), req: &translate.Request{}}
	c.comboContext(context.Background(), destination{provider: "antigravity", model: "gemini-4-neon-high", format: "gemini-cli"}, routing.Target{})
	if got := strings.Join(c.tctx.Levels, ","); got != "low,medium,high,xhigh" {
		t.Fatalf("levels %q", got)
	}
}
