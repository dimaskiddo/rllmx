package catalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests/store"
)

func conn(t *testing.T) repository.Connection {
	t.Helper()
	s := store.Migrated(t)
	c, err := s.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "kimi", AuthType: "oauth", Name: "k1", Fields: map[string]string{"apiKey": `"secret"`},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func guard(t *testing.T, fetch Fetcher) *Guard {
	t.Helper()
	return &Guard{Fetchers: map[string]Fetcher{"kimi": fetch}}
}

func TestAKnownModelPasses(t *testing.T) {
	g := guard(t, func(context.Context, repository.Connection) ([]string, error) { return []string{"a", "b"}, nil })
	if got := g.Known(context.Background(), "kimi", conn(t), "b"); got != Known {
		t.Fatalf("verdict %v", got)
	}
}

func TestAnUnlistedModelIsUnknown(t *testing.T) {
	g := guard(t, func(context.Context, repository.Connection) ([]string, error) { return []string{"a"}, nil })
	if got := g.Known(context.Background(), "kimi", conn(t), "zzz"); got != Unknown {
		t.Fatalf("verdict %v", got)
	}
}

func TestAFetchFailureIsUndetermined(t *testing.T) {
	g := guard(t, func(context.Context, repository.Connection) ([]string, error) { return nil, errors.New("boom") })
	if got := g.Known(context.Background(), "kimi", conn(t), "zzz"); got != Undetermined {
		t.Fatalf("a failed fetch refused a model: %v", got)
	}
}

func TestAnEmptyListIsUndetermined(t *testing.T) {
	g := guard(t, func(context.Context, repository.Connection) ([]string, error) { return nil, nil })
	if got := g.Known(context.Background(), "kimi", conn(t), "zzz"); got != Undetermined {
		t.Fatalf("an empty list refused a model: %v", got)
	}
}

func TestAProviderWithoutAFetcherIsUndetermined(t *testing.T) {
	g := guard(t, func(context.Context, repository.Connection) ([]string, error) { return []string{"a"}, nil })
	if got := g.Known(context.Background(), "other", conn(t), "a"); got != Undetermined {
		t.Fatalf("verdict %v", got)
	}
	var nilGuard *Guard
	if got := nilGuard.Known(context.Background(), "kimi", conn(t), "a"); got != Undetermined {
		t.Fatalf("a nil guard refused a model: %v", got)
	}
}

func TestAnEmptyModelIsUndetermined(t *testing.T) {
	g := guard(t, func(context.Context, repository.Connection) ([]string, error) {
		return nil, errors.New("should not run")
	})
	if got := g.Known(context.Background(), "kimi", conn(t), ""); got != Undetermined {
		t.Fatalf("verdict %v", got)
	}
}

func TestTheListIsCachedAndKeptApartPerAccount(t *testing.T) {
	var calls int
	g := guard(t, func(_ context.Context, c repository.Connection) ([]string, error) {
		calls++
		return []string{"id-" + c.ID}, nil
	})
	first := conn(t)
	g.Cache = nil
	if got := g.Known(context.Background(), "kimi", first, "id-"+first.ID); got != Known {
		t.Fatalf("verdict %v", got)
	}
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
}

// fakeList is a tiny HTTP server that answers one body and records its headers.
type fakeList struct {
	Server *httptest.Server
	Header http.Header
	Status int
}

func testsUpstream(t *testing.T, body string) *fakeList {
	t.Helper()
	f := &fakeList{Status: http.StatusOK}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.Header = r.Header.Clone()
		w.WriteHeader(f.Status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(f.Server.Close)
	return f
}

func TestFetchersSkipRowsWithoutOrigin(t *testing.T) {
	reg := &upstream.Registry{}
	if got := Fetchers(reg, http.DefaultClient, nil); len(got) != 0 {
		t.Fatalf("an empty registry produced %d fetchers", len(got))
	}
	if got := Fetchers(nil, nil, nil); len(got) != 0 {
		t.Fatalf("nil inputs produced %d fetchers", len(got))
	}
}

func TestAReadIsBoundedAndBearsItsToken(t *testing.T) {
	up := testsUpstream(t, `{"models":[{"id":"one"},{"id":"two"}]}`)
	defer up.Server.Close()
	raw, err := readGet(context.Background(), http.DefaultClient, up.Server.URL, "tok", map[string]string{"X-Extra": "1"})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(idsOf(raw)) != 2 {
		t.Fatalf("ids = %v", idsOf(raw))
	}
	if got := up.Header.Get("Authorization"); got != "Bearer tok" {
		t.Fatalf("authorization = %q", got)
	}
	if got := up.Header.Get("X-Extra"); got != "1" {
		t.Fatalf("extra header = %q", got)
	}
}

func TestAReadOfARefusedListIsAnError(t *testing.T) {
	up := testsUpstream(t, `nope`)
	up.Status = http.StatusUnauthorized
	if _, err := readGet(context.Background(), http.DefaultClient, up.Server.URL, "tok", nil); err == nil {
		t.Fatal("a refusal was read as a list")
	}
}

// The Codex list names the Codex client, so the request carries that client's
// user agent at the live version rather than a different identity beside it.
func TestTheCodexCatalogNamesTheCodexClient(t *testing.T) {
	up := testsUpstream(t, `{"models":[{"id":"one"}]}`)
	agents := upstream.NewAgents("")
	entry := upstream.Entry{Transport: upstream.Transport{BaseURL: up.Server.URL}}
	ids, err := codexFetcher(entry, http.DefaultClient, agents)(context.Background(), conn(t))
	if err != nil || len(ids) != 1 {
		t.Fatalf("ids %v err %v", ids, err)
	}
	if got := up.Header.Get("originator"); got != "codex_cli_rs" {
		t.Fatalf("originator = %q", got)
	}
	if got, want := up.Header.Get("User-Agent"), "codex_cli_rs/"+agents.Version("codex"); got != want {
		t.Fatalf("user agent = %q, want %q", got, want)
	}
}

func TestEncodeAndDecodeRoundTrip(t *testing.T) {
	ids := []string{"a", "b-c.1", ""}
	if got := decode(encode(ids)); len(got) != 2 || got[0] != "a" || got[1] != "b-c.1" {
		t.Fatalf("round trip = %v", got)
	}
}

var _ = time.Second

func TestAProfileIsEscapedInTheQuery(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"models":[{"id":"m"}]}`))
	}))
	defer srv.Close()
	e := upstream.Entry{ID: "kiro", Transport: upstream.Transport{BaseURL: srv.URL}}
	s := store.Migrated(t)
	c, err := s.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "kiro", AuthType: "oauth", Name: "k", Fields: map[string]string{"accessToken": `"tok"`},
		PSD: `{"profileArn":"arn:aws:x/y&origin=EVIL#z"}`,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kiroFetcher(e, srv.Client())(context.Background(), c); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	q, err := url.ParseQuery(got)
	if err != nil {
		t.Fatal(err)
	}
	if q.Get("profileArn") != `arn:aws:x/y&origin=EVIL#z` || q.Get("origin") != "AI_EDITOR" {
		t.Fatalf("query %q: the profile broke out of its parameter", got)
	}
}

// Kiro's model list is a call like any other, so it presents the IDE identity or
// is turned away as an unsupported client; the client is the runtime one.
func TestTheKiroModelListPresentsTheIDEIdentity(t *testing.T) {
	var gotUA, gotAmz string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA, gotAmz = r.Header.Get("User-Agent"), r.Header.Get("X-Amz-User-Agent")
		_, _ = w.Write([]byte(`{"models":[{"modelId":"auto"}]}`))
	}))
	defer srv.Close()
	s := store.Migrated(t)
	c, err := s.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "kiro", AuthType: "oauth", Name: "k", Fields: map[string]string{"accessToken": `"tok-secret"`},
		PSD: `{"clientId":"cid","profileArn":"arn:aws:codewhisperer:us-east-1:1:profile/X"}`,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e := upstream.Entry{Transport: upstream.Transport{BaseURL: srv.URL}}
	if _, err := kiroFetcher(e, srv.Client())(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotUA, "KiroIDE-"+upstream.KiroIDEVersion+"-") || !strings.Contains(gotUA, "api/codewhispererruntime") {
		t.Fatalf("user agent %q", gotUA)
	}
	if !strings.HasPrefix(gotAmz, "aws-sdk-js/1.0.0 KiroIDE-") || strings.Contains(gotUA+gotAmz, "tok-secret") {
		t.Fatalf("x-amz-user-agent %q", gotAmz)
	}
}

// An API-key or external-IdP account is read the way the executor sends it: the
// key is account-bound with no profile, so a profile in the query makes the
// service answer "Invalid profileArn".
func TestTheKiroModelListNamesTheTokenTypeOfTheSignIn(t *testing.T) {
	for name, tc := range map[string]struct {
		psd, tokenType string
		profile        bool
	}{
		"api key":      {`{"authMethod":"api_key","profileArn":"arn:aws:x/y"}`, "API_KEY", false},
		"external idp": {`{"authMethod":"external_idp","profileArn":"arn:aws:x/y"}`, "EXTERNAL_IDP", true},
		"builder id":   {`{"authMethod":"builder-id","profileArn":"arn:aws:x/y"}`, "", true},
		"no method":    {`{"profileArn":"arn:aws:x/y"}`, "", true},
	} {
		var gotType, gotQuery string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotType, gotQuery = r.Header.Get("TokenType"), r.URL.RawQuery
			_, _ = w.Write([]byte(`{"models":[{"id":"m"}]}`))
		}))
		s := store.Migrated(t)
		c, err := s.Connections().Create(context.Background(), repository.ConnInput{
			Provider: "kiro", AuthType: "oauth", Name: "k", Fields: map[string]string{"accessToken": `"tok"`}, PSD: tc.psd,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		e := upstream.Entry{ID: "kiro", Transport: upstream.Transport{BaseURL: srv.URL}}
		if _, err := kiroFetcher(e, srv.Client())(context.Background(), c); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		srv.Close()
		if gotType != tc.tokenType {
			t.Errorf("%s: TokenType %q, want %q", name, gotType, tc.tokenType)
		}
		if has := strings.Contains(gotQuery, "profileArn="); has != tc.profile {
			t.Errorf("%s: query %q, profile sent %v, want %v", name, gotQuery, has, tc.profile)
		}
	}
}

// Live answers the provider's own list and false when it has no fetcher.
func TestLiveReadsTheProvidersOwnList(t *testing.T) {
	g := &Guard{Fetchers: map[string]Fetcher{
		"kiro": func(context.Context, repository.Connection) ([]string, error) { return []string{"a", "b"}, nil },
	}}
	ids, ok := g.Live(context.Background(), "kiro", repository.Connection{ID: "c1", Provider: "kiro"})
	if !ok || len(ids) != 2 {
		t.Fatalf("%v %v", ids, ok)
	}
	if _, ok := g.Live(context.Background(), "openai", repository.Connection{}); ok {
		t.Fatal("a provider with no fetcher answered live")
	}
}

// A list larger than the bound is refused, not cut: half a list read as a whole
// one silently drops every model after the cut.
func TestAnOversizedListIsRefusedNotCut(t *testing.T) {
	big := make([]byte, maxList+1)
	for i := range big {
		big[i] = ' '
	}
	copy(big, `{"models":[]}`)
	up := testsUpstream(t, string(big))
	defer up.Server.Close()
	if _, err := readGet(context.Background(), http.DefaultClient, up.Server.URL, "tok", nil); !errors.Is(err, file.ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
}
