package upstream

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// registry serves one version per package path and counts the reads.
func registry(t *testing.T, versions map[string]string) (*httptest.Server, func() int) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		pkg := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/latest")
		v, ok := versions[pkg]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = fmt.Fprintf(w, `{"version":%q}`, v)
	}))
	t.Cleanup(srv.Close)
	return srv, func() int { mu.Lock(); defer mu.Unlock(); return calls }
}

func TestEveryAgentAnswersItsFloorUntilTheRegistryClimbs(t *testing.T) {
	for _, spec := range agentSpecs {
		if got := NewAgents("").Version(spec.name); got != spec.floor {
			t.Errorf("%s = %q, want the floor %q", spec.name, got, spec.floor)
		}
	}
	// A caller with no store still gets the build's floor.
	var nilStore *Agents
	if got := nilStore.Version("codex"); got != "0.167.1" {
		t.Fatalf("nil store = %q", got)
	}
	if got := nilStore.Version("nope"); got != "" {
		t.Fatalf("unknown product = %q", got)
	}
	nilStore.Rewrite(map[string]string{"A": "x"})
}

// The registry is read as a browser, not as this router.
func TestANpmReadCarriesTheEdgeUserAgent(t *testing.T) {
	var mu sync.Mutex
	seen := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = r.Header.Get("User-Agent")
		mu.Unlock()
		_, _ = fmt.Fprint(w, `{"version":"2.1.400"}`)
	}))
	t.Cleanup(srv.Close)
	a := NewAgents("")
	a.base = srv.URL + "/"
	a.Refresh(context.Background(), srv.Client())
	if !strings.HasPrefix(seen, "Mozilla/5.0") || !strings.Contains(seen, "Edg/") {
		t.Fatalf("User-Agent = %q", seen)
	}
}

func TestRefreshClimbsAndNeverFalls(t *testing.T) {
	srv, _ := registry(t, map[string]string{
		"@anthropic-ai/claude-code":  "2.1.400",
		"@openai/codex":              "0.172.0",
		"@google/gemini-cli":         "0.71.1",
		"opencode-ai":                "1.19.6",
		"@qoder-ai/qodercli":         "1.1.101",
		"@tencent-ai/codebuddy-code": "2.187.0",
		"command-code":               "1.93.5",
	})
	a := NewAgents("")
	a.base = srv.URL + "/"
	changes := a.Refresh(context.Background(), srv.Client())
	if len(changes) != len(agentSpecs) {
		t.Fatalf("%d changes, want %d", len(changes), len(agentSpecs))
	}
	for _, c := range changes {
		if c.Err != nil || c.To == c.From {
			t.Errorf("%s: %+v", c.Name, c)
		}
	}
	if got := a.Version("codex"); got != "0.172.0" {
		t.Fatalf("codex = %q", got)
	}

	// A registry that answers an older release never lowers what is stored.
	old, _ := registry(t, map[string]string{"@openai/codex": "0.100.0", "@anthropic-ai/claude-code": "2.0.1"})
	a.base = old.URL + "/"
	a.Refresh(context.Background(), old.Client())
	if got := a.Version("codex"); got != "0.172.0" {
		t.Fatalf("codex was lowered to %q", got)
	}
}

func TestAPinnedClaudeNeverCalls(t *testing.T) {
	srv, calls := registry(t, map[string]string{"@anthropic-ai/claude-code": "9.9.9"})
	a := NewAgents("2.1.500")
	a.base = srv.URL + "/"
	changes := a.Refresh(context.Background(), srv.Client())
	if got := a.Version("claude"); got != "2.1.500" {
		t.Fatalf("pinned Claude = %q", got)
	}
	for _, c := range changes {
		if c.Name == "claude" && c.From != "2.1.500" {
			t.Fatalf("a pinned product reported %+v", c)
		}
	}
	// The other products were still read.
	if calls() != len(agentSpecs)-1 {
		t.Fatalf("%d reads, want %d", calls(), len(agentSpecs)-1)
	}
}

func TestAnUnusableAnswerKeepsTheLastValue(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"bad format":  {http.StatusOK, `{"version":"2.1"}`},
		"not json":    {http.StatusOK, `nope`},
		"no version":  {http.StatusOK, `{}`},
		"server fail": {http.StatusBadGateway, `{"version":"9.9.9"}`},
		"oversized":   {http.StatusOK, `{"version":"9.9.9","pad":"` + strings.Repeat("x", agentMaxBytes) + `"}`},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			a := NewAgents("")
			a.base = srv.URL + "/"
			for _, c := range a.Refresh(context.Background(), srv.Client()) {
				if c.Err == nil {
					t.Fatalf("%s: an unusable answer was accepted for %s", name, c.Name)
				}
				if c.To != c.From {
					t.Fatalf("%s: %s moved to %q", name, c.Name, c.To)
				}
			}
			if got := a.Version("codex"); got != "0.167.1" {
				t.Fatalf("%s: %q", name, got)
			}
		})
	}
}

func TestRewriteMovesEveryAgentVersionInPlace(t *testing.T) {
	a := NewAgents("")
	headers := map[string]string{
		"User-Agent":             "claude-cli/2.1.280 (external, sdk-cli)",
		"originator":             "codex_cli_rs/0.159.0",
		"version":                "0.159.0",
		"X-Goog-Api-Client":      "GenAI/1.0 GeminiCLI/0.30.0/{model}",
		"x-opencode-agent":       "opencode/1.17.0",
		"Cosy-Version":           "0.9.0",
		"User-Agent-Qoder":       "qodercli/0.9.0",
		"x-command-code-version": "0.9.0",
		"X-Custom":               "MyTool/1.2.3 stays",
		"X-Free-Lane":            "opencode/latest/2.0.26/cli",
	}
	a.Rewrite(headers)
	for name, want := range map[string]string{
		"User-Agent":             "claude-cli/" + ClaudeCLIFloor + " (external, sdk-cli)",
		"originator":             "codex_cli_rs/0.167.1",
		"version":                "0.167.1",
		"X-Goog-Api-Client":      "GenAI/1.0 GeminiCLI/0.34.0/{model}",
		"x-opencode-agent":       "opencode/1.18.31",
		"Cosy-Version":           "1.0.0",
		"User-Agent-Qoder":       "qodercli/1.0.0",
		"x-command-code-version": "1.88.5",
		"X-Custom":               "MyTool/1.2.3 stays",
		"X-Free-Lane":            "opencode/latest/2.0.26/cli",
	} {
		if got := headers[name]; got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestCodeBuddyAndCodexAnchorsKeepGenericHeadersAlone(t *testing.T) {
	a := NewAgents("")
	// A "version" header outside a Codex identity, and a CLI/x.y.z outside a
	// CodeBuddy one, belong to someone else.
	other := map[string]string{"version": "3.1.4", "X-Client": "CLI/9.9.9"}
	a.Rewrite(other)
	if other["version"] != "3.1.4" || other["X-Client"] != "CLI/9.9.9" {
		t.Fatalf("a generic header was rewritten: %v", other)
	}

	// With the anchor present, both prefixes move and keep their own words.
	withAnchor := map[string]string{"User-Agent": "CLI/2.1.0 CodeBuddy/2.1.0", "X-IDE": "IDE/2.1.0"}
	a.Rewrite(withAnchor)
	if withAnchor["User-Agent"] != "CLI/2.108.1 CodeBuddy/2.108.1" || withAnchor["X-IDE"] != "IDE/2.108.1" {
		t.Fatalf("anchored rewrite = %v", withAnchor)
	}
}

func TestARefreshedVersionReachesTheWireHeaders(t *testing.T) {
	srv, _ := registry(t, map[string]string{"@openai/codex": "0.172.0"})
	a := NewAgents("")
	a.base = srv.URL + "/"
	a.Refresh(context.Background(), srv.Client())
	headers := map[string]string{"User-Agent": "codex_cli_rs/0.159.0", "version": "0.159.0"}
	a.Rewrite(headers)
	if headers["User-Agent"] != "codex_cli_rs/0.172.0" || headers["version"] != "0.172.0" {
		t.Fatalf("headers = %v", headers)
	}
}

// A pin is an operator's explicit choice, so it is never raised to the floor.
func TestAPinBelowTheFloorIsHonoured(t *testing.T) {
	if got := NewAgents("1.0.0").Version("claude"); got != "1.0.0" {
		t.Fatalf("pinned below the floor = %q", got)
	}
}

// A registry that answers a version no real release has must not put a long
// string into every header the program sends.
func TestAnOverLongVersionIsRefused(t *testing.T) {
	long := "9.9." + strings.Repeat("9", 40)
	srv, _ := registry(t, map[string]string{"@openai/codex": long})
	a := NewAgents("")
	a.base = srv.URL + "/"
	a.Refresh(context.Background(), srv.Client())
	if got := a.Version("codex"); got != "0.167.1" {
		t.Fatalf("an over-long version was taken: %q", got)
	}
}

// A failed read says why: the status for an error answer, the cause for a body
// that stopped short.
func TestAFailedReadNamesItsCause(t *testing.T) {
	status := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	t.Cleanup(status.Close)
	cut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "4096")
		_, _ = w.Write([]byte(`{"vers`))
	}))
	t.Cleanup(cut.Close)

	a := NewAgents("")
	a.base = status.URL + "/"
	if _, err := a.read(context.Background(), status.Client(), "@openai/codex"); err == nil || !strings.Contains(err.Error(), "418") {
		t.Fatalf("an error answer did not name its status: %v", err)
	}
	a.base = cut.URL + "/"
	_, err := a.read(context.Background(), cut.Client(), "@openai/codex")
	if err == nil || errors.Is(err, errOversized) || errors.Is(err, errNoVersion) {
		t.Fatalf("a body cut short was called %v", err)
	}
}

// A reader that has already compared against the old value must not overwrite a
// newer one stored in the meantime: the store happens only if nothing moved.
func TestAnObserveThatLostTheRaceDoesNotLowerTheVersion(t *testing.T) {
	a := NewAgents("")
	ag := a.by["codex"]
	ag.observe("1.5.0")
	stale := ag.live.Load()
	ag.observe("1.9.0")
	if ag.live.CompareAndSwap(stale, new(string)) {
		t.Fatal("a store that saw a stale value succeeded")
	}
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Go(func() { ag.observe(fmt.Sprintf("1.%d.0", i)) })
	}
	wg.Wait()
	if got := ag.version(); got != "1.199.0" {
		t.Fatalf("the stored version is %q, want 1.199.0", got)
	}
}
