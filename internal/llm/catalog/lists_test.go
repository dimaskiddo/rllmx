package catalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
)

func miniMaxConn(t *testing.T, provider string) repository.Connection {
	t.Helper()
	c, err := store.Migrated(t).Connections().Create(context.Background(), repository.ConnInput{
		Provider: provider, AuthType: "apikey", Name: "m", Fields: map[string]string{"apiKey": `"mm-key"`},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// miniMaxServer answers both lists and records the headers each one carried.
type miniMaxServer struct {
	*httptest.Server
	openai, anthropic http.Header
	openaiBody        string
	anthropicBody     string
	openaiStatus      int
	calls             atomic.Int32
}

func newMiniMaxServer(t *testing.T) *miniMaxServer {
	t.Helper()
	m := &miniMaxServer{openaiStatus: 200, openaiBody: `{"data":[{"id":"MiniMax-M4"},{"id":"MiniMax-M3"}]}`,
		anthropicBody: `{"data":[{"id":"MiniMax-M3"},{"id":"MiniMax-M3.1-Flash","display_name":"M3.1 Flash"}]}`}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.calls.Add(1)
		switch r.URL.Path {
		case "/v1/models":
			m.openai = r.Header.Clone()
			w.WriteHeader(m.openaiStatus)
			_, _ = w.Write([]byte(m.openaiBody))
		case "/anthropic/v1/models":
			m.anthropic = r.Header.Clone()
			_, _ = w.Write([]byte(m.anthropicBody))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *miniMaxServer) lister(t *testing.T) Listed {
	t.Helper()
	return miniMaxLister(m.Client(), m.URL)
}

func TestMiniMaxListsBothEndpointsAndMergesTheIds(t *testing.T) {
	m := newMiniMaxServer(t)
	ids, partial, err := m.lister(t)(context.Background(), miniMaxConn(t, "minimax"))
	if err != nil || partial {
		t.Fatalf("%v partial=%v", err, partial)
	}
	if want := []string{"MiniMax-M4", "MiniMax-M3", "MiniMax-M3.1-Flash"}; !slices.Equal(ids, want) {
		t.Fatalf("%v, want %v", ids, want)
	}
	if m.openai.Get("Authorization") != "Bearer mm-key" {
		t.Fatalf("the OpenAI list carried %v", m.openai)
	}
	if m.anthropic.Get("X-Api-Key") != "mm-key" || m.anthropic.Get("Anthropic-Version") == "" || m.anthropic.Get("Authorization") != "" {
		t.Fatalf("the Anthropic list carried %v", m.anthropic)
	}
}

func TestMiniMaxListSurvivesOneEndpointFailingAndSaysSo(t *testing.T) {
	m := newMiniMaxServer(t)
	m.openaiStatus = 500
	ids, partial, err := m.lister(t)(context.Background(), miniMaxConn(t, "minimax"))
	if err != nil || !partial || !slices.Equal(ids, []string{"MiniMax-M3", "MiniMax-M3.1-Flash"}) {
		t.Fatalf("%v partial=%v err=%v", ids, partial, err)
	}
}

func TestMiniMaxListFailsWhenBothEndpointsDo(t *testing.T) {
	m := newMiniMaxServer(t)
	m.openaiStatus = 500
	m.anthropicBody = `<html>`
	if _, _, err := m.lister(t)(context.Background(), miniMaxConn(t, "minimax")); err == nil {
		t.Fatal("a provider with nothing readable gave a list")
	}
	if _, _, err := m.lister(t)(context.Background(), repository.Connection{Provider: "minimax"}); err == nil {
		t.Fatal("a connection with no key was asked")
	}
}

func TestAListedProviderIsShownButNeverRefusesAModel(t *testing.T) {
	m := newMiniMaxServer(t)
	g := &Guard{Lists: map[string]Listed{"minimax": m.lister(t)}}
	c := miniMaxConn(t, "minimax")
	if !g.HasList("minimax") || g.HasList("kimi") {
		t.Fatal("HasList names the wrong providers")
	}
	ids, ok := g.Live(context.Background(), "minimax", c)
	if !ok || !slices.Contains(ids, "MiniMax-M4") {
		t.Fatalf("%v %v", ids, ok)
	}
	if got := g.Known(context.Background(), "minimax", c, "a-model-the-list-lacks"); got != Undetermined {
		t.Fatalf("a listed provider refused a model: %v", got)
	}
}

func TestAListIsKeptTenMinutesAndAPartialOneHalfAMinute(t *testing.T) {
	for name, tc := range map[string]struct {
		openaiStatus int
		want         time.Duration
	}{"a whole list": {200, ListTTL}, "a partial list": {500, PartialTTL}} {
		m := newMiniMaxServer(t)
		m.openaiStatus = tc.openaiStatus
		mem := tests.NewCacheStore()
		g := &Guard{Cache: cache.New(nil, cache.WithMemory(mem)), Lists: map[string]Listed{"minimax": m.lister(t)}}
		c := miniMaxConn(t, "minimax")
		first, ok := g.Live(context.Background(), "minimax", c)
		if !ok {
			t.Fatalf("%s: nothing listed", name)
		}
		calls := m.calls.Load()
		second, _ := g.Live(context.Background(), "minimax", c)
		if m.calls.Load() != calls || !slices.Equal(first, second) {
			t.Errorf("%s: a kept list was read again", name)
		}
		keys := mem.Keys("")
		if len(keys) != 1 || mem.TTL(keys[0]) != tc.want {
			t.Errorf("%s: kept %v for %v, want %v", name, keys, mem.TTL(keys[0]), tc.want)
		}
	}
}

func TestListsAreBuiltForTheMiniMaxSitesOnly(t *testing.T) {
	reg, err := upstream.Default()
	if err != nil {
		t.Fatal(err)
	}
	got := Lists(reg, http.DefaultClient)
	if len(got) != 2 || got["minimax"] == nil || got["minimax-cn"] == nil {
		t.Fatalf("%v", got)
	}
	if n := len(Lists(nil, nil)); n != 0 {
		t.Fatalf("nil inputs gave %d lists", n)
	}
}

func TestAFailedListIsRememberedBrieflyAndNotAskedAgainAtOnce(t *testing.T) {
	m := newMiniMaxServer(t)
	m.openaiStatus = 500
	m.anthropicBody = `<html>`
	mem := tests.NewCacheStore()
	g := &Guard{Cache: cache.New(nil, cache.WithMemory(mem)), Lists: map[string]Listed{"minimax": m.lister(t)}}
	c := miniMaxConn(t, "minimax")
	if _, ok := g.Live(context.Background(), "minimax", c); ok {
		t.Fatal("a list nothing could read was shown")
	}
	calls := m.calls.Load()
	if _, ok := g.Live(context.Background(), "minimax", c); ok || m.calls.Load() != calls {
		t.Fatalf("a failed list was asked again at once (%d calls, was %d)", m.calls.Load(), calls)
	}
	if keys := mem.Keys(""); len(keys) != 1 || mem.TTL(keys[0]) != PartialTTL {
		t.Fatalf("the failure was kept as %v", keys)
	}
}

func TestACancelledReadIsNotRememberedAsAFailure(t *testing.T) {
	m := newMiniMaxServer(t)
	mem := tests.NewCacheStore()
	g := &Guard{Cache: cache.New(nil, cache.WithMemory(mem)), Lists: map[string]Listed{"minimax": m.lister(t)}}
	c := miniMaxConn(t, "minimax")
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := g.Live(gone, "minimax", c); ok {
		t.Fatal("a cancelled read gave a list")
	}
	if ids, ok := g.Live(context.Background(), "minimax", c); !ok || len(ids) == 0 {
		t.Fatal("a client that left poisoned the list for the next one")
	}
}

func TestAListWithRepeatedIdsKeepsEachOnce(t *testing.T) {
	m := newMiniMaxServer(t)
	m.openaiBody = `{"data":[{"id":"a"},{"id":"b"},{"id":"a"}]}`
	m.anthropicBody = `{"data":[{"id":"b"},{"id":"c"},{"id":"c"}]}`
	ids, _, err := m.lister(t)(context.Background(), miniMaxConn(t, "minimax"))
	if err != nil || !slices.Equal(ids, []string{"a", "b", "c"}) {
		t.Fatalf("%v %v", ids, err)
	}
}
