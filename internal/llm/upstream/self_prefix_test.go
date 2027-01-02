package upstream

import (
	"cmp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const acmeEntry = `{"id":"acme","category":"apikey","transport":{"baseUrl":"https://acme.example/v1/chat/completions"},"models":[{"id":"acme/turbo"},{"id":"plain"}]}`

func selfPrefixRegistry(t *testing.T) *Registry {
	t.Helper()
	reg, err := Load(fstest.MapFS{
		"data/nvidia.json": mapFile(
			`{"id":"nvidia","category":"apikey","selfPrefixed":true,"transport":{"baseUrl":"https://integrate.api.nvidia.com/v1/chat/completions"},` +
				`"models":[{"id":"nvidia/nemotron-3.5-lightning-30b-a3b"},{"id":"meta/llama-3.3-70b-instruct"}]}`),
		"data/acme.json": mapFile(acmeEntry),
	}, "data")
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestABareNameFindsTheRowTheCatalogListsUnderItsOwnPrefix(t *testing.T) {
	reg := selfPrefixRegistry(t)
	for _, tc := range []struct{ provider, model, wantID string }{
		{"nvidia", "nemotron-3.5-lightning-30b-a3b", "nvidia/nemotron-3.5-lightning-30b-a3b"},
		{"nvidia", "nvidia/nemotron-3.5-lightning-30b-a3b", "nvidia/nemotron-3.5-lightning-30b-a3b"},
		{"nvidia", "meta/llama-3.3-70b-instruct", "meta/llama-3.3-70b-instruct"},
		{"acme", "turbo", "acme/turbo"},
		{"acme", "plain", "plain"},
	} {
		m, ok := reg.Model(tc.provider, tc.model)
		if !ok || m.ID != tc.wantID {
			t.Errorf("Model(%s, %s) = %q %v, want %q", tc.provider, tc.model, m.ID, ok, tc.wantID)
		}
	}
	if _, ok := reg.Model("nvidia", "no-such-model"); ok {
		t.Error("an unlisted model resolved to a row")
	}
}

func TestTheWireNameOfAnNvidiaModelKeepsItsOwnPrefix(t *testing.T) {
	reg := selfPrefixRegistry(t)
	for _, tc := range []struct{ name, provider, model, want string }{
		{"listed bare name", "nvidia", "nemotron-3.5-lightning-30b-a3b", "nvidia/nemotron-3.5-lightning-30b-a3b"},
		{"already prefixed", "nvidia", "nvidia/nemotron-3.5-lightning-30b-a3b", "nvidia/nemotron-3.5-lightning-30b-a3b"},
		{"vendor prefixed", "nvidia", "meta/llama-3.3-70b-instruct", "meta/llama-3.3-70b-instruct"},
		{"unlisted bare name", "nvidia", "new-model", "nvidia/new-model"},
		{"another provider's bare name", "acme", "plain", "plain"},
		{"another provider's unlisted name", "acme", "new-model", "new-model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reg.WireModel(tc.provider, tc.model); got != tc.want {
				t.Fatalf("WireModel(%s, %s) = %q, want %q", tc.provider, tc.model, got, tc.want)
			}
		})
	}
}

func TestTheShippedNvidiaModelsAreReachedByTheirBareNames(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if got := reg.WireModel("nvidia", "nemotron-3.5-lightning-30b-a3b"); got != "nvidia/nemotron-3.5-lightning-30b-a3b" {
		t.Fatalf("wire model %q", got)
	}
	if got := reg.WireModel("nvidia", "meta/llama-3.3-70b-instruct"); got != "meta/llama-3.3-70b-instruct" {
		t.Fatalf("vendor-prefixed wire model %q", got)
	}
}

func TestCapabilitiesAnswerAnNvidiaModelUnderEitherName(t *testing.T) {
	c := caps(t)
	for _, model := range []string{"nemotron-3.5-bolt-e4b", "nvidia/nemotron-3.5-bolt-e4b"} {
		got := c.For("nvidia", model)
		if !got.Tools || got.ContextWindow != 128000 || got.MaxOutput != 8192 {
			t.Errorf("%s: %+v", model, got)
		}
	}
}

func TestACapabilityRowKeyedByTheSelfPrefixedIDIsFoundFromTheBareName(t *testing.T) {
	reg := selfPrefixRegistry(t)
	c, err := NewCapabilities(
		[]byte(`{"providers":{"nvidia":{"nvidia/nemotron-3.5-lightning-30b-a3b":{"contextWindow":77}}},"patterns":[]}`),
		[]byte(thinkingJSON), []byte(visionJSON), []byte(`{"rules":[]}`), reg)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.For("nvidia", "nemotron-3.5-lightning-30b-a3b").ContextWindow; got != 77 {
		t.Fatalf("context window %d, want 77", got)
	}
	if got := c.For("acme", "nemotron-3.5-lightning-30b-a3b").ContextWindow; got == 77 {
		t.Fatal("another provider read the NVIDIA row")
	}
}

func TestEveryShippedSelfPrefixedRowIsSentUnderItsListedID(t *testing.T) {
	reg := shipped(t)
	for _, e := range reg.All() {
		for _, m := range e.Models {
			for _, prefix := range []string{e.ID, e.Alias} {
				bare, ok := strings.CutPrefix(m.ID, prefix+"/")
				if prefix == "" || !ok || slices.ContainsFunc(e.Models, func(o Model) bool { return o.ID == bare }) {
					continue
				}
				if got, want := reg.WireModel(e.ID, bare), cmp.Or(m.UpstreamID, m.ID); got != want {
					t.Errorf("%s/%s: wire %q, want %q", e.ID, bare, got, want)
				}
			}
		}
	}
}

func TestAProviderFlaggedSelfPrefixedSendsAnUnlistedBareNameUnderItsOwnPrefix(t *testing.T) {
	reg, err := Load(fstest.MapFS{
		"data/acme.json": mapFile(strings.Replace(acmeEntry, `"category":"apikey",`, `"category":"apikey","selfPrefixed":true,`, 1)),
		"data/beta.json": mapFile(strings.Replace(acmeEntry, `"id":"acme"`, `"id":"beta"`, 1)),
	}, "data")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ provider, model, want string }{
		{"acme", "new-model", "acme/new-model"},
		{"acme", "vendor/other", "vendor/other"},
		{"beta", "new-model", "new-model"},
	} {
		if got := reg.WireModel(tc.provider, tc.model); got != tc.want {
			t.Errorf("WireModel(%s, %s) = %q, want %q", tc.provider, tc.model, got, tc.want)
		}
	}
}

func TestIsImageModelMatchesAnyCaseOfImage(t *testing.T) {
	for model, want := range map[string]bool{
		"gemini-3.1-flash-image": true, "Imagen-4": true, "gpt-image-1": true,
		"gemini-3-pro": false, "": false,
	} {
		if got := IsImageModel(model); got != want {
			t.Errorf("IsImageModel(%q) = %v, want %v", model, got, want)
		}
	}
}
