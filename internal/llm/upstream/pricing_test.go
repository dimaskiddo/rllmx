package upstream

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

const testPrices = `{
  "free": ["cline-free/"],
  "models": {
    "deepseek-chat": {"input": 0.14, "output": 0.28},
    "gpt-4o": {"input": 2.5, "output": 10, "cached": 1.25}
  },
  "providers": {"github": {"gpt-4o": {"input": 9, "output": 9}}},
  "patterns": [
    {"pattern": "claude-opus-*", "rates": {"input": 5, "output": 25}},
    {"pattern": "claude-*", "rates": {"input": 3, "output": 15}},
    {"pattern": "gpt-4.*", "rates": {"input": 1, "output": 1}}
  ]
}`

func table(t *testing.T) *Table {
	t.Helper()
	tb, err := NewTable([]byte(testPrices), nil)
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

func TestTheEmbeddedPricesLoad(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	tb, err := DefaultTable(reg)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := tb.Lookup("openai", "gpt-4o"); !ok || r.Input != 2.5 {
		t.Fatalf("gpt-4o %+v %v", r, ok)
	}
	if r, ok := tb.Lookup("github", "gpt-5.3-codex"); !ok || r.Input != 1.75 {
		t.Fatalf("github codex %+v %v", r, ok)
	}
}

func TestLookupOrder(t *testing.T) {
	tb := table(t)
	over := Overrides{"openai": {"gpt-4o": {Input: 100, Output: 100}}}

	if r, _ := tb.WithOverrides(over).Lookup("openai", "gpt-4o"); r.Input != 100 {
		t.Fatalf("the override lost: %+v", r)
	}
	if r, _ := tb.Lookup("github", "gpt-4o"); r.Input != 9 {
		t.Fatalf("the provider price lost to the canonical one: %+v", r)
	}
	if r, _ := tb.Lookup("openai", "gpt-4o"); r.Input != 2.5 {
		t.Fatalf("canonical %+v", r)
	}
	if r, ok := tb.Lookup("x", "claude-opus-9"); !ok || r.Input != 5 {
		t.Fatalf("the first pattern should win: %+v %v", r, ok)
	}
	if r, ok := tb.Lookup("x", "claude-haiku-9"); !ok || r.Input != 3 {
		t.Fatalf("the generic pattern: %+v %v", r, ok)
	}
}

func TestAnOverrideBeatsTheProviderPrice(t *testing.T) {
	tb := table(t).WithOverrides(Overrides{"github": {"gpt-4o": {Input: 50, Output: 50}}})
	if r, _ := tb.Lookup("github", "gpt-4o"); r.Input != 50 {
		t.Fatalf("%+v", r)
	}
}

func TestAnEmptyOverrideMakesAModelFree(t *testing.T) {
	raw := map[string]string{"openai": `{"gpt-4o": {}}`}
	o := ParseOverrides(raw, func(string, ...any) {})
	r, ok := table(t).WithOverrides(o).Lookup("openai", "gpt-4o")
	if !ok || r != (Rates{}) {
		t.Fatalf("%+v %v", r, ok)
	}
}

func TestTheFreeNamespaceBeatsTheCanonicalPrice(t *testing.T) {
	// the vendor-prefix strip would otherwise turn this into deepseek-chat
	r, ok := table(t).Lookup("cline", "cline-free/deepseek-chat")
	if !ok || r != (Rates{}) {
		t.Fatalf("a free model inherited a paid rate: %+v %v", r, ok)
	}
	if r, _ := table(t).Lookup("cline", "CLINE-FREE/deepseek-chat"); r != (Rates{}) {
		t.Fatalf("the namespace is case-sensitive: %+v", r)
	}
}

func TestAVendorPrefixFallsBackToTheBareModel(t *testing.T) {
	if r, ok := table(t).Lookup("openrouter", "deepseek/deepseek-chat"); !ok || r.Input != 0.14 {
		t.Fatalf("%+v %v", r, ok)
	}
}

func TestPatternsAreAnchoredAndCaseInsensitive(t *testing.T) {
	tb := table(t)
	if _, ok := tb.Lookup("x", "my-claude-thing"); ok {
		t.Fatal("a pattern matched in the middle of a name")
	}
	if r, ok := tb.Lookup("x", "CLAUDE-opus-7"); !ok || r.Input != 5 {
		t.Fatalf("%+v %v", r, ok)
	}
	if _, ok := tb.Lookup("x", "gpt-4x5"); ok {
		t.Fatal("a dot in a pattern matched any character")
	}
}

func TestUnknownAndOversizedNamesHaveNoPrice(t *testing.T) {
	tb := table(t)
	if _, ok := tb.Lookup("x", "no-such-model"); ok {
		t.Fatal("an unknown model has a price")
	}
	if _, ok := tb.Lookup("x", ""); ok {
		t.Fatal("an empty name has a price")
	}
	if _, ok := tb.Lookup("x", "claude-"+strings.Repeat("a", 300)); ok {
		t.Fatal("a name over 256 bytes has a price")
	}
	if _, known := tb.Cost("x", "no-such-model", Usage{Prompt: 10}); known {
		t.Fatal("an unknown cost was reported as known")
	}
}

func TestProvidersAreTriedUnderTheirAlias(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	tb, err := NewTable([]byte(`{"providers":{"gh":{"m":{"input":7,"output":7}}}}`), reg)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := tb.Lookup("github", "m"); !ok || r.Input != 7 {
		t.Fatalf("a price filed under the alias was not found by id: %+v %v", r, ok)
	}
	if r, ok := tb.Lookup("gh", "m"); !ok || r.Input != 7 {
		t.Fatalf("%+v %v", r, ok)
	}
}

func TestCostRules(t *testing.T) {
	r := Rates{Input: 2, Output: 10, Cached: 0.5, Reasoning: 20, CacheCreation: 4}
	cases := []struct {
		name string
		u    Usage
		want float64
	}{
		{"plain", Usage{Prompt: 1_000_000, Completion: 1_000_000}, 12},
		{"cached share charged at its own rate", Usage{Prompt: 1_000_000, Cached: 600_000}, (400_000*2 + 600_000*0.5) / 1e6},
		{"creation share", Usage{Prompt: 1_000_000, CacheCreation: 250_000}, (750_000*2 + 250_000*4) / 1e6},
		{"reasoning share", Usage{Completion: 1_000_000, Reasoning: 400_000}, (600_000*10 + 400_000*20) / 1e6},
		{"cached above the prompt is cut back", Usage{Prompt: 100, Cached: 900}, 100 * 0.5 / 1e6},
		{"reasoning above the completion is cut back", Usage{Completion: 100, Reasoning: 900}, 100 * 20 / 1e6},
		{"negative counts are zero", Usage{Prompt: -5, Completion: -5, Cached: -5}, 0},
		{"the prompt floor is zero", Usage{Prompt: 100, Cached: 80, CacheCreation: 80}, (80*0.5 + 20*4) / 1e6},
	}
	for _, c := range cases {
		if got := r.Cost(c.u); !near(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestOmittedRatesFallBackToInputAndOutput(t *testing.T) {
	tb, err := NewTable([]byte(`{"models":{"m":{"input":2,"output":8}}}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := tb.Lookup("", "m")
	if r.Cached != 2 || r.CacheCreation != 2 || r.Reasoning != 8 {
		t.Fatalf("%+v", r)
	}
	// an explicit zero is a free rate and must not fall back
	tb, _ = NewTable([]byte(`{"models":{"m":{"input":2,"output":8,"cached":0}}}`), nil)
	if r, _ := tb.Lookup("", "m"); r.Cached != 0 {
		t.Fatalf("an explicit zero fell back: %+v", r)
	}
}

func TestMalformedOverridesAreSkippedWithoutLeakingValues(t *testing.T) {
	var lines []string
	log := func(f string, _ ...any) { lines = append(lines, f) }
	o := ParseOverrides(map[string]string{
		"openai": `{"good": {"input": 1, "output": 2}, "bad": {"input": -4}, "typo": {"inptu": 9}, "str": {"input": "secret-123"}}`,
		"broken": `not json`,
	}, log)
	if _, ok := o["openai"]["good"]; !ok {
		t.Fatal("a good entry was dropped")
	}
	for _, m := range []string{"bad", "typo", "str"} {
		if _, ok := o["openai"][m]; ok {
			t.Errorf("malformed entry %q was kept", m)
		}
	}
	if len(o["broken"]) != 0 || len(lines) != 4 {
		t.Fatalf("lines %d: %v", len(lines), lines)
	}
}

func TestTheWarningsNameNoValue(t *testing.T) {
	var out []string
	ParseOverrides(map[string]string{"p": `{"m": {"input": "secret-123"}}`}, func(f string, a ...any) {
		out = append(out, strings.TrimSpace(f))
		for _, x := range a {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	})
	if strings.Contains(strings.Join(out, " "), "secret-123") {
		t.Fatalf("a value leaked: %v", out)
	}
}

func TestTheLoaderRefusesBadPrices(t *testing.T) {
	for name, body := range map[string]string{
		"negative":      `{"models":{"m":{"input":-1}}}`,
		"unknown field": `{"mystery":1}`,
		"not json":      `[`,
	} {
		if _, err := NewTable([]byte(body), nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAStoredCardWithTheUnderscoreSpellingPrices(t *testing.T) {
	o := ParseOverrides(map[string]string{
		"claude": `{"m": {"input": 3, "output": 15, "cache_creation": 4.5}}`,
	}, func(string, ...any) {})
	r, ok := o["claude"]["m"]
	if !ok || !near(r.CacheCreation, 4.5) || !near(r.Input, 3) {
		t.Fatalf("%+v %v", r, ok)
	}
}

func TestTheCamelSpellingWinsWhenARowCarriesBoth(t *testing.T) {
	r, err := ParseCard([]byte(`{"input": 1, "cacheCreation": 7, "cache_creation": 9}`))
	if err != nil || !near(r.CacheCreation, 7) {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestACardWeWriteUsesTheStoredSpelling(t *testing.T) {
	in := Rates{Input: 1, Output: 2, Cached: 0.5, Reasoning: 2, CacheCreation: 1.5}
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"cache_creation":1.5`) || strings.Contains(string(body), "cacheCreation") {
		t.Fatalf("%s", body)
	}
	if out, err := ParseCard(body); err != nil || out != in {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestAPokeAtACardRefusesAnUnknownFieldAndKeepsNoValue(t *testing.T) {
	for name, body := range map[string]string{
		"unknown":  `{"inptu": 9}`,
		"negative": `{"input": -4}`,
		"text":     `{"input": "secret-123"}`,
	} {
		_, err := ParseCard([]byte(body))
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
		if err != nil && strings.Contains(err.Error(), "secret-123") {
			t.Errorf("%s: the value leaked: %v", name, err)
		}
	}
}

func TestCardsLaysTheOverridesOverTheEmbeddedRows(t *testing.T) {
	tb := table(t).WithOverrides(Overrides{
		"github": {"gpt-4o": {Input: 1}},
		"own":    {"m": {Input: 2, Output: 3}},
	})
	cards := tb.Cards()
	if cards["github"]["gpt-4o"].Input != 1 {
		t.Fatalf("an override did not win: %+v", cards["github"])
	}
	if cards["own"]["m"].Output != 3 {
		t.Fatalf("a provider only in the overrides is missing: %+v", cards)
	}
	if _, ok := tb.providers["github"]; ok && tb.providers["github"]["gpt-4o"].Input != 9 {
		t.Fatalf("the view rewrote the baseline: %+v", tb.providers["github"])
	}
}

// A tier is a way of calling one model, not another model: Opus 5.5 at "high"
// costs what Opus 5.5 costs. A tiered id that missed its family's own row would
// be priced as the older, dearer family and every figure on the usage page
// would be wrong.
func TestATieredIDIsPricedAsItsFamilyNotAnOlderOne(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	tb, err := DefaultTable(reg)
	if err != nil {
		t.Fatal(err)
	}
	for model, want := range map[string]Rates{
		"claude-opus-5-5":         {Input: 4, Output: 20, Cached: 0.20, Reasoning: 20, CacheCreation: 5, CacheCreation1h: 8},
		"claude-opus-5-5-high":    {Input: 4, Output: 20, Cached: 0.20, Reasoning: 20, CacheCreation: 5, CacheCreation1h: 8},
		"claude-opus-5-5-max":     {Input: 4, Output: 20, Cached: 0.20, Reasoning: 20, CacheCreation: 5, CacheCreation1h: 8},
		"claude-sonnet-5-5-low":   {Input: 2, Output: 10, Cached: 0.10, Reasoning: 10, CacheCreation: 2.5, CacheCreation1h: 4},
		"claude-sonnet-5-5-max":   {Input: 2, Output: 10, Cached: 0.10, Reasoning: 10, CacheCreation: 2.5, CacheCreation1h: 4},
		"gemini-4-hydrogen-xhigh": {Input: 1.5, Output: 7.5, Cached: 0.075, Reasoning: 7.5, CacheCreation: 1.5, CacheCreation1h: 3},
		"gemini-4-hydrogen":       {Input: 1.5, Output: 7.5, Cached: 0.075, Reasoning: 7.5, CacheCreation: 1.5, CacheCreation1h: 3},
		"gemini-4-neon-high":      {Input: 2, Output: 10, Cached: 0.10, Reasoning: 10, CacheCreation: 0.1875, CacheCreation1h: 4},
	} {
		got, ok := tb.Lookup("antigravity", model)
		if !ok || got != want {
			t.Errorf("%s: %+v (found %v), want %+v", model, got, ok, want)
		}
	}
	if r, _ := tb.Lookup("anthropic", "claude-opus-4-1"); r.Input != 5 {
		t.Errorf("an older Opus stopped being priced as Opus: %+v", r)
	}
}

func TestKimiK31IsPricedAsItsOwnModel(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	tb, err := DefaultTable(reg)
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"kimi-k3.1-pro", "k3.1-pro", "k3.1-pro-highspeed"} {
		if r, ok := tb.Lookup("kimi", model); !ok || r.Input != 2 || r.Output != 10 || r.Cached != 0.20 {
			t.Errorf("%s: %+v (found %v)", model, r, ok)
		}
	}
}

func TestAPromptOverTheThresholdBillsEveryRateAtTheTier(t *testing.T) {
	tb, err := DefaultTable(nil)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := tb.Lookup("claude", "claude-haiku-5-5")
	if !ok || r.LongContext == nil {
		t.Fatalf("haiku 5.5 has no long-context tier: %+v", r)
	}
	// 20K fresh + 90K cached is a 110K prompt, over the 100K threshold.
	got := r.Cost(Usage{Prompt: 110_000, Cached: 90_000, Completion: 1_000})
	want := (20_000*0.5 + 90_000*0.05 + 1_000*2.5) / 1e6
	if !near(got, want) {
		t.Fatalf("over the threshold: %v, want %v", got, want)
	}
	// Exactly 100K stays at the base price.
	at := r.Cost(Usage{Prompt: 100_000, Cached: 90_000, Completion: 1_000})
	if base := (10_000*0.10 + 90_000*0.01 + 1_000*0.50) / 1e6; !near(at, base) {
		t.Fatalf("at the threshold: %v, want %v", at, base)
	}
	// Reasoning bills at the tier's reasoning rate.
	withReasoning := r.Cost(Usage{Prompt: 200_000, Completion: 1_000, Reasoning: 400})
	if want := (200_000*0.5 + 600*2.5 + 400*2.5) / 1e6; !near(withReasoning, want) {
		t.Fatalf("reasoning: %v, want %v", withReasoning, want)
	}
	// Written tokens count toward the prompt that decides the tier.
	written := r.Cost(Usage{Prompt: 101_000, CacheCreation: 101_000})
	if want := 101_000 * 0.625 / 1e6; !near(written, want) {
		t.Fatalf("cache writes decide the tier too: %v, want %v", written, want)
	}
}

func TestAnHourOfCacheWriteBillsAtTwiceInputAndTheRestAtTheFiveMinuteRate(t *testing.T) {
	tb, err := DefaultTable(nil)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := tb.Lookup("claude", "claude-sonnet-5-5")
	got := r.Cost(Usage{Prompt: 10_000, CacheCreation: 10_000, CacheCreation1h: 4_000})
	if want := (6_000*2.5 + 4_000*4.0) / 1e6; !near(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
	// The hour share is part of the writes and never larger than them.
	if over := r.Cost(Usage{Prompt: 3_000, CacheCreation: 3_000, CacheCreation1h: 9_000}); !near(over, 3_000*4.0/1e6) {
		t.Fatalf("an hour share over the writes was not cut back: %v", over)
	}
	// An explicit one-hour rate wins over twice the input.
	custom := Rates{Input: 1, Output: 1, Cached: 1, Reasoning: 1, CacheCreation: 1, CacheCreation1h: 5}
	if got := custom.Cost(Usage{Prompt: 1e6, CacheCreation: 1e6, CacheCreation1h: 1e6}); !near(got, 5) {
		t.Fatalf("%v", got)
	}
}

func TestTheClaudeRatesOfThisReleaseAreThePublishedOnes(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	tb, err := DefaultTable(reg)
	if err != nil {
		t.Fatal(err)
	}
	for model, want := range map[string][4]float64{ // input, output, cached, cache write
		"claude-sonnet-5-5":       {2, 10, 0.10, 2.5},
		"claude-sonnet-5-5-high":  {2, 10, 0.10, 2.5},
		"claude-sonnet-5":         {2, 10, 0.20, 2.5},
		"claude-fable-5-2":        {8, 40, 0.20, 10},
		"claude-fable-5-1":        {10, 50, 0.25, 12.5},
		"claude-fable-5":          {10, 50, 1.00, 12.5},
		"claude-mythos-5-2":       {8, 40, 0.20, 10},
		"claude-mythos-5-1":       {10, 50, 0.25, 12.5},
		"claude-mythos-5":         {10, 50, 1.00, 12.5},
		"claude-opus-5":           {5, 25, 0.50, 6.25},
		"claude-opus-4-8":         {5, 25, 0.50, 6.25},
		"claude-opus-4-7":         {5, 25, 0.50, 6.25},
		"claude-haiku-5-5-medium": {0.10, 0.50, 0.01, 0.125},
	} {
		got, ok := tb.Lookup("claude", model)
		if !ok || got.Input != want[0] || got.Output != want[1] || got.Cached != want[2] || got.CacheCreation != want[3] {
			t.Errorf("%s: %+v (found %v), want %v", model, got, ok, want)
		}
	}
	if r, _ := tb.Lookup("claude", "claude-haiku-5-5-medium"); r.LongContext == nil {
		t.Error("a suffixed Haiku 5.5 id lost its long-context tier")
	}
}

func TestALongContextBlockIsValidatedAndRoundTripsThroughTheStoredSpelling(t *testing.T) {
	for _, bad := range []string{
		`{"input":1,"output":1,"longContext":{"input":2}}`,
		`{"input":1,"output":1,"longContext":{"threshold":0,"input":2}}`,
		`{"input":1,"output":1,"longContext":{"threshold":10,"input":-2}}`,
	} {
		if _, err := ParseCard([]byte(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	card, err := ParseCard([]byte(`{"input":1,"output":2,"long_context":{"threshold":50,"input":3}}`))
	if err != nil || card.LongContext == nil || card.LongContext.Threshold != 50 || card.LongContext.Input != 3 || card.LongContext.Output != 2 {
		t.Fatalf("%+v %v", card, err)
	}
	// A rate the tier leaves out keeps the base value; an hour write the base
	// never named is twice the tier's own input.
	if card.LongContext.Cached != 1 || card.LongContext.CacheCreation != 1 || card.LongContext.CacheCreation1h != 6 {
		t.Fatalf("%+v", card.LongContext)
	}
	raw, err := card.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	again, err := ParseCard(raw)
	if err != nil || !reflect.DeepEqual(again, card) {
		t.Fatalf("round trip: %+v vs %+v (%v) via %s", again, card, err, raw)
	}
}

func TestAnExplicitBaseHourRateKeepsItsValueInTheTier(t *testing.T) {
	card, err := ParseCard([]byte(`{"input":1,"output":2,"cache_creation_1h":5,"long_context":{"threshold":50,"input":3}}`))
	if err != nil || card.LongContext == nil || card.LongContext.CacheCreation1h != 5 {
		t.Fatalf("%+v %v", card.LongContext, err)
	}
	card, err = ParseCard([]byte(`{"input":1,"output":2,"long_context":{"threshold":50,"input":3,"cache_creation_1h":7}}`))
	if err != nil || card.LongContext.CacheCreation1h != 7 {
		t.Fatalf("%+v %v", card.LongContext, err)
	}
}

func TestALongContextRequestBillsItsHourWritesAtTwiceTheTierInput(t *testing.T) {
	card, err := ParseCard([]byte(`{"input":0.1,"output":0.5,"long_context":{"threshold":100000,"input":0.5,"output":2.5}}`))
	if err != nil {
		t.Fatal(err)
	}
	cost := card.Cost(Usage{Prompt: 150_000, CacheCreation: 150_000, CacheCreation1h: 150_000})
	if want := 150_000 * 1.0 / 1e6; math.Abs(cost-want) > 1e-9 {
		t.Fatalf("cost %v, want %v", cost, want)
	}
}

func TestAFreeTaggedModelTakesNoWildcardPrice(t *testing.T) {
	if r, ok := table(t).Lookup("openrouter", "claude-x:free"); ok {
		t.Fatalf("a free variant was priced like its paid sibling: %+v", r)
	}
	if _, ok := table(t).Lookup("openrouter", "claude-x"); !ok {
		t.Fatal("the paid model lost its wildcard price")
	}
}

func TestMiniMaxM4IsPricedOnBothSites(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	tb, err := DefaultTable(reg)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"minimax", "minimax-cn"} {
		r, ok := tb.Lookup(p, "MiniMax-M4")
		if !ok || !near(r.Input, 0.80) || !near(r.Output, 3.10) || !near(r.Cached, 0.05) {
			t.Errorf("%s M4 %+v %v", p, r, ok)
		}
	}
}
