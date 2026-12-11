package upstream

import "testing"

// The embedded set must carry every media provider the plan names, with each
// declared kind backed by a config or by an executor-driven body.
func TestTheShippedMediaDataLoadsAndIndexes(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range reg.All() {
		if e.Media == nil {
			continue
		}
		for _, kind := range e.Media.ServiceKinds {
			switch kind {
			case KindLLM, KindSystem, KindImageText:
				continue
			}
			cfg := e.Media.Config(kind)
			if cfg == nil {
				// An executor-driven web provider names no address.
				continue
			}
			if cfg.BaseURL == "" && cfg.AuthType != "none" && kind != KindSearch && !cfg.ExecutorDriven {
				t.Errorf("%s: %s has no address", e.ID, kind)
			}
		}
	}
	for _, want := range []struct{ name, kind string }{
		{"openai/text-embedding-3-large", KindEmbedding},
		{"voyage-3.5", KindEmbedding},
		{"openai/gpt-image-2.5", KindImage},
		{"sd3.5-large", KindImage},
		{"black-forest-labs/flux-dev", KindImage},
		{"grok-2-image-1212", KindImage},
		{"gemini-3.1-flash-image-preview", KindImage},
		{"@cf/black-forest-labs/flux-2-dev", KindImage},
		{"huggingface/black-forest-labs/FLUX.1-schnell", KindImage},
		{"nvidia/nv-embedqa-e5-v5", KindEmbedding},
		{"qwen3-embedding:8b", KindEmbedding},
		{"openai/whisper-1", KindSTT},
		{"openai/tts-1", KindTTS},
		{"nova-3", KindSTT},
	} {
		if ref, ok := reg.Media(want.name, want.kind); !ok || ref.Kind != want.kind {
			t.Errorf("%s (%s) is not indexed: %+v %v", want.name, want.kind, ref, ok)
		}
	}
	for _, id := range []string{"openai", "gemini", "xiaomi-mimo", "ollama-local"} {
		e, _ := reg.ByID(id)
		cfg := e.Media.Config(KindTTS)
		if cfg == nil || (len(cfg.Voices) == 0 && len(e.Models) == 0) {
			t.Errorf("%s has no voices in its data", id)
		}
	}
}

func TestTheShippedGeminiLiveModelsNameTheLiveTransport(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	e, ok := reg.ByID("gemini")
	if !ok {
		t.Fatal("no gemini")
	}
	want := map[string]bool{"gemini-3.5-transcribe-live": false, "gemini-2.5-flash-native-audio-preview-09-17": false}
	for _, m := range e.Models {
		if _, live := want[m.ID]; live {
			want[m.ID] = m.Transport == "gemini-live" && m.Kind == KindSTT
		}
		if m.Transport == "gemini-live" && m.Kind != KindSTT {
			t.Errorf("%s: a live transport on a model that is not transcription", m.ID)
		}
	}
	for id, ok := range want {
		if !ok {
			t.Errorf("%s is missing or does not name the live transport", id)
		}
	}
	for _, id := range []string{"gemini-3.5-transcribe-live", "gemini/gemini-3.5-transcribe-live"} {
		if ref, ok := reg.Media(id, KindSTT); !ok || ref.Provider != "gemini" || ref.Model != "gemini-3.5-transcribe-live" {
			t.Errorf("%s: %+v %v", id, ref, ok)
		}
	}
}
