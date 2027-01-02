package upstream

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestAChatModelThatAlsoDrawsIsIndexedForImages(t *testing.T) {
	reg, err := Load(fstest.MapFS{"data/ag.json": mapFile(
		`{"id":"ag","category":"oauth","transport":{"baseUrl":"https://x.example/v1"},` +
			`"models":[{"id":"gemini-nano-banana-3","imageGen":true},{"id":"gemini-chat"}],` +
			`"media":{"serviceKinds":["image"],"imageConfig":{"baseUrl":"https://x.example/image"}}}`)}, "data")
	if err != nil {
		t.Fatal(err)
	}
	ref, ok := reg.Media("gemini-nano-banana-3", KindImage)
	if !ok || ref.Provider != "ag" || ref.Kind != KindImage {
		t.Fatalf("image media ref: %+v %v", ref, ok)
	}
	if m, ok := reg.Model("ag", "gemini-nano-banana-3"); !ok || m.Kind != "" {
		t.Fatalf("the chat row was lost or retyped: %+v %v", m, ok)
	}
	if _, ok := reg.Media("gemini-chat", KindImage); ok {
		t.Fatal("a chat model without imageGen was indexed for images")
	}
}

func TestTheLoaderRefusesMalformedMediaAddressesAndMessages(t *testing.T) {
	tts := func(extra string) string {
		return `{"id":"p","category":"apikey","display":{"name":"P"},"media":{"serviceKinds":["tts"],` +
			`"ttsConfig":{"baseUrl":"https://x.example/speak","authType":"apikey","authHeader":"token"` + extra + `}}}`
	}
	image := func(message string) string {
		return `{"id":"p","category":"apikey","display":{"name":"P"},"media":{"serviceKinds":["image"],` +
			`"imageConfig":{"baseUrl":"https://x.example/i","retiredMessage":"` + message + `"}}}`
	}
	for name, tc := range map[string]struct {
		body string
		ok   bool
	}{
		"a good aura address":            {tts(`,"auraUrl":"https://x.example/v1/speak"`), true},
		"an aura address that is no url": {tts(`,"auraUrl":"not a url"`), false},
		"a plain retired message":        {image("Retired on a date."), true},
		"a message with a newline":       {image(`bad\nmessage`), false},
		"a message past 512 bytes":       {image(strings.Repeat("x", 513)), false},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(fstest.MapFS{"data/p.json": mapFile(tc.body)}, "data")
			if tc.ok && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestTheLoaderChecksOutputDimensions(t *testing.T) {
	model := func(dims string) string {
		return `{"id":"p","category":"apikey","transport":{"baseUrl":"https://x.example/v1"},` +
			`"models":[{"id":"m","kind":"embedding","outputDimensions":[` + dims + `]}]}`
	}
	for name, tc := range map[string]struct {
		dims string
		ok   bool
	}{
		"the shipped sizes": {"256,512,1024,2048", true},
		"one size":          {"1024", true},
		"zero":              {"0", false},
		"negative":          {"-1", false},
		"a fraction":        {"1.5", false},
		"a string":          {`"1024"`, false},
		"past the ceiling":  {"1048577", false},
		"too many sizes":    {strings.TrimSuffix(strings.Repeat("8,", 65), ","), false},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(fstest.MapFS{"data/p.json": mapFile(model(tc.dims))}, "data")
			if tc.ok && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestTheResponsesThinkingFormatIsAKnownTransportFormat(t *testing.T) {
	entry := func(format string) string {
		return `{"id":"p","category":"apikey","transport":{"baseUrl":"https://x.example/v1","thinkingFormat":"` + format + `"},"models":[]}`
	}
	if _, err := Load(fstest.MapFS{"data/p.json": mapFile(entry("openai-responses"))}, "data"); err != nil {
		t.Fatalf("openai-responses was refused: %v", err)
	}
	if _, err := Load(fstest.MapFS{"data/p.json": mapFile(entry("made-up"))}, "data"); err == nil {
		t.Fatal("an unknown thinking format loaded")
	}
}

func TestTheDefaultDimensionIsOneOfTheOfferedSizes(t *testing.T) {
	model := func(def, sizes string) string {
		return `{"id":"p","category":"apikey","transport":{"baseUrl":"https://x.example/v1"},` +
			`"models":[{"id":"m","kind":"embedding","dimensions":` + def + `,"outputDimensions":[` + sizes + `]}]}`
	}
	for name, tc := range map[string]struct {
		def, sizes string
		ok         bool
	}{
		"default among sizes": {"1024", "256,1024", true},
		"default missing":     {"1000", "256,1024", false},
		"no default":          {"0", "256,1024", true},
		"duplicate size":      {"256", "256,256", false},
		"unsorted sizes":      {"256", "1024,256", false},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(fstest.MapFS{"data/p.json": mapFile(model(tc.def, tc.sizes))}, "data")
			if tc.ok && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("accepted")
			}
		})
	}
}
