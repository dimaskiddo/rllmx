package upstream

import (
	"testing"
	"testing/fstest"
)

func loadMedia(t *testing.T, files map[string]string) *Registry {
	t.Helper()
	fs := fstest.MapFS{}
	for name, body := range files {
		fs["data/"+name+".json"] = &fstest.MapFile{Data: []byte(body)}
	}
	reg, err := Load(fs, "data")
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestAMediaModelResolvesBareAndPrefixed(t *testing.T) {
	reg := loadMedia(t, map[string]string{"jina-ai": `{
		"id":"jina-ai","category":"apikey","display":{"name":"Jina"},
		"media":{"serviceKinds":["embedding"],"embeddingConfig":{"baseUrl":"https://api.jina.ai/v1/embeddings","authType":"apikey","authHeader":"bearer",
		"models":[{"id":"jina-embeddings-v3","name":"v3","dimensions":1024}]}}}`})
	ref, ok := reg.Media("jina-embeddings-v3", KindEmbedding)
	if !ok || ref.Provider != "jina-ai" || ref.Kind != KindEmbedding {
		t.Fatalf("%+v %v", ref, ok)
	}
	if ref, ok := reg.Media("jina-ai/jina-embeddings-v3", KindEmbedding); !ok || ref.Model != "jina-embeddings-v3" {
		t.Fatalf("%+v %v", ref, ok)
	}
}

func TestAMediaIdTwoProvidersClaimIsAmbiguousBare(t *testing.T) {
	entry := func(id string) string {
		return `{"id":"` + id + `","category":"apikey","display":{"name":"P"},
		"media":{"serviceKinds":["image"],"imageConfig":{"baseUrl":"https://x.example/i","models":[{"id":"shared"}]}}}`
	}
	reg := loadMedia(t, map[string]string{"a": entry("a"), "b": entry("b")})
	if _, ok := reg.Media("shared", KindImage); ok {
		t.Fatal("an ambiguous id resolved without a provider")
	}
	if ref, ok := reg.Media("a/shared", KindImage); !ok || ref.Provider != "a" {
		t.Fatalf("%+v %v", ref, ok)
	}
}

func TestMediaAcceptsTheReferenceShapes(t *testing.T) {
	for name, body := range map[string]string{
		"a hidden kind need not be served": `{"id":"p","category":"apikey","display":{"name":"P"},
			"media":{"serviceKinds":["image"],"hiddenKinds":["tts"],"imageConfig":{"baseUrl":"https://x.example/i"}}}`,
		"a sentinel address with no auth": `{"id":"p","category":"freeTier","display":{"name":"P"},
			"media":{"serviceKinds":["tts"],"noAuth":true,"ttsConfig":{"baseUrl":"edge-tts","authType":"none","authHeader":"none","models":[]}}}`,
		"a regional template": `{"id":"p","category":"apikey","display":{"name":"P"},
			"media":{"serviceKinds":["tts"],"ttsConfig":{"baseUrl":"https://polly.{region}.amazonaws.com/v1/speech","authType":"apikey","authHeader":"bearer"}}}`,
		"no served kind":                     `{"id":"p","category":"webCookie","display":{"name":"P"},"media":{"serviceKinds":[]}}`,
		"a declared kind without its config": `{"id":"p","category":"apikey","display":{"name":"P"},"media":{"serviceKinds":["embedding"]}}`,
		"a model map with the single-image field": `{"id":"p","category":"apikey","display":{"name":"P"},
			"media":{"serviceKinds":["image"],"imageConfig":{"baseUrl":"https://x.example/i","modelMap":{"hub/id":{"path":"fal/id","task":"image-to-image","imageField":"image_url"}}}}}`,
		"a model map with a task": `{"id":"p","category":"apikey","display":{"name":"P"},
			"media":{"serviceKinds":["image"],"imageConfig":{"baseUrl":"https://x.example/i","modelMap":{"hub/id":{"path":"fal/id","task":"image-to-image"}}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			loadMedia(t, map[string]string{"p": body})
		})
	}
}

func TestMediaRefusesWhatItCannotServe(t *testing.T) {
	for name, body := range map[string]string{
		"an unknown kind": `{"id":"p","category":"apikey","display":{"name":"P"},"media":{"serviceKinds":["sound"]}}`,

		"a sentinel address with a key": `{"id":"p","category":"apikey","display":{"name":"P"},
			"media":{"serviceKinds":["tts"],"ttsConfig":{"baseUrl":"edge-tts","authType":"apikey","authHeader":"bearer"}}}`,
		"a plain word with an auth type": `{"id":"p","category":"apikey","display":{"name":"P"},
			"media":{"serviceKinds":["image"],"imageConfig":{"baseUrl":"not a url"}}}`,
		"an image field nobody reads": `{"id":"p","category":"apikey","display":{"name":"P"},
			"media":{"serviceKinds":["image"],"imageConfig":{"baseUrl":"https://x.example/i","modelMap":{"hub/id":{"path":"fal/id","task":"image-to-image","imageField":"image_ulr"}}}}}`,
		"a media id used as chat": `{"id":"p","category":"apikey","display":{"name":"P"},"models":[{"id":"m"}],
			"media":{"serviceKinds":["image"],"imageConfig":{"baseUrl":"https://x.example/i","models":[{"id":"m"}]}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			fs := fstest.MapFS{"data/p.json": &fstest.MapFile{Data: []byte(body)}}
			if _, err := Load(fs, "data"); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestAModelIdThatHoldsASlashResolvesBare(t *testing.T) {
	reg := loadMedia(t, map[string]string{"nvidia": `{"id":"nvidia","category":"freeTier","display":{"name":"NVIDIA"},
		"media":{"serviceKinds":["embedding"],"embeddingConfig":{"baseUrl":"https://integrate.api.nvidia.com/v1/embeddings",
		"models":[{"id":"nvidia/nv-embedqa-e5-v5"}]}}}`})
	if ref, ok := reg.Media("nvidia/nv-embedqa-e5-v5", KindEmbedding); !ok || ref.Provider != "nvidia" || ref.Model != "nvidia/nv-embedqa-e5-v5" {
		t.Fatalf("%+v %v", ref, ok)
	}
}

// A speech name may hold a voice after the model: "grok-tts/ara". It is the model
// with a voice, not a provider named grok-tts, so a bare model id before the first
// slash resolves to the model.
func TestAModelNamedWithAVoiceResolvesToTheModelItBegins(t *testing.T) {
	reg := loadMedia(t, map[string]string{"xai": `{
		"id":"xai","category":"apikey","display":{"name":"X"},
		"media":{"serviceKinds":["tts"],"ttsConfig":{"baseUrl":"https://x.example/tts","authType":"apikey","authHeader":"bearer",
		"models":[{"id":"grok-tts","name":"G"}]}}}`})
	ref, ok := reg.Media("grok-tts/ara", KindTTS)
	if !ok || ref.Provider != "xai" || ref.Model != "grok-tts" {
		t.Fatalf("%+v %v", ref, ok)
	}
	// A provider prefix still wins, and a voice after it is kept for the adapter.
	if ref, ok := reg.Media("xai/grok-tts", KindTTS); !ok || ref.Model != "grok-tts" {
		t.Fatalf("%+v %v", ref, ok)
	}
}

func TestAVoiceSuffixIsOnlyReadForSpeech(t *testing.T) {
	reg := loadMedia(t, map[string]string{"p": `{
		"id":"p","category":"apikey","display":{"name":"P"},
		"media":{"serviceKinds":["image"],"imageConfig":{"baseUrl":"https://x.example/i","models":[{"id":"pic"}]}}}`})
	if ref, ok := reg.Media("pic/extra", KindImage); ok {
		t.Fatalf("an image name with a suffix resolved to %+v", ref)
	}
}

func TestAnAmbiguousModelWithAVoiceDoesNotResolve(t *testing.T) {
	entry := func(id string) string {
		return `{"id":"` + id + `","category":"apikey","display":{"name":"P"},
		"media":{"serviceKinds":["tts"],"ttsConfig":{"baseUrl":"https://x.example/t","authType":"apikey","authHeader":"bearer","models":[{"id":"shared"}]}}}`
	}
	reg := loadMedia(t, map[string]string{"a": entry("a"), "b": entry("b")})
	if ref, ok := reg.Media("shared/nova", KindTTS); ok {
		t.Fatalf("two providers claim the model and it resolved to %+v", ref)
	}
}

func TestAProviderNamedLikeAModelKeepsMeaningProvider(t *testing.T) {
	reg := loadMedia(t, map[string]string{
		"grok-tts": `{"id":"grok-tts","category":"apikey","display":{"name":"P"},
		"media":{"serviceKinds":["tts"],"ttsConfig":{"baseUrl":"https://x.example/t","authType":"apikey","authHeader":"bearer","models":[{"id":"m1"}]}}}`,
		"xai": `{"id":"xai","category":"apikey","display":{"name":"X"},
		"media":{"serviceKinds":["tts"],"ttsConfig":{"baseUrl":"https://y.example/t","authType":"apikey","authHeader":"bearer","models":[{"id":"grok-tts"}]}}}`,
	})
	if ref, ok := reg.Media("grok-tts/m1", KindTTS); !ok || ref.Provider != "grok-tts" || ref.Model != "m1" {
		t.Fatalf("a real provider prefix was read as a model with a voice: %+v %v", ref, ok)
	}
}

// "name/extra" for speech reads name as a speech model only: a bare id that
// belongs to an image model of some provider is never taken for one.
func TestOnlyASpeechModelIsReadFromAModelWithAVoice(t *testing.T) {
	reg := loadMedia(t, map[string]string{"p": `{
		"id":"p","category":"apikey","display":{"name":"P"},
		"media":{"serviceKinds":["image"],"imageConfig":{"baseUrl":"https://x.example/i","models":[{"id":"picture"}]}}}`})
	if ref, ok := reg.Media("picture/nova", KindTTS); ok {
		t.Fatalf("an image model was served as speech: %+v", ref)
	}
	// And for another kind, the voice rule never applies at all.
	speech := loadMedia(t, map[string]string{"x": `{
		"id":"x","category":"apikey","display":{"name":"X"},
		"media":{"serviceKinds":["tts"],"ttsConfig":{"baseUrl":"https://x.example/t","authType":"apikey","authHeader":"bearer","models":[{"id":"talk"}]}}}`})
	if ref, ok := speech.Media("talk/ara", KindImage); ok {
		t.Fatalf("a speech model was served as an image: %+v", ref)
	}
	if ref, ok := speech.Media("talk/ara", ""); ok {
		t.Fatalf("a kind-less lookup read a voice: %+v", ref)
	}
}
