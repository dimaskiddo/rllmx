package catalog

import (
	"context"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// fakeLive answers a live list for the providers it names.
type fakeLive struct {
	lists map[string][]string
	fail  map[string]bool
	asked []string
}

func (f *fakeLive) HasList(provider string) bool { _, ok := f.lists[provider]; return ok }

func (f *fakeLive) Live(_ context.Context, provider string, c repository.Connection) ([]string, bool) {
	f.asked = append(f.asked, c.ID)
	if f.fail[c.ID] {
		return nil, false
	}
	return f.lists[provider], true
}

func TestALiveListAddsTheModelsTheStaticOneLacks(t *testing.T) {
	r := newRig(t)
	r.conns.list = []repository.Connection{conn("c1", "alpha", `{"apiKey":"k"}`)}
	r.c.Live = &fakeLive{lists: map[string][]string{"alpha": {"a1", "a-new"}}}
	got := r.ids(anyone)
	if !has(got, "al/a1", "al/a2", "al/a-new") || len(got) != 3 {
		t.Fatalf("%v", got)
	}
}

func TestAFailedLiveReadKeepsTheStaticListAndAsksAnotherAccount(t *testing.T) {
	r := newRig(t)
	r.conns.list = []repository.Connection{conn("c1", "alpha", `{"apiKey":"k"}`), conn("c2", "alpha", `{"apiKey":"k2"}`)}
	live := &fakeLive{lists: map[string][]string{"alpha": {"a-new"}}, fail: map[string]bool{"c1": true}}
	r.c.Live = live
	if got := r.ids(anyone); !has(got, "al/a1", "al/a2", "al/a-new") {
		t.Fatalf("%v", got)
	}
	if len(live.asked) != 2 {
		t.Fatalf("asked %v, want the second account after the first failed", live.asked)
	}
	live.fail["c2"] = true
	live.asked = nil
	if got := r.ids(anyone); !has(got, "al/a1", "al/a2") || len(got) != 2 {
		t.Fatalf("a provider whose lists all failed lost its static models: %v", got)
	}
}

func TestOnlyAProviderWithADescriptiveListIsAsked(t *testing.T) {
	r := newRig(t)
	r.conns.list = []repository.Connection{conn("c1", "alpha", `{"apiKey":"k"}`), conn("c2", "codex", `{"apiKey":"k"}`)}
	live := &fakeLive{lists: map[string][]string{"alpha": {"a1"}}}
	r.c.Live = live
	r.ids(anyone)
	if len(live.asked) != 1 || live.asked[0] != "c1" {
		t.Fatalf("asked %v", live.asked)
	}
}

func TestADisabledLiveModelIsNotListed(t *testing.T) {
	r := newRig(t)
	r.conns.list = []repository.Connection{conn("c1", "alpha", `{"apiKey":"k"}`)}
	r.kv.disabled["al"] = []string{"a-new"}
	r.c.Live = &fakeLive{lists: map[string][]string{"alpha": {"a-new"}}}
	if got := r.ids(anyone); has(got, "al/a-new") {
		t.Fatalf("%v", got)
	}
}

func TestALiveIdThatIsNotFitToListIsDropped(t *testing.T) {
	r := newRig(t)
	r.conns.list = []repository.Connection{conn("c1", "alpha", `{"apiKey":"k"}`)}
	r.c.Live = &fakeLive{lists: map[string][]string{"alpha": {"ok-new", "bad\x07id", string(make([]byte, 300))}}}
	if got := r.ids(anyone); !has(got, "al/a1", "al/a2", "al/ok-new") || len(got) != 3 {
		t.Fatalf("%v", got)
	}
}

func TestAddLiveAppendsOnlyTheIdsTheRowsLackAndEachOnce(t *testing.T) {
	got := AddLive([]Model{{ID: "a", Source: "builtin"}}, []string{"a", "b", "b", "c"})
	if len(got) != 3 || got[0].Source != "builtin" || got[1].ID != "b" || got[1].Source != "live" || got[2].ID != "c" {
		t.Fatalf("%+v", got)
	}
	if n := len(AddLive(nil, []string{"x", "x"})); n != 1 {
		t.Fatalf("a repeated id was listed %d times", n)
	}
}

func TestADisabledAccountIsNeverAskedForItsList(t *testing.T) {
	r := newRig(t)
	off := conn("c1", "alpha", `{"apiKey":"k"}`)
	off.IsActive = false
	r.conns.list = []repository.Connection{off}
	live := &fakeLive{lists: map[string][]string{"alpha": {"a-new"}}}
	r.c.Live = live
	r.ids(anyone)
	if len(live.asked) != 0 {
		t.Fatalf("a disabled account was asked: %v", live.asked)
	}
}

func TestASavedProviderListJoinsTheStaticRows(t *testing.T) {
	r := newRig(t)
	r.conns.list = []repository.Connection{conn("c1", "alpha", `{"apiKey":"k"}`)}
	r.kv.scopes[repository.ScopeProviderModels] = map[string]string{
		"alpha": `{"provider":"alpha","models":[{"id":"a1"},{"id":"saved-new"}],"syncedAt":1}`,
	}
	if got := r.ids(anyone); !has(got, "al/a1", "al/a2", "al/saved-new") || len(got) != 3 {
		t.Fatalf("%v", got)
	}
}

func TestASavedListThatIsNotTheProvidersShapeIsIgnored(t *testing.T) {
	r := newRig(t)
	r.conns.list = []repository.Connection{conn("c1", "alpha", `{"apiKey":"k"}`)}
	r.kv.scopes[repository.ScopeProviderModels] = map[string]string{
		"alpha": `{"provider":"other","models":[{"id":"x"}]}`,
	}
	if got := r.ids(anyone); has(got, "al/x") || len(got) != 2 {
		t.Fatalf("%v", got)
	}
}

func TestAProviderSwitchedOffWithAStarListsNothing(t *testing.T) {
	r := newRig(t)
	r.conns.list = []repository.Connection{conn("c1", "alpha", `{"apiKey":"k"}`), conn("c2", "codex", `{"apiKey":"k"}`)}
	r.kv.disabled["al"] = []string{"*"}
	got := r.ids(anyone)
	if has(got, "al/a1", "al/a2") || !has(got, "cx/gpt-a") {
		t.Fatalf("%v", got)
	}
}
