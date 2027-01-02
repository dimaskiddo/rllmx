package media_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/media"
	"github.com/dimaskiddo/rllmx/internal/llm/media/mux"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
	"github.com/dimaskiddo/rllmx/tests/usage"
)

type seen struct {
	path, query, auth, body string
}

// shippedMedia serves one shipped provider from a local server: point moves the
// provider's address onto the server, and the answer is whatever the test sends.
func shippedMedia(t *testing.T, provider string, point func(*upstream.Media, string), answer func(http.ResponseWriter)) (*media.Pipeline, *usage.Sink, *seen) {
	t.Helper()
	got := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		*got = seen{path: r.URL.Path, query: r.URL.RawQuery, auth: r.Header.Get("Authorization"), body: string(raw)}
		answer(w)
	}))
	t.Cleanup(srv.Close)
	reg, err := upstream.Default()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := reg.ByID(provider)
	if !ok || entry.Media == nil {
		t.Fatalf("%s declares no media", provider)
	}
	point(entry.Media, srv.URL)
	st := store.Migrated(t)
	if _, err := st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: provider, AuthType: "apikey", Name: "key", Fields: map[string]string{"apiKey": `"VENDORKEY"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	sink := &usage.Sink{}
	return media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil), Usage: sink, Now: time.Now,
	}), sink, got
}

func TestDeepgramSpeechGoesToTheAddressOfItsVoiceFamily(t *testing.T) {
	for name, tc := range map[string]struct{ model, path string }{
		"flux": {"deepgram/flux-sienna-en", "/v2/speak"},
		"aura": {"deepgram/aura-2-thalia-en", "/v1/speak"},
	} {
		t.Run(name, func(t *testing.T) {
			p, _, got := shippedMedia(t, "deepgram", func(m *upstream.Media, base string) {
				m.TTS.BaseURL, m.TTS.AuraURL = base+"/v2/speak", base+"/v1/speak"
			}, func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "audio/mpeg")
				_, _ = w.Write([]byte(strings.Repeat("a", 200)))
			})
			out := p.Speech(context.Background(), media.Input{Path: "/v1/audio/speech", Body: []byte(`{"model":"` + tc.model + `","input":"hello"}`)})
			if out.Status != http.StatusOK || out.Header["Content-Type"] != "audio/mpeg" {
				t.Fatalf("%d %v %s", out.Status, out.Header, out.Body)
			}
			if got.path != tc.path || got.auth != "Token VENDORKEY" || gjson.Get(got.body, "text").String() != "hello" {
				t.Fatalf("upstream saw %+v", got)
			}
			if !strings.Contains(got.query, "model="+strings.TrimPrefix(tc.model, "deepgram/")) {
				t.Fatalf("query %q", got.query)
			}
		})
	}
}

func TestDeepgramRefusesALongFluxTextBeforeAnyCall(t *testing.T) {
	p, _, got := shippedMedia(t, "deepgram", func(m *upstream.Media, base string) {
		m.TTS.BaseURL, m.TTS.AuraURL = base+"/v2/speak", base+"/v1/speak"
	}, func(w http.ResponseWriter) { w.WriteHeader(http.StatusTeapot) })
	out := p.Speech(context.Background(), media.Input{
		Path: "/v1/audio/speech", Body: []byte(`{"model":"deepgram/flux-sienna-en","input":"` + strings.Repeat("a", 2001) + `"}`),
	})
	if out.Status != http.StatusBadRequest || got.path != "" {
		t.Fatalf("%d, upstream saw %+v", out.Status, got)
	}
}

func TestVoyageEmbeddingsCarryTheDimensionAndCountTheirTokens(t *testing.T) {
	p, sink, got := shippedMedia(t, "voyage-ai", func(m *upstream.Media, base string) {
		m.Embedding.BaseURL = base + "/v1/embeddings"
	}, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"usage":{"total_tokens":7}}`))
	})
	out := p.Embeddings(context.Background(), media.Input{
		Path: "/v1/embeddings", Body: []byte(`{"model":"voyage-4-large","input":"hi","dimensions":512,"input_type":"query"}`),
	})
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got.path != "/v1/embeddings" || got.auth != "Bearer VENDORKEY" ||
		gjson.Get(got.body, "output_dimension").Int() != 512 || gjson.Get(got.body, "input_type").String() != "query" ||
		gjson.Get(got.body, "dimensions").Exists() {
		t.Fatalf("upstream saw %+v", got)
	}
	rows := sink.All()
	if len(rows) != 1 || rows[0].PromptTokens != 7 || rows[0].CompletionTokens != 0 {
		t.Fatalf("usage rows %+v", rows)
	}
}

func TestVoyageRefusesASizeTheModelDoesNotOffer(t *testing.T) {
	p, _, got := shippedMedia(t, "voyage-ai", func(m *upstream.Media, base string) {
		m.Embedding.BaseURL = base + "/v1/embeddings"
	}, func(w http.ResponseWriter) { w.WriteHeader(http.StatusTeapot) })
	out := p.Embeddings(context.Background(), media.Input{
		Path: "/v1/embeddings", Body: []byte(`{"model":"voyage-4-large","input":"hi","dimensions":300}`),
	})
	if out.Status != http.StatusBadRequest || got.path != "" {
		t.Fatalf("%d, upstream saw %+v", out.Status, got)
	}
}
