package upstream

import (
	"slices"
	"testing"
)

func shipped(t *testing.T) *Registry {
	t.Helper()
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestUpstageShipsItsTwoSolarModels(t *testing.T) {
	reg := shipped(t)
	up, ok := reg.ByID("upstage")
	if !ok || up.Alias != "upstage" || up.Category != "apikey" {
		t.Fatalf("upstage: %+v %v", up, ok)
	}
	if up.Transport.BaseURL != "https://api.upstage.ai/v1/chat/completions" {
		t.Fatalf("base %q", up.Transport.BaseURL)
	}
	var ids []string
	for _, m := range up.Models {
		ids = append(ids, m.ID)
	}
	if !slices.Equal(ids, []string{"solar-mini-4-5", "solar-pro-4"}) {
		t.Fatalf("models %v", ids)
	}
}

func TestANanoBananaIsBothAChatModelAndAnImageModel(t *testing.T) {
	reg := shipped(t)
	m, ok := reg.Model("antigravity", "gemini-nano-banana-3")
	if !ok || !m.ImageGen || m.Kind != "" {
		t.Fatalf("chat row: %+v %v", m, ok)
	}
	ref, ok := reg.Media("gemini-nano-banana-3", KindImage)
	if !ok || ref.Provider != "antigravity" {
		t.Fatalf("image ref: %+v %v", ref, ok)
	}
}

func TestDeepgramSpeaksThroughTwoAddresses(t *testing.T) {
	reg := shipped(t)
	dg, ok := reg.ByID("deepgram")
	if !ok || dg.Media == nil || dg.Media.TTS == nil {
		t.Fatalf("deepgram has no speech config: %+v", dg.Media)
	}
	tts := dg.Media.TTS
	if tts.BaseURL != "https://api.deepgram.com/v2/speak" || tts.AuraURL != "https://api.deepgram.com/v1/speak" || tts.MaxCharacters != 2000 {
		t.Fatalf("speech config: %+v", tts)
	}
	if !slices.Contains(dg.Media.ServiceKinds, KindTTS) || !slices.Contains(dg.Media.ServiceKinds, KindSTT) {
		t.Fatalf("service kinds %v", dg.Media.ServiceKinds)
	}
	for _, voice := range []string{"flux-sienna-en", "flux-camille-fr"} {
		ref, ok := reg.Media(voice, KindTTS)
		if !ok || ref.Provider != "deepgram" {
			t.Errorf("%s: %+v %v", voice, ref, ok)
		}
	}
}

func TestVoyageOffersOutputSizesOnlyOnItsVariableModels(t *testing.T) {
	reg := shipped(t)
	sizes := []int{256, 512, 1024, 2048}
	for _, id := range []string{"voyage-3-large", "voyage-4-large", "voyage-4", "voyage-4-lite", "voyage-3.5", "voyage-3.5-lite", "voyage-code-3"} {
		m, ok := reg.Model("voyage-ai", id)
		if !ok || !slices.Equal(m.OutputDimensions, sizes) || m.Dimensions != 1024 {
			t.Errorf("%s: %+v %v", id, m, ok)
		}
		if ref, ok := reg.Media(id, KindEmbedding); !ok || ref.Provider != "voyage-ai" {
			t.Errorf("%s is not an embedding model: %+v %v", id, ref, ok)
		}
	}
	for _, id := range []string{"voyage-finance-2", "voyage-law-2", "voyage-multilingual-2"} {
		if m, ok := reg.Model("voyage-ai", id); !ok || len(m.OutputDimensions) != 0 {
			t.Errorf("%s is fixed-size but lists %v", id, m.OutputDimensions)
		}
	}
}

func TestStabilityAnswersWithTheRetirementNotice(t *testing.T) {
	st, ok := shipped(t).ByID("stability-ai")
	if !ok || st.Media == nil || st.Media.Image == nil {
		t.Fatalf("stability: %+v", st)
	}
	const want = "Stability AI retired its image API on December 10, 2026. Select a different image provider."
	if st.Media.Image.RetiredMessage != want {
		t.Fatalf("retired message %q", st.Media.Image.RetiredMessage)
	}
}

func TestTransportFlagsOfTheCatalogSync(t *testing.T) {
	reg := shipped(t)
	vercel, _ := reg.ByID("vercel-ai-gateway")
	if !vercel.Transport.Quirks.ReasoningAliasFields {
		t.Error("Vercel AI Gateway does not lift reasoning aliases")
	}
	oc, _ := reg.ByID("opencode")
	if !oc.Transport.Quirks.ReasoningAliasFields {
		t.Error("OpenCode does not lift reasoning aliases")
	}
	chatgpt, _ := reg.ByID("chatgpt")
	if chatgpt.Transport.ThinkingFormat != "openai-responses" {
		t.Errorf("chatgpt thinking format %q", chatgpt.Transport.ThinkingFormat)
	}
}

func TestOpenCodeNamesTheWireFormatOfEachFreeModel(t *testing.T) {
	reg := shipped(t)
	oc, ok := reg.ByID("opencode")
	if !ok {
		t.Fatal("no opencode provider")
	}
	if oc.Transport.BaseURL != "https://opencode.ai" {
		t.Errorf("base %q", oc.Transport.BaseURL)
	}
	want := map[string]string{
		"muse-spark-1.2-contributor-free": FormatResponses,
		"muse-spark-1.3-contributor-free": FormatResponses,
		"muse-ember-1.1-free":             FormatResponses,
		"crouton-alpha-free":              FormatResponses,
		"tinsel-alpha-free":               FormatResponses,
		"union-alpha":                     FormatClaude,
		"minimax-m2.1-free":               FormatClaude,
		"minimax-m2.5-free":               FormatClaude,
		"minimax-m3-free":                 FormatClaude,
		"qwen3.6-plus-free":               FormatClaude,
		"qwen4-max-free":                  FormatClaude,
	}
	for id, format := range want {
		if m, ok := reg.Model("opencode", id); !ok || m.TargetFormat != format {
			t.Errorf("%s: target %q %v, want %q", id, m.TargetFormat, ok, format)
		}
	}
	so := oc.SystemOne
	if so == nil || so.BaseURL != "https://opencode.ai/inference/systemone/v1/systemone" ||
		so.Headers["x-opencode-client"] != "cli" || so.Headers["User-Agent"] != "opencode/latest/2.7.0/cli" {
		t.Errorf("systemone: %+v", so)
	}
	if m, ok := reg.Model("opencode", "jev-1.13-free"); !ok || m.Kind != "systemone" {
		t.Errorf("jev: %+v %v", m, ok)
	}
}
