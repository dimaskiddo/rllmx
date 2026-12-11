package media_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/media"
	"github.com/dimaskiddo/rllmx/internal/llm/media/mux"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/store/analytics"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
	"github.com/dimaskiddo/rllmx/tests/usage"
)

type rig struct {
	p      *media.Pipeline
	sink   *usage.Sink
	server *httptest.Server
}

func newRig(t *testing.T, entry string) *rig {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/embeddings":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":3,"total_tokens":3}}`))
		case "/v1/images/generations":
			_, _ = w.Write([]byte(`{"created":1,"data":[{"b64_json":"iVBORw0KGgo="}]}`))
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	entry = strings.ReplaceAll(entry, "@", srv.URL)
	reg, err := upstream.Load(fstest.MapFS{"data/openai.json": {Data: []byte(entry)}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	if _, err := st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "openai", AuthType: "apikey", Name: "k", Fields: map[string]string{"apiKey": `"KEY"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	sink := &usage.Sink{}
	p := media.New(media.Deps{
		Registry: reg,
		Adapters: mux.New(mux.Options{}),
		Client:   media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings(), Now: time.Now}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, func() time.Time { return time.Unix(1_700_000_000, 0) }),
		Usage:    sink,
		Now:      func() time.Time { return time.Unix(1_700_000_000, 0) },
	})
	return &rig{p: p, sink: sink, server: srv}
}

// last is the row the call left behind.
func (r *rig) last(t *testing.T) analytics.Record {
	t.Helper()
	all := r.sink.All()
	if len(all) != 1 {
		t.Fatalf("%d usage rows", len(all))
	}
	return all[0]
}

const mediaEntry = `{"id":"openai","category":"apikey","display":{"name":"M"},
"auth":{"scheme":"bearer","header":"Authorization"},
"media":{"serviceKinds":["embedding","image"],
  "embeddingConfig":{"baseUrl":"@/v1/embeddings","authType":"apikey","authHeader":"bearer","models":[{"id":"text-embedding-3-small","name":"Small"}]},
  "imageConfig":{"baseUrl":"@/v1/images/generations","authType":"apikey","authHeader":"bearer","models":[{"id":"gpt-image-1","name":"Image"}]}}}`

func TestEmbeddingsEndToEnd(t *testing.T) {
	r := newRig(t, mediaEntry)
	out := r.p.Embeddings(context.Background(), media.Input{
		Path: "/v1/embeddings", Body: []byte(`{"model":"text-embedding-3-small","input":"hi"}`),
	})
	if out.Status != 200 || gjson.GetBytes(out.Body, "data.0.embedding.0").Float() != 0.1 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	row := r.last(t)
	if row.Endpoint != "/v1/embeddings" || row.PromptTokens != 3 || row.CompletionTokens != 0 || row.Status != 200 {
		t.Fatalf("%+v", row)
	}
}

func TestImagesEndToEnd(t *testing.T) {
	r := newRig(t, mediaEntry)
	out := r.p.Images(context.Background(), media.Input{
		Path: "/v1/images/generations", Body: []byte(`{"model":"gpt-image-1","prompt":"a cat"}`),
	})
	if out.Status != 200 || gjson.GetBytes(out.Body, "data.0.b64_json").String() != "iVBORw0KGgo=" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(t); row.Endpoint != "/v1/images/generations" || row.Status != 200 {
		t.Fatalf("%+v", row)
	}
}

func TestAnImageModelOnTheEmbeddingsEndpointIsNotFound(t *testing.T) {
	r := newRig(t, mediaEntry)
	out := r.p.Embeddings(context.Background(), media.Input{
		Path: "/v1/embeddings", Body: []byte(`{"model":"gpt-image-1","input":"hi"}`),
	})
	if out.Status != http.StatusNotFound {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(t); row.Status != http.StatusNotFound || row.ErrorClass != "not_found" {
		t.Fatalf("%+v", row)
	}
}

func TestAMissingInputIsRefusedBeforeAnyCall(t *testing.T) {
	r := newRig(t, mediaEntry)
	out := r.p.Embeddings(context.Background(), media.Input{
		Path: "/v1/embeddings", Body: []byte(`{"model":"text-embedding-3-small"}`),
	})
	if out.Status != http.StatusBadRequest {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestABinaryImageAnswerCarriesItsBytes(t *testing.T) {
	r := newRig(t, mediaEntry)
	out := r.p.Images(context.Background(), media.Input{
		Path: "/v1/images/generations?response_format=binary", Binary: true,
		Body: []byte(`{"model":"gpt-image-1","prompt":"a cat"}`),
	})
	if out.Status != 200 || out.Header["Content-Type"] != "image/png" || !strings.HasPrefix(string(out.Body), "\x89PNG") {
		t.Fatalf("%d %v %.10q", out.Status, out.Header, out.Body)
	}
}

func TestImageBoundsAreRefusedBeforeACall(t *testing.T) {
	r := newRig(t, mediaEntry)
	for name, body := range map[string]string{
		"too many": `{"model":"gpt-image-1","prompt":"x","n":99}`,
		"a size":   `{"model":"gpt-image-1","prompt":"x","size":"lots"}`,
		"no n":     `{"model":"gpt-image-1","prompt":"x","n":"two"}`,
	} {
		if out := r.p.Images(context.Background(), media.Input{Path: "/v1/images/generations", Body: []byte(body)}); out.Status != http.StatusBadRequest {
			t.Errorf("%s: %d", name, out.Status)
		}
	}
}

func TestEmbeddingInputIsBounded(t *testing.T) {
	r := newRig(t, mediaEntry)
	big := strings.Repeat("a", 33<<10)
	if out := r.p.Embeddings(context.Background(), media.Input{Path: "/v1/embeddings", Body: []byte(`{"model":"text-embedding-3-small","input":"` + big + `"}`)}); out.Status != http.StatusBadRequest {
		t.Fatalf("oversized input: %d", out.Status)
	}
	list := `{"model":"text-embedding-3-small","input":[` + strings.Repeat(`"a",`, 2048) + `"a"]}`
	if out := r.p.Embeddings(context.Background(), media.Input{Path: "/v1/embeddings", Body: []byte(list)}); out.Status != http.StatusBadRequest {
		t.Fatalf("too many inputs: %d", out.Status)
	}
}

func TestANoAuthServiceRunsWithoutAConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"object":"list","data":[{"embedding":[0.5]}]}`))
	}))
	defer srv.Close()
	entry := strings.ReplaceAll(noAuthEntry, "@", srv.URL)
	reg, err := upstream.Load(fstest.MapFS{"data/jina-ai.json": {Data: []byte(entry)}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	sink := &usage.Sink{}
	p := media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil),
		Usage:    sink, Now: time.Now,
	})
	out := p.Embeddings(context.Background(), media.Input{Path: "/v1/embeddings", Body: []byte(`{"model":"local-embed","input":"hi"}`)})
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := sink.All(); len(row) != 1 || row[0].Status != 200 {
		t.Fatalf("%+v", row)
	}
}

const noAuthEntry = `{"id":"jina-ai","category":"free","display":{"name":"Local"},
"media":{"serviceKinds":["embedding"],"noAuth":true,"embeddingConfig":{"baseUrl":"@/v1/embeddings","authType":"none","models":[{"id":"local-embed"}]}}}`

// nodeStore is a Nodes dep with one endpoint.
type nodeStore struct{ base string }

func (n nodeStore) List(context.Context, string) ([]repository.Node, error) {
	return []repository.Node{{ID: "custom-embedding-abc", Type: upstream.NodeTypeEmbedding, Data: `{"prefix":"my-embed","baseUrl":"` + n.base + `"}`}}, nil
}

func TestAnEmbeddingNodeIsServed(t *testing.T) {
	var ua atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua.Store(r.Header.Get("User-Agent"))
		if r.URL.Path != "/v1/embeddings" {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write([]byte(`{"object":"list","data":[{"embedding":[0.5]}]}`))
	}))
	defer srv.Close()
	reg, err := upstream.Load(fstest.MapFS{"data/openai.json": {Data: []byte(strings.ReplaceAll(mediaEntry, "@", srv.URL))}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	if _, err := st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "custom-embedding-abc", AuthType: "apikey", Name: "node", Fields: map[string]string{"apiKey": `"NODEKEY"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	p := media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil),
		Nodes:    nodeStore{base: srv.URL + "/v1"}, Usage: &usage.Sink{}, Now: time.Now,
	})
	out := p.Embeddings(context.Background(), media.Input{
		Path: "/v1/embeddings", Body: []byte(`{"model":"my-embed/some-model","input":"hi"}`),
	})
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got, _ := ua.Load().(string); got != network.EdgeUserAgent() {
		t.Fatalf("the node call carried %q", got)
	}
}

func TestARefusedKeyIsAnsweredAndRecorded(t *testing.T) {
	var ua atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua.Store(r.Header.Get("User-Agent"))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	entry := strings.ReplaceAll(mediaEntry, "@", srv.URL)
	reg, err := upstream.Load(fstest.MapFS{"data/openai.json": {Data: []byte(entry)}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	if _, err := st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "openai", AuthType: "apikey", Name: "k", Fields: map[string]string{"apiKey": `"KEY"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	sink := &usage.Sink{}
	p := media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil),
		Usage:    sink, Now: time.Now,
	})
	out := p.Embeddings(context.Background(), media.Input{Path: "/v1/embeddings", Body: []byte(`{"model":"text-embedding-3-small","input":"hi"}`)})
	// A refused credential is the router's problem: the client keeps its good key.
	if out.Status != http.StatusBadGateway {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := sink.All(); len(row) != 1 || row[0].Status != http.StatusBadGateway || row[0].ErrorClass != "auth" {
		t.Fatalf("%+v", row)
	}
	if got, _ := ua.Load().(string); got != network.EdgeUserAgent() {
		t.Fatalf("the provider call carried %q", got)
	}
}

func TestARefusalFallsBackToTheNextAccount(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") == "Bearer FIRST" {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"object":"list","data":[{"embedding":[0.1]}],"usage":{"prompt_tokens":1,"total_tokens":1}}`))
	}))
	defer srv.Close()
	entry := strings.ReplaceAll(mediaEntry, "@", srv.URL)
	reg, err := upstream.Load(fstest.MapFS{"data/openai.json": {Data: []byte(entry)}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	for _, k := range []string{"FIRST", "SECOND"} {
		if _, err := st.Connections().Create(context.Background(), repository.ConnInput{
			Provider: "openai", AuthType: "apikey", Name: k, Fields: map[string]string{"apiKey": `"` + k + `"`},
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	p := media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil),
		Usage:    &usage.Sink{}, Now: time.Now,
	})
	out := p.Embeddings(context.Background(), media.Input{Path: "/v1/embeddings", Body: []byte(`{"model":"text-embedding-3-small","input":"hi"}`)})
	if out.Status != 200 || calls != 2 {
		t.Fatalf("%d calls=%d %s", out.Status, calls, out.Body)
	}
}

// usageRig answers an image with the usage object the body names; the model is the
// one the shipped Codex adapter would answer, so the real handoff is exercised.
func usageImagePipeline(t *testing.T, answer string) *media.Pipeline {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	entry := `{"id":"openai","category":"apikey","display":{"name":"M"},"auth":{"scheme":"bearer","header":"Authorization"},
"media":{"serviceKinds":["image"],"imageConfig":{"baseUrl":"` + srv.URL + `/v1/images/generations","authType":"apikey","authHeader":"bearer","models":[{"id":"gpt-image-1","name":"Image"}]}}}`
	reg, err := upstream.Load(fstest.MapFS{"data/openai.json": {Data: []byte(entry)}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	if _, err := st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "openai", AuthType: "apikey", Name: "k", Fields: map[string]string{"apiKey": `"KEY"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	return media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil), Usage: &usage.Sink{}, Now: time.Now,
	})
}

const pngB64 = "iVBORw0KGgpEQVRB"

func TestABinaryImageCarriesTheUsageTheJSONAnswerCarried(t *testing.T) {
	p := usageImagePipeline(t, `{"created":1,"data":[{"b64_json":"`+pngB64+`"}],"usage":{"prompt_tokens":11,"completion_tokens":22,"total_tokens":33}}`)
	out := p.Images(context.Background(), media.Input{Path: "/v1/images/generations?response_format=binary", Binary: true,
		Body: []byte(`{"model":"gpt-image-1","prompt":"a cat"}`)})
	if out.Status != 200 || out.Header["Content-Type"] != "image/png" {
		t.Fatalf("%d %v", out.Status, out.Header)
	}
	for name, want := range map[string]string{"X-Usage-Prompt-Tokens": "11", "X-Usage-Completion-Tokens": "22", "X-Usage-Total-Tokens": "33"} {
		if out.Header[name] != want {
			t.Errorf("%s = %q, want %q: %v", name, out.Header[name], want, out.Header)
		}
	}
	// The handler copies every key over the CORS middleware's list with Set, so a
	// key written here would replace the names a browser may read.
	if v, ok := out.Header["Access-Control-Expose-Headers"]; ok {
		t.Errorf("the pipeline wrote the expose list, which would replace the middleware's: %q", v)
	}
}

func TestATotalIsTheSumWhenTheProviderGaveNone(t *testing.T) {
	p := usageImagePipeline(t, `{"created":1,"data":[{"b64_json":"`+pngB64+`"}],"usage":{"input_tokens":4,"output_tokens":5}}`)
	out := p.Images(context.Background(), media.Input{Binary: true, Body: []byte(`{"model":"gpt-image-1","prompt":"a cat"}`)})
	if out.Header["X-Usage-Prompt-Tokens"] != "4" || out.Header["X-Usage-Completion-Tokens"] != "5" || out.Header["X-Usage-Total-Tokens"] != "9" {
		t.Fatalf("%v", out.Header)
	}
}

func TestNoUsageMeansNoUsageHeaders(t *testing.T) {
	p := usageImagePipeline(t, `{"created":1,"data":[{"b64_json":"`+pngB64+`"}]}`)
	out := p.Images(context.Background(), media.Input{Binary: true, Body: []byte(`{"model":"gpt-image-1","prompt":"a cat"}`)})
	if out.Status != 200 {
		t.Fatalf("%d", out.Status)
	}
	for k := range out.Header {
		if strings.HasPrefix(k, "X-Usage-") || k == "Access-Control-Expose-Headers" {
			t.Errorf("%s was written with no usage to report", k)
		}
	}
}

func TestAJSONImageAnswerKeepsItsUsageInTheBodyAndAddsNoHeaders(t *testing.T) {
	p := usageImagePipeline(t, `{"created":1,"data":[{"b64_json":"`+pngB64+`"}],"usage":{"input_tokens":4,"output_tokens":5}}`)
	out := p.Images(context.Background(), media.Input{Body: []byte(`{"model":"gpt-image-1","prompt":"a cat"}`)})
	if gjson.GetBytes(out.Body, "usage.output_tokens").Int() != 5 {
		t.Fatalf("%s", out.Body)
	}
	for k := range out.Header {
		if strings.HasPrefix(k, "X-Usage-") {
			t.Errorf("%s on a JSON answer", k)
		}
	}
}

// usageHeaders is the one place a header is written from a count, so it does not
// lean on the adapter having cleaned the body first.
func TestUsageHeadersAreWrittenOnlyFromWholeNonNegativeCounts(t *testing.T) {
	for name, body := range map[string]string{
		"none":       `{"data":[]}`,
		"no usage":   `{"usage":{}}`,
		"one count":  `{"usage":{"input_tokens":3}}`,
		"a negative": `{"usage":{"input_tokens":-1,"output_tokens":2}}`,
		"a fraction": `{"usage":{"input_tokens":1.5,"output_tokens":2}}`,
		"text":       `{"usage":{"input_tokens":"1","output_tokens":"2"}}`,
		"a bad out":  `{"usage":{"input_tokens":1,"output_tokens":-2}}`,
		"a null":     `{"usage":null}`,
		"not json":   `not json`,
	} {
		if h := media.UsageHeaders([]byte(body)); h != nil {
			t.Errorf("%s: %v", name, h)
		}
	}
	// Two counts that cannot be added without wrapping are no usage.
	if h := media.UsageHeaders([]byte(`{"usage":{"input_tokens":9223372036854775807,"output_tokens":9223372036854775807}}`)); h != nil {
		t.Errorf("a wrapped sum was written: %v", h)
	}
	h := media.UsageHeaders([]byte(`{"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":-9}}`))
	if h["X-Usage-Total-Tokens"] != "7" {
		t.Errorf("a bad total is replaced by the sum: %v", h)
	}
	h = media.UsageHeaders([]byte(`{"usage":{"input_tokens":1,"prompt_tokens":10,"output_tokens":2,"completion_tokens":20}}`))
	if h["X-Usage-Prompt-Tokens"] != "1" || h["X-Usage-Completion-Tokens"] != "2" {
		t.Errorf("the Responses spelling wins: %v", h)
	}
	h = media.UsageHeaders([]byte(`{"usage":{"prompt_tokens":10,"completion_tokens":20}}`))
	if h["X-Usage-Prompt-Tokens"] != "10" || h["X-Usage-Total-Tokens"] != "30" {
		t.Errorf("the chat spelling is read too: %v", h)
	}
}

// The pipeline hands an adapter the model's mapped path as its wire id, so an
// adapter that keys its own table by the model the client named must be given
// that name as well: this goes through the real resolution.
func TestAHuggingFaceImageIsSentToTheMappedPathOfTheModelTheClientNamed(t *testing.T) {
	var path, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"images":[{"url":"data:image/png;base64,` + pngB64 + `"}]}`))
	}))
	t.Cleanup(srv.Close)
	entry := `{"id":"huggingface","alias":"hf","category":"apikey","display":{"name":"H"},"auth":{"scheme":"bearer","header":"Authorization"},
"media":{"serviceKinds":["image"],"imageConfig":{"baseUrl":"` + srv.URL + `","authType":"apikey","authHeader":"bearer",
"models":[{"id":"black-forest-labs/FLUX.1-schnell","name":"S"},{"id":"black-forest-labs/FLUX.1-Kontext-dev","name":"K"}],
"modelMap":{"black-forest-labs/FLUX.1-schnell":"fal-ai/fal-ai/flux/schnell","black-forest-labs/FLUX.1-Kontext-dev":{"path":"fal-ai/fal-ai/flux-kontext/dev","task":"image-to-image","imageField":"image_url"}}}}}`
	reg, err := upstream.Load(fstest.MapFS{"data/huggingface.json": {Data: []byte(entry)}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	if _, err := st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "huggingface", AuthType: "apikey", Name: "k", Fields: map[string]string{"apiKey": `"KEY"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	allow, _ := network.ParseAllow("127.0.0.1")
	p := media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil), Usage: &usage.Sink{}, Now: time.Now,
		Network: network.Options{Allow: allow},
	})
	out := p.Images(context.Background(), media.Input{Path: "/v1/images/generations", Body: []byte(`{"model":"huggingface/black-forest-labs/FLUX.1-schnell","prompt":"a cat"}`)})
	if out.Status != 200 || path != "/fal-ai/fal-ai/flux/schnell" {
		t.Fatalf("%d %s: the call went to %q", out.Status, out.Body, path)
	}
	// An edit model is read from the map entry the client's name selects.
	out = p.Images(context.Background(), media.Input{Path: "/v1/images/edits", Body: []byte(`{"model":"huggingface/black-forest-labs/FLUX.1-Kontext-dev","prompt":"p","image":"data:image/png;base64,` + pngB64 + `"}`)})
	if out.Status != 200 || path != "/fal-ai/fal-ai/flux-kontext/dev" || !gjson.Get(body, "image_url").Exists() || gjson.Get(body, "image_urls").Exists() {
		t.Fatalf("%d %s: %q %s", out.Status, out.Body, path, body)
	}
}
