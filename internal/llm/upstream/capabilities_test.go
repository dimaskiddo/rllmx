package upstream

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func caps(t *testing.T) *Capabilities {
	t.Helper()
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	c, err := LoadCapabilities(reg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTheEmbeddedCapabilityTablesLoad(t *testing.T) {
	c := caps(t)
	if c.ClaudeSignature() == "" || c.GeminiSignature() == "" {
		t.Fatal("a placeholder signature is empty")
	}
	if c.Budget("high") <= c.Budget("low") || c.Budget("low") <= 0 {
		t.Fatalf("budgets %d %d", c.Budget("low"), c.Budget("high"))
	}
	if c.Budget("no-such-level") != 0 {
		t.Fatal("an unknown level has a budget")
	}
}

func TestEverySeedModelResolvesToSomethingUseful(t *testing.T) {
	c := caps(t)
	reg, _ := Default()
	for _, e := range reg.All() {
		for _, m := range e.Models {
			cp := c.For(e.ID, m.ID)
			if cp.MaxOutput <= 0 || cp.ContextWindow <= 0 {
				t.Errorf("%s/%s: %+v", e.ID, m.ID, cp)
			}
		}
	}
}

func TestResolutionOrder(t *testing.T) {
	c := caps(t)
	// provider row beats model row and glob
	if got := c.For("github", "claude-opus-4.8"); got.MaxOutput != 32000 {
		t.Errorf("provider row: %+v", got)
	}
	// the same name elsewhere takes the glob
	if got := c.For("anthropic", "claude-opus-4.8"); got.MaxOutput != 64000 {
		t.Errorf("glob: %+v", got)
	}
	// exact model beats glob
	if got := c.For("openai", "gpt-4o"); got.MaxOutput != 16384 || !got.Vision {
		t.Errorf("model row: %+v", got)
	}
	// a provider alias shares the provider's table
	if got := c.For("gh", "claude-opus-4.8"); got.MaxOutput != 32000 {
		t.Errorf("alias: %+v", got)
	}
	// the name after the last slash is tried
	if got := c.For("openrouter", "anthropic/claude-sonnet-5"); !got.Reasoning || !got.Vision {
		t.Errorf("vendor prefix: %+v", got)
	}
	// unknown model: the defaults
	got := c.For("openai", "totally-unknown")
	if !got.Tools || got.Vision || got.Reasoning || got.ContextWindow != 200000 || got.MaxOutput != 64000 {
		t.Errorf("defaults: %+v", got)
	}
	if got.VisionSet {
		t.Error("a model the tables never mention claims a vision answer")
	}
	if !c.For("openai", "gpt-4o").VisionSet {
		t.Error("a model row is not known about vision")
	}
}

func TestVisionFromTheNameNeverOverridesTheNotVisionList(t *testing.T) {
	c := caps(t)
	for model, want := range map[string]bool{
		"qwen3-vl-plus": true, "glm-4.6v": true, "some-model-vision": true, "llava-13b": true,
		"qwen3-vl-embed": false, "flux-vision": false, "whisper-vision": false, "plain-chat": false, "text-embedding-vl": false,
	} {
		if got := c.For("openai", model).Vision; got != want {
			t.Errorf("%s: vision %v, want %v", model, got, want)
		}
	}
}

func TestAProviderRowIsReturnedAsWrittenEvenWithAVisionLookingName(t *testing.T) {
	reg, _ := Default()
	c, err := NewCapabilities(
		[]byte(`{"providers":{"p":{"my-vision-model":{"contextWindow":5}}}}`),
		[]byte(thinkingJSON), []byte(visionJSON), []byte(`{"rules":[]}`), reg)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.For("p", "my-vision-model"); got.Vision {
		t.Fatal("a provider row was changed by the name rule")
	}
}

func TestThinkingLevels(t *testing.T) {
	c := caps(t)
	if c.Levels("openai", "gpt-4o", nil) != nil {
		t.Error("a model that does not reason has levels")
	}
	// the declared levels win
	if got := c.Levels("anthropic", "claude-opus-5", []string{"low", "high"}); !slices.Equal(got, []string{"low", "high"}) {
		t.Errorf("declared: %v", got)
	}
	// an override beats the format
	if got := c.Levels("gemini", "gemini-4-argon", nil); !slices.Equal(got, []string{"low", "medium", "high"}) {
		t.Errorf("gemini 4: %v", got)
	}
	if got := c.Levels("anthropic", "claude-opus-4.6", nil); slices.Contains(got, "xhigh") || !slices.Contains(got, "max") {
		t.Errorf("claude 4.6: %v", got)
	}
	// a provider-qualified rule applies to that provider only
	if got := c.Levels("codex", "gpt-6-sol", nil); !slices.Contains(got, "max") {
		t.Errorf("codex gpt-6: %v", got)
	}
	// gpt-5.6 has a rule of its own that only codex gets; another provider serving
	// the same model name must fall through to the format's set.
	if got := c.Levels("codex", "gpt-5.6-sol", nil); !slices.Contains(got, "ultra") {
		t.Errorf("codex gpt-5.6 lost its qualified rule: %v", got)
	}
	if got := c.Levels("openai", "gpt-5.6-sol", nil); slices.Contains(got, "ultra") {
		t.Errorf("a codex-only level leaked to openai: %v", got)
	}
	// the format's set, with none removed for a model that cannot disable
	got := c.Levels("openai", "o3", nil)
	if slices.Contains(got, "none") || !slices.Contains(got, "high") {
		t.Errorf("o3: %v", got)
	}
	if got := c.Levels("deepseek", "deepseek-v4-pro", nil); !slices.Equal(got, []string{"none", "high", "max"}) {
		t.Errorf("deepseek: %v", got)
	}
}

func TestParamRulesApplyInFileOrderAndHonorProviderAndExclusion(t *testing.T) {
	c := caps(t)
	if r := c.ParamRules("openai", "gpt-4o"); len(r) != 0 {
		t.Errorf("a plain model got rules: %+v", r)
	}
	r := c.ParamRules("openai", "gpt-5.6-sol")
	if len(r) != 1 || !slices.Contains(r[0].Drop, "temperature") {
		t.Errorf("gpt-5: %+v", r)
	}
	if r := c.ParamRules("anthropic", "claude-opus-5"); len(r) != 1 || r[0].Drop[0] != "temperature" {
		t.Errorf("claude opus: %+v", r)
	}
	if r := c.ParamRules("deepseek", "deepseek-reasoner"); len(r) != 1 {
		t.Errorf("deepseek reasoner: %+v", r)
	}
	if r := c.ParamRules("openai", "deepseek-reasoner"); len(r) != 0 {
		t.Errorf("a provider-qualified rule leaked: %+v", r)
	}
	if r := c.ParamRules("github", "anything"); len(r) != 1 || !r[0].FlattenContent {
		t.Errorf("github: %+v", r)
	}
}

const thinkingJSON = `{"base":["low"],"formats":{},"rules":[],"budgets":{},"claudeSignature":"a","geminiSignature":"b","geminiCliSignature":"c","antigravitySignature":"d","vertexSignature":"e"}`
const visionJSON = `{"not":["embed"],"name":["vision"]}`

func TestTheCapabilityLoaderRefusesBadTables(t *testing.T) {
	reg, _ := Default()
	good := map[string]string{"cap": `{}`, "think": thinkingJSON, "vision": visionJSON, "params": `{"rules":[]}`}
	build := func(over map[string]string) error {
		m := map[string]string{}
		for k, v := range good {
			m[k] = v
		}
		for k, v := range over {
			m[k] = v
		}
		_, err := NewCapabilities([]byte(m["cap"]), []byte(m["think"]), []byte(m["vision"]), []byte(m["params"]), reg)
		return err
	}
	if err := build(nil); err != nil {
		t.Fatalf("the good tables fail: %v", err)
	}
	cases := map[string]struct {
		over map[string]string
		want string
	}{
		"unknown field":             {map[string]string{"cap": `{"models":{"m":{"vison":true}}}`}, "unknown field"},
		"negative limit":            {map[string]string{"cap": `{"models":{"m":{"maxOutput":-1}}}`}, "negative"},
		"inverted range":            {map[string]string{"cap": `{"models":{"m":{"thinkingMin":9,"thinkingMax":1}}}`}, "inverted"},
		"empty pattern":             {map[string]string{"cap": `{"patterns":[{"pattern":"","set":{}}]}`}, "empty"},
		"pattern set unknown key":   {map[string]string{"cap": `{"patterns":[{"pattern":"a*","set":{"x":1}}]}`}, "unknown field"},
		"thinking rule no levels":   {map[string]string{"think": `{"base":["a"],"rules":[{"pattern":"a"}],"claudeSignature":"a","geminiSignature":"b","geminiCliSignature":"c","antigravitySignature":"d","vertexSignature":"e"}`}, "levels"},
		"budget out of range":       {map[string]string{"think": `{"base":["a"],"budgets":{"x":-5},"claudeSignature":"a","geminiSignature":"b","geminiCliSignature":"c","antigravitySignature":"d","vertexSignature":"e"}`}, "range"},
		"no placeholder":            {map[string]string{"think": `{"base":["a"],"claudeSignature":"","geminiSignature":"b"}`}, "signatures"},
		"no google signature":       {map[string]string{"think": `{"base":["a"],"claudeSignature":"a","geminiSignature":"b","geminiCliSignature":"c","antigravitySignature":"","vertexSignature":"e"}`}, "Antigravity"},
		"vision no patterns":        {map[string]string{"vision": `{"not":[],"name":["v"]}`}, "no patterns"},
		"vision bad regexp":         {map[string]string{"vision": `{"not":["("],"name":["v"]}`}, "compile"},
		"param rule does nothing":   {map[string]string{"params": `{"rules":[{"pattern":"a*"}]}`}, "does nothing"},
		"param negative cap":        {map[string]string{"params": `{"rules":[{"pattern":"a*","capOutput":-1}]}`}, "negative"},
		"exclude without pattern":   {map[string]string{"params": `{"rules":[{"exclude":"a*","drop":["x"]}]}`}, "exclusion"},
		"credential-shaped field":   {map[string]string{"params": `{"rules":[{"drop":["api_key"]}]}`}, "credential"},
		"credential-shaped default": {map[string]string{"params": `{"rules":[{"defaults":{"api_key":"x"}}]}`}, "credential"},
		"empty default path":        {map[string]string{"params": `{"rules":[{"defaults":{"":"x"}}]}`}, "credential"},
		"two values":                {map[string]string{"cap": `{}{}`}, "more than one"},
		"not json":                  {map[string]string{"params": `[`}, "valid JSON"},
	}
	for name, c := range cases {
		err := build(c.over)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func TestACapabilityErrorRepeatsNoTableContent(t *testing.T) {
	reg, _ := Default()
	secret := "sk-secret-table-value"
	_, err := NewCapabilities([]byte(`{"models":{"m":{"`+secret+`":1}}}`), []byte(thinkingJSON), []byte(visionJSON), []byte(`{"rules":[]}`), reg)
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("%v", err)
	}
}

// What an operator declares for a custom model reaches the lookup, under the
// alias the dashboard stores or the id a request resolves to, and a declared
// flag wins both ways.
func TestADeclaredCustomModelCarriesItsCapabilities(t *testing.T) {
	c := caps(t)
	const provider, model = "my-endpoint", "my-model"
	if c.For(provider, model).Vision {
		t.Fatal("the fixture is already a vision model")
	}
	on, off := true, false
	c.SetCustom(map[string]Declared{
		provider + "/" + model: {Vision: &on, Reasoning: &on, Audio: &on},
		"other/model":          {Vision: &on},
	})
	got := c.For(provider, model)
	if !got.Vision || !got.Reasoning || !got.AudioInput {
		t.Fatalf("%+v", got)
	}
	// A declared audio off wins over a table that says the model reads sound.
	if !c.For("gemini", "gemini-2.5-pro").AudioInput {
		t.Fatal("the fixture does not read audio")
	}
	c.SetCustom(map[string]Declared{"gemini/gemini-2.5-pro": {Audio: &off}})
	if c.For("gemini", "gemini-2.5-pro").AudioInput {
		t.Fatal("a declared audio off was ignored")
	}
	// The learned-vision path declares one flag and must keep the others.
	c.SetCustom(map[string]Declared{provider + "/" + model: {Audio: &on}})
	c.Declare(provider, model, Declared{Vision: &on})
	if !c.For(provider, model).AudioInput {
		t.Fatal("a declaration erased the audio flag")
	}
	if c.For(provider, "another-model").Vision {
		t.Fatal("another model took the declaration")
	}
	// A declared "off" wins over a table that says otherwise.
	if !c.For("openai", "gpt-4o").Vision {
		t.Fatal("the fixture is not a vision model")
	}
	c.SetCustom(map[string]Declared{"openai/gpt-4o": {Vision: &off}})
	if c.For("openai", "gpt-4o").Vision {
		t.Fatal("a declared off was ignored")
	}
	// An alias the dashboard stored reaches the id a request names.
	c.SetCustom(map[string]Declared{"cc/my-custom": {Vision: &on}})
	if !c.For("cc", "my-custom").Vision || !c.For("claude", "my-custom").Vision {
		t.Fatal("a declaration stored under the alias was lost")
	}
}

func TestALearnedFlagKeepsWhatTheOperatorStoredUnderTheAlias(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	c, err := LoadCapabilities(reg)
	if err != nil {
		t.Fatal(err)
	}
	on := true
	c.SetCustom(map[string]Declared{"cc/claude-custom": {Reasoning: &on, Audio: &on}})
	c.Declare("claude", "claude-custom", Declared{Vision: &on})
	got := c.For("claude", "claude-custom")
	if !got.Vision || !got.Reasoning || !got.AudioInput {
		t.Fatalf("a learned vision flag hid the stored ones: %+v", got)
	}
}

// Neon and Hydrogen take a fourth level above high, and Antigravity's Claude 5.5
// takes max, so the picker offers them and a request for one is not turned into
// something else. Argon and Carbon stay at three.
func TestTheNewAntigravityTiersOfferTheirOwnLevels(t *testing.T) {
	c := caps(t)
	for model, want := range map[string][]string{
		"gemini-4-neon-high":     {"low", "medium", "high", "xhigh"},
		"gemini-4-hydrogen":      {"low", "medium", "high", "xhigh"},
		"gemini-4-carbon":        {"low", "medium", "high"},
		"claude-opus-5-5-max":    {"low", "medium", "high", "max"},
		"claude-sonnet-5-5-high": {"low", "medium", "high", "max"},
	} {
		if got := c.Levels("antigravity", model, nil); !slices.Equal(got, want) {
			t.Errorf("%s offers %v, want %v", model, got, want)
		}
	}
	if got := c.Levels("anthropic", "claude-opus-5-5", nil); slices.Equal(got, []string{"low", "medium", "high", "max"}) {
		t.Errorf("the Antigravity-only rule reached the Anthropic API: %v", got)
	}
}

func TestKimiK31IsAMillionTokenReasoningModelThatCannotSwitchThinkingOff(t *testing.T) {
	c := caps(t)
	for _, model := range []string{"k3.1-pro", "k3.1-pro-highspeed"} {
		cp := c.For("kimi", model)
		if !cp.Reasoning || cp.ThinkingCanOff || cp.ThinkingFormat != "kimi" || cp.ContextWindow != 1048576 || cp.MaxOutput != 131072 || !cp.Vision {
			t.Errorf("%s: %+v", model, cp)
		}
	}
}

func TestCommandCodeDeepSeekV41FlashAlwaysThinksFromLow(t *testing.T) {
	c := caps(t)
	for _, model := range []string{"deepseek-v4.1-flash", "deepseek/deepseek-v4.1-flash"} {
		cp := c.For("commandcode", model)
		if !cp.Reasoning || cp.ThinkingCanOff || !cp.ThinkingRequired {
			t.Errorf("%s: %+v", model, cp)
		}
		if got := c.Levels("commandcode", model, nil); !slices.Equal(got, []string{"low", "medium", "high", "xhigh", "max"}) {
			t.Errorf("%s levels: %v", model, got)
		}
	}
	// The rows that were there before keep their answers: another lane serving the
	// same id, the -fast variant, and another Command Code model that cannot
	// switch thinking off but is not marked as requiring an effort.
	if cp := c.For("opencode-go", "deepseek-v4.1-flash"); !cp.ThinkingCanOff || cp.ThinkingRequired {
		t.Errorf("opencode-go: %+v", cp)
	}
	if cp := c.For("commandcode", "deepseek/deepseek-v4.1-flash-fast"); !cp.ThinkingCanOff || cp.ThinkingRequired {
		t.Errorf("-fast: %+v", cp)
	}
	if cp := c.For("commandcode", "xiaomi/mimo-v2.5-pro"); cp.ThinkingCanOff || cp.ThinkingRequired {
		t.Errorf("mimo: %+v", cp)
	}
	if cp := c.For("commandcode", "zai-org/GLM-5.2"); cp.ThinkingRequired {
		t.Errorf("glm: %+v", cp)
	}
}

func TestTheNewCatalogRowsCarryTheirLimits(t *testing.T) {
	c := caps(t)
	if cp := c.For("nvidia", "nvidia/nemotron-3-ultra-550b-a55b"); !cp.Tools || cp.ContextWindow != 1000000 || cp.MaxOutput != 8192 {
		t.Errorf("nemotron 3 ultra: %+v", cp)
	}
	for _, model := range []string{"mistral-large-latest", "mistral-large-4", "mistral-large-4-0"} {
		if cp := c.For("mistral", model); cp.ContextWindow != 1048576 || !cp.Vision {
			t.Errorf("%s: %+v", model, cp)
		}
	}
	for _, model := range []string{"claude-opus-5-5-max", "claude-sonnet-5-5-max"} {
		if cp := c.For("antigravity", model); cp.MaxOutput != 128000 || cp.ContextWindow != 1000000 || cp.ThinkingFormat != "claude-adaptive" {
			t.Errorf("%s: %+v", model, cp)
		}
	}
	for _, model := range []string{"claude-opus-5.5", "claude-opus-5-5", "claude-opus-5-5-high"} {
		if cp := c.For("anthropic", model); cp.MaxOutput != 128000 || cp.ThinkingCanOff || !cp.RelaxToolChoice {
			t.Errorf("%s: %+v", model, cp)
		}
	}
}

func TestOnlyHydrogenReadsALongDecodeAndOnlyThereDoesTheCeilingMove(t *testing.T) {
	c := caps(t)
	for _, tc := range []struct {
		provider, model string
		long            bool
	}{
		{"gemini", "gemini-4-hydrogen", true},
		{"antigravity", "gemini-4-hydrogen-high", true},
		{"antigravity", "gemini-4-hydrogen", true},
		{"gemini", "gemini-4-argon", false},
		{"antigravity", "gemini-4-carbon", false},
		{"gemini", "gemini-3.8-flash", false},
		{"openai", "gpt-6", false},
	} {
		got := c.For(tc.provider, tc.model)
		if got.LongDecode != tc.long {
			t.Errorf("%s/%s: longDecode %v", tc.provider, tc.model, got.LongDecode)
		}
		if got.MaxOutput != 65536 && tc.long {
			t.Errorf("%s/%s: one hop returns at most 64K, got %d", tc.provider, tc.model, got.MaxOutput)
		}
	}
	if got := c.For("gemini", "gemini-4-hydrogen"); !got.Reasoning || got.ThinkingFormat != "gemini-level" || got.ThinkingCanOff {
		t.Errorf("the family's own rules were lost behind the longer row: %+v", got)
	}
}

func TestQwenModelsAreAskedToThinkTheQwenWay(t *testing.T) {
	c := caps(t)
	for _, tc := range []struct{ provider, model string }{
		{"qwencloud", "qwen4-max"}, {"qwencloud", "qwen3.8-flash"}, {"qwencloud", "qwen3.7-plus"},
		{"qwencloud", "qwen3.6-flash"}, {"alitp-intl", "qwen3.7-max"}, {"alicode", "qwen3-coder-plus"},
		{"alicode-intl", "qwen3.5-plus"}, {"alims-intl", "qwen3-max"}, {"openrouter", "qwen/qwen3-235b-a22b"},
		{"openai", "qwen2.5-vl-72b"}, {"openai", "qwen3-omni-flash"},
	} {
		got := c.For(tc.provider, tc.model)
		if got.ThinkingFormat != "qwen" || !got.Reasoning {
			t.Errorf("%s/%s: %+v", tc.provider, tc.model, got)
		}
	}
	if got := c.For("openai", "qwq-32b"); got.ThinkingFormat != "qwen" || got.ThinkingCanOff {
		t.Errorf("qwq always thinks: %+v", got)
	}
	if got := c.For("openai", "qwen3-max"); got.Vision || got.ContextWindow != 1000000 || got.MaxOutput != 65536 {
		t.Errorf("Alibaba's Max line is text only: %+v", got)
	}
	if got := c.For("qwencloud", "deepseek-v4-pro-0813"); got.ThinkingFormat != "deepseek" {
		t.Errorf("a row of another family on the same provider changed: %+v", got)
	}
	if got := c.For("qwencloud", "qwen4-max"); got.MaxOutput != 393216 || got.ContextWindow != 1000000 {
		t.Errorf("the provider row's limits were lost: %+v", got)
	}
	if got := c.For("openai", "gpt-4o"); got.ThinkingFormat == "qwen" {
		t.Errorf("another family was given the shape: %+v", got)
	}
	if got := c.For("openai", "qwen3-vl-plus"); !got.Vision || got.ThinkingFormat != "qwen" {
		t.Errorf("a Qwen vision model: %+v", got)
	}
}

func TestTheQwenLevelsAreTheBaseSet(t *testing.T) {
	c := caps(t)
	if got := c.Levels("qwencloud", "qwen4-max", nil); !slices.Equal(got, []string{"none", "low", "medium", "high"}) {
		t.Errorf("qwen4-max: %v", got)
	}
	if got := c.Levels("alitp-intl", "qwen3.7-max", nil); !slices.Equal(got, []string{"none", "low", "medium", "high"}) {
		t.Errorf("qwen3.7-max: %v", got)
	}
}

func TestAProviderMayNameTheQwenShapeForAllItsModels(t *testing.T) {
	ok := `{"id":"a","category":"apikey","transport":{"baseUrl":"https://x.example/v1/chat","thinkingFormat":"qwen"},"models":[]}`
	if _, err := Load(fstest.MapFS{"data/a.json": mapFile(ok)}, "data"); err != nil {
		t.Fatalf("the shape the writer reads was refused: %v", err)
	}
}

func TestTheMiMoFamilyReadsImages(t *testing.T) {
	c := caps(t)
	for _, model := range []string{"mimo-v2.6-flash", "mimo-v2.6-pro", "mimo-v2.5-pro", "mimo-v2-omni", "mimo-v2-flash"} {
		if got := c.For("xiaomi-mimo", model); !got.Vision || !got.Reasoning {
			t.Errorf("%s: %+v", model, got)
		}
	}
}

// The families every provider shares a name with answer vision and reasoning the
// same way, and a provider that gates one says so with a row of its own.
func TestTheSharedFamiliesAnswerVisionAndReasoning(t *testing.T) {
	c := caps(t)
	for _, tc := range []struct {
		provider, model string
		vision, reason  bool
	}{
		{"kimi", "kimi-k2.6", true, true},
		{"kimi", "k3.1-pro", true, true},
		{"opencode-go", "kimi-k2.5", true, true},
		{"codebuddy-intl", "kimi-k2.6", true, true},
		{"minimax", "MiniMax-M3", true, true},
		{"minimax", "MiniMax-M2.7", false, true},
		{"openrouter", "minimax/minimax-m3", true, true},
		{"deepseek", "deepseek-v4.1-flash", true, true},
		{"deepseek", "deepseek-chat", false, false},
		{"alitp-intl", "qwen3.7-max", false, true},
		{"alitp-intl", "qwen4-max", true, true},
		{"openai", "qwen3-max", false, true},
		{"openai", "gpt-oss-120b", false, true},
		{"openai", "gpt-4-turbo", true, false},
		{"openai", "claude-3-5-sonnet", true, false},
		{"openai", "grok-code-fast-1", false, true},
		{"openai", "llama-4-maverick", true, false},
		{"openai", "o1-mini", false, true},
		{"nous", "meituan/longcat-2.5-preview:free", true, true},
		{"opencode-go", "claude-haiku-5-5", true, true},
		{"codebuddy-intl", "glm-5v-turbo", true, true},
		{"xiaomi-mimo", "mimo-v2.6-flash", true, true},
		// The one provider that answers a shared name differently.
		{"commandcode", "xiaomi/mimo-v2.5-pro", false, true},
	} {
		got := c.For(tc.provider, tc.model)
		if got.Vision != tc.vision || got.Reasoning != tc.reason {
			t.Errorf("%s/%s: vision=%v reasoning=%v, want %v %v", tc.provider, tc.model, got.Vision, got.Reasoning, tc.vision, tc.reason)
		}
	}
}

func TestTheCapabilitiesOfTheSyncAreResolved(t *testing.T) {
	c := caps(t)
	for name, tc := range map[string]struct {
		provider, model string
		want            Capability
	}{
		"glm 5.4 keeps the 1M window and forced thinking": {"glm", "glm-5.4", Capability{Vision: true, VideoInput: true, PDF: true, Reasoning: true, ThinkingFormat: "zai", ThinkingEffortSupported: true, ThinkingCanOff: false, ContextWindow: 1000000, MaxOutput: 128000}},
		"a hyphenated glm id reaches the same row":        {"glm", "glm-5-4", Capability{Vision: true, VideoInput: true, PDF: true, Reasoning: true, ThinkingFormat: "zai", ThinkingEffortSupported: true, ThinkingCanOff: false, ContextWindow: 1000000, MaxOutput: 128000}},
		"nvidia's miniMax m3.1 flash":                     {"nvidia", "minimaxai/minimax-m3.1-flash", Capability{Vision: true, Tools: true, Reasoning: true, ThinkingFormat: "openai", ThinkingCanOff: false, ContextWindow: 262144, MaxOutput: 131072}},
		"kiro's auto is vision capable":                   {"kiro", "auto", Capability{Vision: true}},
	} {
		got := c.For(tc.provider, tc.model)
		if got.Vision != tc.want.Vision || got.Reasoning != tc.want.Reasoning {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
		if tc.want.ThinkingFormat != "" && got.ThinkingCanOff != tc.want.ThinkingCanOff {
			t.Errorf("%s: thinkingCanOff %v, want %v", name, got.ThinkingCanOff, tc.want.ThinkingCanOff)
		}
		if tc.want.VideoInput != got.VideoInput || tc.want.PDF != got.PDF {
			t.Errorf("%s: video %v pdf %v, want video %v pdf %v", name, got.VideoInput, got.PDF, tc.want.VideoInput, tc.want.PDF)
		}
		if tc.want.Tools && !got.Tools {
			t.Errorf("%s: tools off", name)
		}
		if tc.want.ContextWindow != 0 && got.ContextWindow != tc.want.ContextWindow {
			t.Errorf("%s: context %d, want %d", name, got.ContextWindow, tc.want.ContextWindow)
		}
		if tc.want.MaxOutput != 0 && got.MaxOutput != tc.want.MaxOutput {
			t.Errorf("%s: maxOutput %d, want %d", name, got.MaxOutput, tc.want.MaxOutput)
		}
		if tc.want.ThinkingFormat != "" && got.ThinkingFormat != tc.want.ThinkingFormat {
			t.Errorf("%s: thinking format %q, want %q", name, got.ThinkingFormat, tc.want.ThinkingFormat)
		}
		if tc.want.ThinkingEffortSupported && !got.ThinkingEffortSupported {
			t.Errorf("%s: effort off", name)
		}
	}
}

func TestEveryCommandCodeModelIsCappedAtTheOutputTheWireTakes(t *testing.T) {
	c := caps(t)
	for _, model := range []string{"deepseek/deepseek-v4-pro", "deepseek/deepseek-v4.1-flash", "zai-org/GLM-5.4", "moonshotai/Kimi-K3.1-Pro", "a-model-no-row-names"} {
		if got := c.For("commandcode", model); got.MaxOutput != 200000 {
			t.Errorf("%s: maxOutput %d, want the wire's 200000", model, got.MaxOutput)
		}
	}
	if got := c.For("deepseek", "deepseek-v4-pro"); got.MaxOutput != 384000 {
		t.Errorf("another provider kept its own cap: %d", got.MaxOutput)
	}
}

// The cap rule once matched first and left every model without reasoning, a
// thinking format and its window.
func TestACommandCodeModelKeepsItsReasoningWindowAndImageInput(t *testing.T) {
	c := caps(t)
	for model, vision := range map[string]bool{
		"zai-org/GLM-5.4": true, "moonshotai/Kimi-K3.1-Pro": true, "Qwen/Qwen3.7-Plus": true, "a-model-no-row-names": true,
		"deepseek/deepseek-v4-pro": false, "zai-org/GLM-5.2": false, "Qwen/Qwen3.7-Max": false, "stepfun/Step-3.5-Flash": false,
	} {
		got := c.For("commandcode", model)
		if !got.Reasoning || got.ThinkingFormat != "commandcode" || got.ContextWindow != 1000000 {
			t.Errorf("%s lost what the lane gives every model: %+v", model, got)
		}
		if got.Vision != vision {
			t.Errorf("%s: vision %v, want %v", model, got.Vision, vision)
		}
	}
}

// A global row or family rule written for a model's own vendor answered first
// and handed the lane a window, a thinking format and media input it does not take.
func TestACommandCodeModelWithAFamilyRowStillGetsTheLaneDefaults(t *testing.T) {
	c := caps(t)
	for _, model := range []string{"claude-fable-5-2", "google/gemini-4-carbon"} {
		got := c.For("commandcode", model)
		if got.ThinkingFormat != "commandcode" || got.ContextWindow != 1000000 || got.MaxOutput != 200000 {
			t.Errorf("%s: %+v", model, got)
		}
		if got.PDF || got.AudioInput || got.VideoInput {
			t.Errorf("%s: the lane accepts only text and images: %+v", model, got)
		}
	}
	if got := c.For("google", "gemini-4-carbon"); got.ThinkingFormat != "gemini-level" {
		t.Errorf("another provider lost the family rule: %+v", got)
	}
}

func TestAComboSeatUnderTheProvidersAliasGetsTheSameCapabilities(t *testing.T) {
	c := caps(t)
	// "kr" is Kiro's operator-facing alias; capability rows are keyed by its id.
	for _, provider := range []string{"kiro", "kr"} {
		if got := c.For(provider, "auto"); !got.Vision {
			t.Errorf("%s/auto: vision %v", provider, got.Vision)
		}
		if got := c.For(provider, "glm-5-4"); !got.Reasoning || got.ThinkingCanOff {
			t.Errorf("%s/glm-5-4: %+v", provider, got)
		}
	}
}

func TestTheDataSwitchesOnWhatTheTranslatorsOnlyActOnWhenAskedTo(t *testing.T) {
	c := caps(t)
	var coerce bool
	for _, r := range c.ParamRules("nvidia", "some-model") {
		coerce = coerce || r.CoerceSchemaNumbers
	}
	if !coerce {
		t.Error("nvidia schemas are not coerced")
	}
	for _, r := range c.ParamRules("openai", "gpt-4o") {
		if r.CoerceSchemaNumbers {
			t.Error("another provider's schemas are coerced")
		}
	}
	for _, model := range []string{"claude-opus-5.5", "claude-opus-5-5", "claude-opus-5-5-high", "claude-opus-5.5-thinking-agentic"} {
		if got := c.For("anthropic", model); !got.RelaxToolChoice {
			t.Errorf("%s keeps a forced tool choice that it refuses", model)
		}
	}
	if c.For("anthropic", "claude-opus-5").RelaxToolChoice || c.For("anthropic", "claude-sonnet-5").RelaxToolChoice {
		t.Error("a model that takes a forced tool choice has it relaxed")
	}
}

func TestModelNamesAddTheDottedGLMVersionInAnyCaseAndOnlyForGLM(t *testing.T) {
	for model, want := range map[string][]string{
		"glm-5-4":           {"glm-5-4", "glm-5.4"},
		"zai-org/GLM-5-4":   {"zai-org/GLM-5-4", "GLM-5-4", "zai-org/glm-5.4", "glm-5.4"},
		"GLM-5-4-fast":      {"GLM-5-4-fast", "glm-5.4-fast"},
		"glm-5.4":           {"glm-5.4"},
		"deepseek-v4-pro":   {"deepseek-v4-pro"},
		"vendor/some-model": {"vendor/some-model", "some-model"},
	} {
		got := modelNames(model)
		if !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", model, got, want)
		}
	}
}

func TestMistralFillsTheVibeCallSource(t *testing.T) {
	c := caps(t)
	var found bool
	for _, r := range c.ParamRules("mistral", "mistral-large-latest") {
		found = found || string(r.Defaults["metadata.call_source"]) == `"vibe_code"`
	}
	if !found {
		t.Error("a Mistral request does not carry the Vibe call source")
	}
	for _, r := range c.ParamRules("openai", "gpt-5") {
		if len(r.Defaults) > 0 {
			t.Error("another provider gets a default field")
		}
	}
}

func TestMiniMaxM4KeepsItsEffortWhileTheOlderModelsDropIt(t *testing.T) {
	c := caps(t)
	for _, p := range []string{"minimax", "minimax-cn"} {
		m4 := c.For(p, "MiniMax-M4")
		if m4.DropOutputConfig {
			t.Errorf("%s drops output_config from M4, which takes an effort", p)
		}
		if m4.ContextWindow != 1000000 || m4.MaxOutput != 262144 || !m4.Reasoning || !m4.Vision {
			t.Errorf("%s M4 limits %+v", p, m4)
		}
		if m4.ThinkingCanOff {
			t.Errorf("%s M4 can switch thinking off", p)
		}
		if !c.For(p, "MiniMax-M3").DropOutputConfig {
			t.Errorf("%s M3 keeps output_config", p)
		}
	}
	if c.For("minimax", "MiniMax-M3.1-Flash").DropOutputConfig != true {
		t.Error("M3.1 Flash does not fall to the M3 rule")
	}
}

func TestMuseEmberFreeOnOpenCodeGoIsSentNoStopSequences(t *testing.T) {
	c := caps(t)
	drops := func(provider, model string) bool {
		for _, r := range c.ParamRules(provider, model) {
			if slices.Contains(r.Drop, "stop") {
				return true
			}
		}
		return false
	}
	if !drops("opencode-go", "muse-ember-1.1-free") || !drops("opencode-go", "Muse-Ember-1.1-Free") {
		t.Error("opencode-go sends stop to Muse Ember 1.1 Free")
	}
	if drops("openai", "muse-ember-1.1-free") {
		t.Error("the rule leaked to another provider")
	}
	if drops("opencode-go", "muse-ember-1.2") {
		t.Error("the rule reached another model")
	}
}

func TestTheGoogleAIPlanModelsThinkInLevelsAndNeverRunALongDecode(t *testing.T) {
	c := caps(t)
	for _, id := range []string{"gemini-4-hydrogen", "gemini-4-neon", "gemini-4-carbon", "gemini-flash-lite-latest"} {
		got := c.For("google-ai-plan", id)
		if !got.Reasoning || !got.Vision || !got.VideoInput || !got.AudioInput || got.ThinkingFormat != "gemini-level" || got.ThinkingCanOff ||
			got.ContextWindow != 1048576 || got.MaxOutput != 65536 {
			t.Errorf("%s: %+v", id, got)
		}
		if got.LongDecode {
			t.Errorf("%s: the plan continues no answer over several calls", id)
		}
	}
	if !c.For("antigravity", "gemini-4-hydrogen-high").LongDecode {
		t.Error("the row for the plan reached Antigravity's Hydrogen")
	}
}

func TestModelsThatRefuseAForcedToolChoiceRelaxIt(t *testing.T) {
	c := caps(t)
	for _, model := range []string{"claude-fable-5-1", "claude-fable-5-2", "claude-sonnet-5-5", "claude-sonnet-5.5", "claude-sonnet-5-5-max"} {
		if !c.For("anthropic", model).RelaxToolChoice {
			t.Errorf("%s keeps a forced tool choice", model)
		}
	}
}

func TestSonnet55NamesItsOwnOffType(t *testing.T) {
	c := caps(t)
	for _, model := range []string{"claude-sonnet-5.5", "claude-sonnet-5-5", "claude-sonnet-5-5-high"} {
		if cp := c.For("anthropic", model); cp.ThinkingOffType != "between_tools" || cp.MaxOutput != 128000 {
			t.Errorf("%s: %+v", model, cp)
		}
	}
	if cp := c.For("anthropic", "claude-sonnet-5"); cp.ThinkingOffType != "" {
		t.Errorf("Sonnet 5 takes disabled: %+v", cp)
	}
}
