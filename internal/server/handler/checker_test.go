package handler

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/tests"
)

// canary is planted in every upstream answer, header and path so a test can
// prove none of it comes back.
const canary = "UPSTREAM-CANARY-7731"

func loopbackChecker(t *testing.T) *Checker {
	t.Helper()
	allow, err := network.ParseAllow("127.0.0.1,localhost")
	if err != nil {
		t.Fatal(err)
	}
	return NewChecker(allow)
}

// upstreamServer answers with status and a body that carries the canary, and
// counts and records what it was asked.
type upstreamServer struct {
	*httptest.Server
	hits    atomic.Int64
	lastKey atomic.Value
	paths   atomic.Value
}

func newUpstream(t *testing.T, status int, body string) *upstreamServer {
	t.Helper()
	u := &upstreamServer{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		u.lastKey.Store(r.Header.Get("Authorization") + "|" + r.Header.Get("x-api-key") + "|" + r.Header.Get("x-goog-api-key") + "|" + r.URL.RawQuery)
		u.paths.Store(r.Method + " " + r.URL.Path)
		w.Header().Set("X-Canary", canary)
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(u.Close)
	return u
}

func entryFor(base string, a *upstream.Auth) upstream.Entry {
	return upstream.Entry{ID: "p", Category: "apikey", Transport: upstream.Transport{BaseURL: base + "/v1/chat/completions"}, Auth: a}
}

func TestRegistryStatusTable(t *testing.T) {
	for _, c := range []struct {
		status int
		want   Outcome
	}{
		{200, OutcomeValid}, {204, OutcomeValid}, {401, OutcomeInvalidKey}, {403, OutcomeInvalidKey},
		{404, OutcomeNotFound}, {500, OutcomeProviderError}, {503, OutcomeProviderError},
		{400, OutcomeUnexpected}, {429, OutcomeUnexpected}, {418, OutcomeUnexpected}, {302, OutcomeUnexpected},
	} {
		srv := newUpstream(t, c.status, canary)
		got := loopbackChecker(t).CheckRegistry(context.Background(), entryFor(srv.URL, &upstream.Auth{Scheme: "bearer", Header: "Authorization"}), "sk-typed")
		if got.Outcome != c.want {
			t.Errorf("status %d: outcome %d, want %d", c.status, got.Outcome, c.want)
		}
	}
}

func TestACustomBadKeySetReplacesTheDefault(t *testing.T) {
	srv := newUpstream(t, 400, "")
	a := &upstream.Auth{Scheme: "bearer", Header: "Authorization", BadKey: []int{400}}
	if got := loopbackChecker(t).CheckRegistry(context.Background(), entryFor(srv.URL, a), "k"); got.Outcome != OutcomeInvalidKey {
		t.Fatalf("outcome %d", got.Outcome)
	}
	srv2 := newUpstream(t, 401, "")
	if got := loopbackChecker(t).CheckRegistry(context.Background(), entryFor(srv2.URL, a), "k"); got.Outcome == OutcomeInvalidKey {
		t.Fatal("a listed set must replace 401/403, not add to them")
	}
}

func TestEachSchemePresentsTheKeyWhereTheDataSays(t *testing.T) {
	for name, tc := range map[string]struct {
		auth *upstream.Auth
		want string
	}{
		"bearer": {&upstream.Auth{Scheme: "bearer", Header: "Authorization"}, "Bearer sk-typed|||"},
		"raw":    {&upstream.Auth{Scheme: "raw", Header: "x-api-key"}, "|sk-typed||"},
		"query":  {&upstream.Auth{Scheme: "query", Header: "key"}, "|||key=sk-typed"},
	} {
		srv := newUpstream(t, 200, "")
		loopbackChecker(t).CheckRegistry(context.Background(), entryFor(srv.URL, tc.auth), "sk-typed")
		if got, _ := srv.lastKey.Load().(string); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestStaticHeadersAreSentWithTheProbe(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Get("anthropic-version") }))
	defer srv.Close()
	a := &upstream.Auth{Scheme: "raw", Header: "x-api-key", Headers: map[string]string{"anthropic-version": "2023-06-01"}}
	loopbackChecker(t).CheckRegistry(context.Background(), entryFor(srv.URL, a), "k")
	if got != "2023-06-01" {
		t.Fatalf("%q", got)
	}
}

func TestAnEmptyKeyMakesNoRequest(t *testing.T) {
	srv := newUpstream(t, 200, "")
	ck := loopbackChecker(t)
	for _, key := range []string{"", "   ", "\t"} {
		if got := ck.CheckRegistry(context.Background(), entryFor(srv.URL, &upstream.Auth{Scheme: "bearer", Header: "Authorization"}), key); got.Outcome != OutcomeInvalidKey {
			t.Errorf("registry %q: %d", key, got.Outcome)
		}
		if got := ck.CheckNode(context.Background(), Node{Type: upstream.NodeTypeOpenAI, BaseURL: srv.URL}, key, "", false); got.Outcome != OutcomeInvalidKey {
			t.Errorf("node %q: %d", key, got.Outcome)
		}
	}
	if srv.hits.Load() != 0 {
		t.Fatalf("an empty key made %d requests", srv.hits.Load())
	}
}

func TestAProviderWithoutAnAuthBlockIsNotSupportedAndMakesNoRequest(t *testing.T) {
	srv := newUpstream(t, 200, "")
	got := loopbackChecker(t).CheckRegistry(context.Background(), entryFor(srv.URL, nil), "k")
	if got.Outcome != OutcomeUnsupported || srv.hits.Load() != 0 {
		t.Fatalf("outcome %d, hits %d", got.Outcome, srv.hits.Load())
	}
}

func TestNothingFromTheUpstreamIsEverReturned(t *testing.T) {
	for _, status := range []int{200, 401, 404, 500, 400} {
		srv := newUpstream(t, status, `{"error":"`+canary+`","key":"`+canary+`"}`)
		got := loopbackChecker(t).CheckRegistry(context.Background(), entryFor(srv.URL, &upstream.Auth{Scheme: "bearer", Header: "Authorization"}), "k")
		raw, _ := json.Marshal(got)
		text := string(raw) + got.Outcome.Message()
		for _, leak := range []string{canary, srv.URL, "127.0.0.1", fmt.Sprint(status)} {
			if got.Outcome != OutcomeValid && strings.Contains(got.Outcome.Message(), leak) {
				t.Errorf("status %d: the message %q carries %q", status, text, leak)
			}
		}
	}
}

func TestEveryOutcomeHasOneFixedMessage(t *testing.T) {
	seen := map[string]Outcome{}
	for o := OutcomeInvalidKey; o <= OutcomeNoToken; o++ {
		m := o.Message()
		if m == "" {
			t.Errorf("outcome %d has no message", o)
		}
		if prev, dup := seen[m]; dup {
			t.Errorf("outcomes %d and %d share %q", prev, o, m)
		}
		seen[m] = o
	}
	if OutcomeValid.Message() != "" {
		t.Error("a valid outcome has a message")
	}
}

func TestARedirectToAnotherAddressIsRefusedAndTheKeyIsNeverForwarded(t *testing.T) {
	second := newUpstream(t, 200, "")
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, second.URL+"/models", http.StatusFound)
	}))
	defer first.Close()
	got := loopbackChecker(t).CheckRegistry(context.Background(), entryFor(first.URL, &upstream.Auth{Scheme: "bearer", Header: "Authorization"}), "sk-typed")
	if got.Outcome != OutcomeRedirected {
		t.Fatalf("outcome %d", got.Outcome)
	}
	if second.hits.Load() != 0 {
		t.Fatalf("the redirect target received %d requests, key %q", second.hits.Load(), second.lastKey.Load())
	}
}

func TestARedirectWithinTheSameOriginIsFollowed(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/v1/models2", http.StatusFound) })
	mux.HandleFunc("/v1/models2", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	a := &upstream.Auth{Scheme: "bearer", Header: "Authorization"}
	if got := loopbackChecker(t).CheckRegistry(context.Background(), entryFor(srv.URL, a), "k"); got.Outcome != OutcomeValid {
		t.Fatalf("outcome %d", got.Outcome)
	}
}

func TestAnotherPortIsAnotherAddress(t *testing.T) {
	second := newUpstream(t, 200, "")
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(second.URL, "127.0.0.1", "localhost", 1)+"/models", http.StatusFound)
	}))
	defer first.Close()
	got := loopbackChecker(t).CheckRegistry(context.Background(), entryFor(first.URL, &upstream.Auth{Scheme: "raw", Header: "x-api-key"}), "sk-typed")
	if got.Outcome != OutcomeRedirected || second.hits.Load() != 0 {
		t.Fatalf("outcome %d, hits %d", got.Outcome, second.hits.Load())
	}
}

func TestALoopbackServerNeedsTheAllowList(t *testing.T) {
	srv := newUpstream(t, 200, "")
	got := NewChecker(nil).CheckRegistry(context.Background(), entryFor(srv.URL, &upstream.Auth{Scheme: "bearer", Header: "Authorization"}), "k")
	if got.Outcome != OutcomeBlocked || srv.hits.Load() != 0 {
		t.Fatalf("outcome %d, hits %d: the guard let a loopback address through", got.Outcome, srv.hits.Load())
	}
}

func TestABodyOverTheCapIsTooLarge(t *testing.T) {
	srv := newUpstream(t, 200, strings.Repeat("a", 1<<20+10))
	got := loopbackChecker(t).CheckRegistry(context.Background(), entryFor(srv.URL, &upstream.Auth{Scheme: "bearer", Header: "Authorization"}), "k")
	if got.Outcome != OutcomeTooLarge {
		t.Fatalf("outcome %d", got.Outcome)
	}
}

func TestASlowUpstreamTimesOut(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	ck := loopbackChecker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	got := ck.CheckRegistry(ctx, entryFor(srv.URL, &upstream.Auth{Scheme: "bearer", Header: "Authorization"}), "k")
	if got.Outcome != OutcomeTimedOut {
		t.Fatalf("outcome %d", got.Outcome)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("the check outlived its context")
	}
}

func TestACertificateThatIsNotTrustedIsReportedAsSuch(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer srv.Close()
	got := loopbackChecker(t).CheckRegistry(context.Background(), entryFor(srv.URL, &upstream.Auth{Scheme: "bearer", Header: "Authorization"}), "k")
	if got.Outcome != OutcomeCertificate {
		t.Fatalf("outcome %d", got.Outcome)
	}
}

func TestAnUnreachableHostCouldNotConnect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	base := srv.URL
	srv.Close()
	got := loopbackChecker(t).CheckRegistry(context.Background(), entryFor(base, &upstream.Auth{Scheme: "bearer", Header: "Authorization"}), "k")
	if got.Outcome != OutcomeNoConnect {
		t.Fatalf("outcome %d", got.Outcome)
	}
}

func TestOpenAINodeProbe(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case r.URL.Path == "/v1/models":
			w.WriteHeader(404)
		case r.URL.Path == "/v1/chat/completions" && r.Header.Get("Authorization") == "Bearer good":
			w.WriteHeader(200)
		default:
			w.WriteHeader(401)
		}
	}))
	defer srv.Close()
	ck := loopbackChecker(t)
	n := Node{Type: upstream.NodeTypeOpenAI, BaseURL: srv.URL + "/v1"}

	if got := ck.CheckNode(context.Background(), n, "good", "", false); got.Outcome != OutcomeNotFound {
		t.Errorf("no model: %d", got.Outcome)
	}
	calls = nil
	got := ck.CheckNode(context.Background(), n, "good", "m", false)
	if got.Outcome != OutcomeValid || got.Method != "chat" || len(calls) != 2 {
		t.Errorf("with a model: %+v %v", got, calls)
	}
	if got := ck.CheckNode(context.Background(), n, "bad", "m", false); got.Outcome != OutcomeInvalidKey {
		t.Errorf("bad key: %d", got.Outcome)
	}
}

func TestAnAuthFailureOnModelsStopsBeforeAnyChat(t *testing.T) {
	srv := newUpstream(t, 401, "")
	got := loopbackChecker(t).CheckNode(context.Background(), Node{Type: upstream.NodeTypeOpenAI, BaseURL: srv.URL}, "k", "m", false)
	if got.Outcome != OutcomeInvalidKey || srv.hits.Load() != 1 {
		t.Fatalf("outcome %d after %d requests", got.Outcome, srv.hits.Load())
	}
}

func TestAnthropicNodeProbe(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/models" {
			w.WriteHeader(404)
			return
		}
		if r.Header.Get("x-api-key") == "good" {
			w.WriteHeader(400) // a body problem still proves the key
			return
		}
		w.WriteHeader(401)
	}))
	defer srv.Close()
	ck := loopbackChecker(t)
	n := Node{Type: upstream.NodeTypeAnthropic, BaseURL: srv.URL}
	if got := ck.CheckNode(context.Background(), n, "good", "", false); got.Outcome != OutcomeNotFound {
		t.Errorf("unsaved key never sends a message: %d %v", got.Outcome, calls)
	}
	calls = nil
	if got := ck.CheckNode(context.Background(), n, "good", "", true); got.Outcome != OutcomeValid || got.Method != "messages" {
		t.Errorf("saved good key: %+v %v", got, calls)
	}
	if got := ck.CheckNode(context.Background(), n, "bad", "", true); got.Outcome != OutcomeInvalidKey {
		t.Errorf("saved bad key: %d", got.Outcome)
	}
}

func TestEmbeddingNodeProbeReportsDimensionsNotTheVector(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			w.WriteHeader(404)
			return
		}
		fmt.Fprint(w, `{"data":[{"embedding":[0.1,0.2,0.3,0.4]}]}`)
	}))
	defer srv.Close()
	got := loopbackChecker(t).CheckNode(context.Background(), Node{Type: upstream.NodeTypeEmbedding, BaseURL: srv.URL}, "k", "emb-1", false)
	if got.Outcome != OutcomeValid || got.Dimensions != 4 || got.Method != "embeddings" {
		t.Fatalf("%+v", got)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "0.1") {
		t.Fatalf("the vector reached the result: %s", raw)
	}
}

func TestNodeModelListShapesAndCaps(t *testing.T) {
	big := make([]map[string]string, 0, 700)
	for i := 0; i < 700; i++ {
		big = append(big, map[string]string{"id": fmt.Sprintf("m%d", i)})
	}
	bigJSON, _ := json.Marshal(map[string]any{"data": big})
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"data wrapper":   {`{"data":[{"id":"a"},{"id":"b","name":"B"}]}`, 2},
		"models wrapper": {`{"models":[{"id":"a"}]}`, 1},
		"results":        {`{"results":[{"id":"a"}]}`, 1},
		"bare array":     {`[{"id":"a"},{"id":"b"},{"id":"c"}]`, 3},
		"control in id":  {"{\"data\":[{\"id\":\"a\\u0085b\"},{\"id\":\"ok\"}]}", 1},
		"id too long":    {`{"data":[{"id":"` + strings.Repeat("x", 257) + `"},{"id":"ok"}]}`, 1},
		"no id":          {`{"data":[{"name":"x"},{"id":"ok"}]}`, 1},
		"capped at 500":  {string(bigJSON), 500},
	} {
		srv := newUpstream(t, 200, tc.body)
		list, out := loopbackChecker(t).ListNodeModels(context.Background(), Node{Type: upstream.NodeTypeOpenAI, BaseURL: srv.URL}, "k")
		if out != OutcomeValid || len(list) != tc.want {
			t.Errorf("%s: outcome %d, %d models, want %d", name, out, len(list), tc.want)
		}
	}
	srv := newUpstream(t, 200, `not json`)
	if _, out := loopbackChecker(t).ListNodeModels(context.Background(), Node{Type: upstream.NodeTypeOpenAI, BaseURL: srv.URL}, "k"); out != OutcomeUnexpected {
		t.Errorf("not json: %d", out)
	}
	srv = newUpstream(t, 401, "")
	if _, out := loopbackChecker(t).ListNodeModels(context.Background(), Node{Type: upstream.NodeTypeOpenAI, BaseURL: srv.URL}, "k"); out != OutcomeInvalidKey {
		t.Errorf("401: %d", out)
	}
}

// A node is read as a browser: the model list and the check name no transport
// of this program.
func TestANodeModelListCarriesTheBrowserUserAgent(t *testing.T) {
	var ua atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua.Store(r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer srv.Close()
	for _, typ := range []string{upstream.NodeTypeOpenAI, upstream.NodeTypeAnthropic} {
		if _, out := loopbackChecker(t).ListNodeModels(context.Background(), Node{Type: typ, BaseURL: srv.URL}, "k"); out != OutcomeValid {
			t.Fatalf("%s: outcome %d", typ, out)
		}
		if got, _ := ua.Load().(string); got != network.EdgeUserAgent() {
			t.Fatalf("%s: the call carried %q", typ, got)
		}
	}
}

// A registry check is a provider call with no identity of its own, so it leaves
// as the browser; an entry that names its own agent keeps that value. The
// checker is built on a plain client here, so the header builder is what the
// test reads, not the transport's own default.
func TestARegistryCheckCarriesTheBrowserUserAgent(t *testing.T) {
	var ua atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua.Store(r.Header.Get("User-Agent"))
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	ck := &Checker{client: srv.Client(), cap: 1 << 20}
	bearer := &upstream.Auth{Scheme: "bearer", Header: "Authorization"}
	if got := ck.CheckRegistry(context.Background(), entryFor(srv.URL, bearer), "k"); got.Outcome != OutcomeValid {
		t.Fatalf("outcome %d", got.Outcome)
	}
	if got, _ := ua.Load().(string); got != network.EdgeUserAgent() {
		t.Fatalf("the check carried %q", got)
	}
	named := &upstream.Auth{Scheme: "bearer", Header: "Authorization", Headers: map[string]string{"User-Agent": "Vendor/1.0"}}
	ck.CheckRegistry(context.Background(), entryFor(srv.URL, named), "k")
	if got, _ := ua.Load().(string); got != "Vendor/1.0" {
		t.Fatalf("the provider's own agent did not win: %q", got)
	}
}

func TestAHopFromHTTPToHTTPSOnTheSameHostAndPortIsAnotherAddress(t *testing.T) {
	// The shared client only refuses an https-to-http downgrade. The upgrade is
	// still another scheme, and a typed key must not follow it.
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "https://"+r.Host+"/models", http.StatusFound)
	}))
	defer srv.Close()
	got := loopbackChecker(t).CheckRegistry(context.Background(), entryFor(srv.URL, &upstream.Auth{Scheme: "bearer", Header: "Authorization"}), "sk-typed")
	if got.Outcome != OutcomeRedirected {
		t.Fatalf("outcome %d", got.Outcome)
	}
	if hits.Load() != 1 {
		t.Fatalf("%d requests: the redirect was followed", hits.Load())
	}
}

func TestClassifyErrorByType(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want Outcome
	}{
		"redirect":        {fmt.Errorf("wrapped: %w", errRedirected), OutcomeRedirected},
		"blocked":         {fmt.Errorf("dial: %w", network.ErrBlocked), OutcomeBlocked},
		"unknown ca":      {x509.UnknownAuthorityError{}, OutcomeCertificate},
		"wrong host":      {x509.HostnameError{}, OutcomeCertificate},
		"expired cert":    {x509.CertificateInvalidError{Reason: x509.Expired}, OutcomeCertificate},
		"deadline":        {context.DeadlineExceeded, OutcomeTimedOut},
		"net timeout":     {tests.TimeoutError{}, OutcomeTimedOut},
		"anything else":   {fmt.Errorf("connection refused at 10.0.0.1:443"), OutcomeNoConnect},
		"a url error too": {&url.Error{Op: "Get", URL: "https://secret.example/v1?key=SECRET", Err: fmt.Errorf("boom")}, OutcomeNoConnect},
	} {
		if got := classifyError(tc.err); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}

func mediaEntryFor(base string, cfg *upstream.MediaConfig) upstream.Entry {
	return upstream.Entry{ID: "m", Category: "apikey", Display: upstream.Display{Name: "M"},
		Media: &upstream.Media{ServiceKinds: []string{upstream.KindEmbedding}, Embedding: cfg}}
}

func TestAMediaProviderIsCheckedByItsOwnAddress(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		want   Outcome
	}{
		"a good key":      {200, OutcomeValid},
		"a ping refused":  {400, OutcomeValid},
		"a refused key":   {401, OutcomeInvalidKey},
		"a forbidden key": {403, OutcomeInvalidKey},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUpstream(t, tc.status, `{"error":"`+canary+`"}`)
			e := mediaEntryFor(u.URL, &upstream.MediaConfig{BaseURL: u.URL + "/v1/embeddings", AuthType: "apikey", AuthHeader: "bearer"})
			res := loopbackChecker(t).CheckRegistry(context.Background(), e, "secret-key")
			if res.Outcome != tc.want || res.Method != upstream.KindEmbedding {
				t.Fatalf("%+v", res)
			}
			if u.hits.Load() != 1 {
				t.Fatalf("%d calls", u.hits.Load())
			}
			if got := fmt.Sprint(res); strings.Contains(got, canary) || strings.Contains(got, "secret-key") {
				t.Fatalf("the result carried provider text: %s", got)
			}
		})
	}
}

func TestAMediaProviderThatTakesNoKeyIsTestedWithoutACall(t *testing.T) {
	u := newUpstream(t, 500, canary)
	e := upstream.Entry{ID: "m", Category: "free", Display: upstream.Display{Name: "M"},
		Media: &upstream.Media{ServiceKinds: []string{upstream.KindEmbedding}, NoAuth: true,
			Embedding: &upstream.MediaConfig{BaseURL: u.URL + "/v1/embeddings", AuthType: "none"}}}
	res := loopbackChecker(t).CheckRegistry(context.Background(), e, "")
	if res.Outcome != OutcomeValid || u.hits.Load() != 0 {
		t.Fatalf("%+v, %d calls", res, u.hits.Load())
	}
}

func TestACookieProviderIsNotTestedAndMakesNoRequest(t *testing.T) {
	u := newUpstream(t, 200, canary)
	e := upstream.Entry{ID: "chatgpt-web", Category: upstream.CategoryCookie, Display: upstream.Display{Name: "C"},
		Media: &upstream.Media{ServiceKinds: []string{upstream.KindImage},
			Image: &upstream.MediaConfig{BaseURL: u.URL, AuthType: "cookie"}}}
	e.Models = []upstream.Model{{ID: "gpt-image-2", Kind: upstream.KindImage}}
	res := loopbackChecker(t).CheckRegistry(context.Background(), e, "sess=secret")
	if res.Outcome != OutcomeUnsupported || u.hits.Load() != 0 {
		t.Fatalf("%+v, %d calls", res, u.hits.Load())
	}
	if strings.Contains(fmt.Sprint(res), "sess=secret") {
		t.Fatal("the cookie reached the result")
	}
}

func TestAProviderWithAChatModelKeepsItsLLMProbe(t *testing.T) {
	u := newUpstream(t, 401, canary)
	e := mediaEntryFor(u.URL, &upstream.MediaConfig{BaseURL: u.URL + "/v1/embeddings", AuthType: "apikey", AuthHeader: "bearer"})
	e.Models = []upstream.Model{{ID: "chat-model"}}
	if res := loopbackChecker(t).CheckRegistry(context.Background(), e, "k"); res.Outcome != OutcomeUnsupported {
		t.Fatalf("%+v", res)
	}
	if u.hits.Load() != 0 {
		t.Fatalf("a chat provider was probed as media")
	}
}

func TestAFalKeyIsJudgedByItsModelCatalog(t *testing.T) {
	for _, c := range []struct {
		name    string
		status  int
		outcome Outcome
	}{
		{"accepted", 200, OutcomeValid},
		{"refused", 401, OutcomeInvalidKey},
		{"forbidden", 403, OutcomeInvalidKey},
		{"server error", 503, OutcomeProviderError},
		{"not found", 404, OutcomeNotFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			up := newUpstream(t, c.status, `{"models":[]}`)
			chk := loopbackChecker(t)
			chk.falURL = up.URL + "/v1/models?limit=1"
			entry := upstream.Entry{ID: "fal-ai", Category: "apikey", Media: &upstream.Media{ServiceKinds: []string{upstream.KindImage}}}
			got := chk.CheckRegistry(context.Background(), entry, "fal-key")
			if got.Outcome != c.outcome || got.Method != "models" {
				t.Fatalf("%+v", got)
			}
			key, _ := up.lastKey.Load().(string)
			if up.hits.Load() != 1 || !strings.HasPrefix(key, "Key fal-key") || !strings.Contains(key, "limit=1") {
				t.Fatalf("%d hits, %q", up.hits.Load(), key)
			}
		})
	}
	chk := loopbackChecker(t)
	chk.falURL = "http://127.0.0.1:1/v1/models"
	entry := upstream.Entry{ID: "fal-ai", Category: "apikey"}
	if got := chk.CheckRegistry(context.Background(), entry, "  "); got.Outcome != OutcomeInvalidKey {
		t.Fatalf("an empty key made a request: %+v", got)
	}
}

// A key check leaves as the runtime the provider's CLI runs on, and with no
// user agent when the data says that CLI sends none.
func TestAKeyCheckLeavesAsTheProvidersRuntime(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared string
		want     []string
	}{
		{name: "undeclared", want: []string{network.EdgeUserAgent()}},
		{name: "declared", declared: "Bun/1.4.4", want: []string{"Bun/1.4.4"}},
		{name: "none", declared: upstream.UserAgentNone, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seen atomic.Value
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen.Store(r.Header.Values("User-Agent"))
			}))
			defer srv.Close()
			e := entryFor(srv.URL, &upstream.Auth{Scheme: "bearer", Header: "Authorization"})
			e.UserAgent = tc.declared
			loopbackChecker(t).CheckRegistry(context.Background(), e, "k")
			got, _ := seen.Load().([]string)
			if len(got) != len(tc.want) || (len(got) > 0 && got[0] != tc.want[0]) {
				t.Fatalf("the check carried %q, want %q", got, tc.want)
			}
		})
	}
}
