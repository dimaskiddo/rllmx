package quota_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func fetcherRig(t *testing.T, handlers map[string]func(w http.ResponseWriter, r *http.Request)) (*quota.Fetcher, *httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	paths := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path+" "+r.Header.Get("Authorization")+" "+r.Header.Get("X-Client-Name"))
		mu.Unlock()
		if h, ok := handlers[r.URL.Path]; ok {
			h(w, r)
			return
		}
		w.WriteHeader(404)
	}))
	t.Cleanup(srv.Close)
	return &quota.Fetcher{Client: srv.Client(), URL: quota.Endpoints{Models: srv.URL + "/models", Summary: srv.URL + "/summary", Load: srv.URL + "/load", UserAgent: "ag/1", Version: "1"}}, srv, &paths
}

func reply(body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }
}

func TestAPaidAccountReadsBothTheModelsAndTheSummary(t *testing.T) {
	f, _, paths := fetcherRig(t, map[string]func(http.ResponseWriter, *http.Request){
		"/load":    reply(`{"cloudaicompanionProject":{"id":"my-proj-123"},"paidTier":{"id":"g1-pro-tier"}}`),
		"/models":  reply(`{"models":{"claude-opus-5-5-high":{"quotaInfo":{"remainingFraction":0}}}}`),
		"/summary": reply(`{"groups":[{"displayName":"Claude","buckets":[{"window":"5h","remainingFraction":0.5}]}]}`),
	})
	snap := f.Fetch(context.Background(), "a1", "TOK")
	if snap["claude-opus-5-5-high"].Remaining != 0 || snap[quota.ClaudeGPTSession].Remaining != 0 {
		t.Fatalf("%v", snap)
	}
	if len(*paths) != 3 || !strings.Contains((*paths)[1], "Bearer TOK antigravity") {
		t.Fatalf("%v", *paths)
	}
}

func TestAFreeAccountReadsTheSummaryOnly(t *testing.T) {
	for name, load := range map[string]string{"free tier": `{"paidTier":{"id":"free-tier"}}`, "no tier": `{}`, "load fails": ``} {
		h := map[string]func(http.ResponseWriter, *http.Request){
			"/models":  reply(`{"models":{"claude-opus-5-5-high":{"quotaInfo":{"remainingFraction":0}}}}`),
			"/summary": reply(`{"groups":[{"displayName":"Gemini","buckets":[{"window":"weekly","remainingFraction":0.4}]}]}`),
		}
		if load != "" {
			h["/load"] = reply(load)
		}
		f, _, paths := fetcherRig(t, h)
		snap := f.Fetch(context.Background(), "a1", "TOK")
		if snap[quota.GeminiWeekly].Remaining != 40 || len(snap) != 1 {
			t.Errorf("%s: %v", name, snap)
		}
		for _, p := range *paths {
			if strings.HasPrefix(p, "/models") {
				t.Errorf("%s: the per-model call was made for a free account", name)
			}
		}
	}
}

func TestAFetchThatLearnsNothingReturnsNilSoTheOldReadingStays(t *testing.T) {
	f, _, _ := fetcherRig(t, map[string]func(http.ResponseWriter, *http.Request){
		"/summary": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) },
		"/load":    reply(`not json`),
	})
	if snap := f.Fetch(context.Background(), "a1", "TOK"); snap != nil {
		t.Fatalf("%v", snap)
	}
	if snap := (&quota.Fetcher{}).Fetch(context.Background(), "a1", "T"); snap != nil {
		t.Fatalf("%v", snap)
	}
}

func TestAnOversizedAnswerIsDropped(t *testing.T) {
	big := `{"groups":[],"pad":"` + strings.Repeat("a", quota.MaxAnswer) + `"}`
	f, _, _ := fetcherRig(t, map[string]func(http.ResponseWriter, *http.Request){"/summary": reply(big)})
	if snap := f.Fetch(context.Background(), "a1", "T"); snap != nil {
		t.Fatalf("%v", snap)
	}
}

// The selector's gate keeps its soft read, but the dashboard's reader must learn
// that the token was refused, or the connection is never renewed and the row
// reads "no quota" for good.
func TestARefusedTokenIsReportedToTheReaderAndStaysSoftForTheGate(t *testing.T) {
	refuse := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }
	f, _, _ := fetcherRig(t, map[string]func(http.ResponseWriter, *http.Request){
		"/load": refuse, "/summary": refuse,
	})
	if snap := f.Fetch(context.Background(), "a1", "TOK"); snap != nil {
		t.Fatalf("the gate read %v from a refused token", snap)
	}
	if _, err := f.Read(context.Background(), "TOK"); !errors.Is(err, quota.ErrAuth) {
		t.Fatalf("Read = %v, want quota.ErrAuth", err)
	}
}

// A token that works but has nothing to report is not a refusal.
func TestAnAnswerWithNothingInItIsNotARefusal(t *testing.T) {
	f, _, _ := fetcherRig(t, map[string]func(http.ResponseWriter, *http.Request){
		"/load": reply(`{}`), "/summary": reply(`{"groups":[]}`),
	})
	snap, err := f.Read(context.Background(), "TOK")
	if err != nil || snap != nil {
		t.Fatalf("Read = %v, %v", snap, err)
	}
}

// Both the selector's gate and the dashboard's reader take their client identity
// from the same place, so one account is never read as two different clients.
func TestTheFetcherTakesItsClientIdentityFromTheProvidersData(t *testing.T) {
	reg, err := upstream.Default()
	if err != nil {
		t.Fatal(err)
	}
	e, _ := reg.ByID("antigravity")
	f, ok := quota.FetcherFor(e, http.DefaultClient)
	if !ok {
		t.Fatal("no fetcher for antigravity")
	}
	if f.URL.Version != "2.33.0" || !strings.HasPrefix(f.URL.UserAgent, "antigravity/hub/2.33.0") {
		t.Fatalf("identity = %q %q", f.URL.UserAgent, f.URL.Version)
	}
	if f.URL.Models == "" || f.URL.Summary == "" || f.URL.Load == "" {
		t.Fatalf("endpoints = %+v", f.URL)
	}
	if _, ok := quota.FetcherFor(upstream.Entry{}, http.DefaultClient); ok {
		t.Fatal("an entry with no OAuth block built a fetcher")
	}
}

func TestTheProjectIsReadFromEitherShapeTheServiceUses(t *testing.T) {
	for in, want := range map[string]string{
		`{"cloudaicompanionProject":"my-proj"}`:             "my-proj",
		`{"cloudaicompanionProject":{"id":"obj-proj"}}`:     "obj-proj",
		`{"cloudaicompanionProject":{"id":""}}`:             "",
		`{"cloudaicompanionProject":{"name":"projects/1"}}`: "",
		`{}`: "",
	} {
		if got := quota.CodeAssistProject([]byte(in)); got != want {
			t.Errorf("CodeAssistProject(%s) = %q, want %q", in, got, want)
		}
	}
	if got := string(quota.ProjectBody("")); got != `{}` {
		t.Errorf("an empty project body = %s", got)
	}
	if got := string(quota.ProjectBody(`a"b`)); got != `{"project":"a\"b"}` {
		t.Errorf("a project with a quote = %s", got)
	}
}
