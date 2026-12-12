package account

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/document"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
)

type rig struct {
	st   *store.Store
	sel  *Selector
	rep  *Reporter
	log  *tests.Log
	now  time.Time
	mu   sync.Mutex
	conf string
}

func (r *rig) clock() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }

func (r *rig) advance(d time.Duration) { r.mu.Lock(); r.now = r.now.Add(d); r.mu.Unlock() }

type settingsFn func(context.Context) (document.Doc, error)

func (f settingsFn) Effective(ctx context.Context) (document.Doc, error) { return f(ctx) }

func newRig(t *testing.T, settings string) *rig {
	t.Helper()
	st := store.Migrated(t)
	r := &rig{st: st, log: &tests.Log{}, now: time.Now().UTC().Truncate(time.Millisecond), conf: settings}
	src := settingsFn(func(context.Context) (document.Doc, error) { return document.From(r.conf), nil })
	r.sel = NewSelector(SelectorOptions{Conns: st.Connections(), Settings: src, Log: r.log, Now: r.clock})
	r.rep = NewReporter(st.Connections(), r.log, r.clock)
	return r
}

func (r *rig) add(t *testing.T, provider, name string, fields map[string]string) repository.Connection {
	t.Helper()
	if fields == nil {
		fields = map[string]string{"apiKey": `"k"`}
	}
	psd := fields["providerSpecificData"]
	delete(fields, "providerSpecificData")
	c, err := r.st.Connections().Create(context.Background(), repository.ConnInput{Provider: provider, AuthType: "apikey", Name: name, Fields: fields, PSD: psd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (r *rig) get(t *testing.T, id string) repository.Connection {
	t.Helper()
	c, ok, err := r.st.Connections().Get(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("get %s: %v %v", id, ok, err)
	}
	return c
}

func (r *rig) pick(t *testing.T, req Request) repository.Connection {
	t.Helper()
	sel, err := r.sel.Select(context.Background(), req)
	if err != nil {
		t.Fatalf("select: %v", err)
	}
	return sel.Conn
}

func (r *rig) fail(t *testing.T, id string, status int, text string) Outcome {
	t.Helper()
	out, err := r.rep.Fail(context.Background(), FailInput{ConnID: id, Provider: "p", Model: "m", Status: status, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestFillFirstUsesPriorityOrderAndWritesNothing(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	r.add(t, "p", "b", nil)
	before := r.get(t, a.ID).Data
	for range 3 {
		if got := r.pick(t, Request{Provider: "p", Model: "m"}); got.ID != a.ID {
			t.Fatalf("picked %s", got.Name)
		}
	}
	if r.get(t, a.ID).Data != before {
		t.Fatal("fill-first wrote the row")
	}
}

func TestOtherProvidersAndInactiveRowsAreNotCandidates(t *testing.T) {
	r := newRig(t, `{}`)
	inactive := false
	off := r.add(t, "p", "off", nil)
	r.add(t, "q", "other", nil)
	on := r.add(t, "p", "on", nil)
	if _, err := r.st.Connections().Update(context.Background(), off.ID, repository.ConnPatch{IsActive: &inactive}); err != nil {
		t.Fatal(err)
	}
	if got := r.pick(t, Request{Provider: "p"}); got.ID != on.ID {
		t.Fatalf("picked %s", got.Name)
	}
	if _, err := r.sel.Select(context.Background(), Request{Provider: "nobody"}); !errors.Is(err, ErrNoConnections) {
		t.Fatalf("err %v", err)
	}
}

func TestExcludeSkipsTriedConnections(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	b := r.add(t, "p", "b", nil)
	if got := r.pick(t, Request{Provider: "p", Exclude: map[string]bool{a.ID: true}}); got.ID != b.ID {
		t.Fatalf("picked %s", got.Name)
	}
	_, err := r.sel.Select(context.Background(), Request{Provider: "p", Exclude: map[string]bool{a.ID: true, b.ID: true}})
	if !errors.Is(err, ErrNoConnections) {
		t.Fatalf("err %v", err)
	}
}

func TestAnExpiredConnectionIsNeverSelected(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "dead", map[string]string{"apiKey": `"k"`, "testStatus": `"expired"`})
	b := r.add(t, "p", "live", nil)
	if got := r.pick(t, Request{Provider: "p"}); got.ID != b.ID {
		t.Fatalf("picked %s", got.Name)
	}
	_, err := r.sel.Select(context.Background(), Request{Provider: "p", Exclude: map[string]bool{b.ID: true}})
	if !errors.Is(err, ErrNoConnections) {
		t.Fatalf("an expired connection was the last resort: %v", err)
	}
	_ = a
}

func TestCodexEnabledModelsListFiltersAccounts(t *testing.T) {
	r := newRig(t, `{}`)
	psd := func(models string) map[string]string {
		return map[string]string{"apiKey": `"k"`, "providerSpecificData": `{"enabledModels":` + models + `}`}
	}
	only := r.add(t, "codex", "only-a", psd(`["gpt-a"]`))
	any := r.add(t, "codex", "any", psd(`[]`))
	none := r.add(t, "codex", "unset", nil)
	if got := r.pick(t, Request{Provider: "codex", RequestedModel: "gpt-a"}); got.ID != only.ID {
		t.Errorf("listed model: %s", got.Name)
	}
	if got := r.pick(t, Request{Provider: "codex", RequestedModel: "gpt-b"}); got.ID != any.ID {
		t.Errorf("unlisted model: %s", got.Name)
	}
	if got := r.pick(t, Request{Provider: "codex", RequestedModel: "gpt-b", Exclude: map[string]bool{any.ID: true}}); got.ID != none.ID {
		t.Errorf("unset list: %s", got.Name)
	}
	// the list is Codex-only
	r.add(t, "other", "o", psd(`["x"]`))
	if got := r.pick(t, Request{Provider: "other", RequestedModel: "y"}); got.Name != "o" {
		t.Errorf("another provider was filtered: %s", got.Name)
	}
}

func TestPreferPinsAnAvailableConnectionOnly(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	b := r.add(t, "p", "b", nil)
	before := r.get(t, b.ID).Data
	if got := r.pick(t, Request{Provider: "p", Model: "m", Prefer: b.ID}); got.ID != b.ID {
		t.Fatalf("the pin was ignored: %s", got.Name)
	}
	if r.get(t, b.ID).Data != before {
		t.Fatal("a pinned pick wrote the row")
	}
	r.fail(t, b.ID, 429, "")
	if got := r.pick(t, Request{Provider: "p", Model: "m", Prefer: b.ID}); got.ID != a.ID {
		t.Fatalf("a locked pin won: %s", got.Name)
	}
	if got := r.pick(t, Request{Provider: "p", Model: "m", Prefer: "no-such-id"}); got.ID != a.ID {
		t.Fatalf("an unknown pin: %s", got.Name)
	}
	if got := r.pick(t, Request{Provider: "p", Model: "other-model", Prefer: b.ID}); got.ID != b.ID {
		t.Fatalf("a lock on another model blocked the pin: %s", got.Name)
	}
}

func TestRoundRobinStaysThenRotates(t *testing.T) {
	r := newRig(t, `{"fallbackStrategy":"round-robin","stickyRoundRobinLimit":2}`)
	a := r.add(t, "p", "a", nil)
	b := r.add(t, "p", "b", nil)
	c := r.add(t, "p", "c", nil)
	var got []string
	for range 7 {
		got = append(got, r.pick(t, Request{Provider: "p", Model: "m"}).Name)
		r.advance(time.Millisecond)
	}
	want := []string{"a", "a", "b", "b", "c", "c", "a"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%v, want %v", got, want)
	}
	if n, _ := r.get(t, c.ID).Doc().GetInt("consecutiveUseCount"); n != 2 {
		t.Errorf("count persisted as %d", n)
	}
	_, _ = a, b
}

func TestAPeekNamesTheAccountWithoutRecordingTheUse(t *testing.T) {
	r := newRig(t, `{"fallbackStrategy":"round-robin","stickyRoundRobinLimit":2}`)
	a := r.add(t, "p", "a", nil)
	r.add(t, "p", "b", nil)
	req := Request{Provider: "p", Model: "m"}
	first, err := r.sel.Peek(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.sel.Peek(context.Background(), req)
	if err != nil || second.Conn.ID != first.Conn.ID {
		t.Fatalf("two peeks answered %q then %q (%v)", first.Conn.Name, second.Conn.Name, err)
	}
	if _, ok := r.get(t, a.ID).Doc().GetString("lastUsedAt"); ok {
		t.Fatal("a peek recorded a use")
	}
	if n, _ := r.get(t, a.ID).Doc().GetInt("consecutiveUseCount"); n != 0 {
		t.Fatalf("a peek moved the rotation count to %d", n)
	}
	if got := r.pick(t, req).Name; got != first.Conn.Name {
		t.Fatalf("the next pick chose %q, but the peek named %q", got, first.Conn.Name)
	}
	// The sticky branch reads the count and the time too, and must raise neither.
	r.advance(time.Millisecond)
	used, _ := r.get(t, a.ID).Doc().GetString("lastUsedAt")
	third, err := r.sel.Peek(context.Background(), req)
	if err != nil || third.Conn.ID != a.ID {
		t.Fatalf("the sticky peek answered %q (%v)", third.Conn.Name, err)
	}
	if after, _ := r.get(t, a.ID).Doc().GetString("lastUsedAt"); after != used {
		t.Fatal("a peek moved the last use")
	}
	if n, _ := r.get(t, a.ID).Doc().GetInt("consecutiveUseCount"); n != 1 {
		t.Fatalf("a peek moved the rotation count to %d", n)
	}
}

// The provider lock orders the writes of a round-robin pick; a peek writes
// nothing, so a refused request does not queue behind real picks.
func TestAPeekDoesNotWaitForTheProviderLock(t *testing.T) {
	r := newRig(t, `{"fallbackStrategy":"round-robin","stickyRoundRobinLimit":2}`)
	r.add(t, "p", "a", nil)
	lock := r.sel.providerLock("p")
	lock <- struct{}{}
	defer func() { <-lock }()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := r.sel.Peek(ctx, Request{Provider: "p", Model: "m"}); err != nil {
		t.Fatalf("a peek waited for a lock it does not need: %v", err)
	}
}

func TestRoundRobinSurvivesAFreshSelector(t *testing.T) {
	r := newRig(t, `{"fallbackStrategy":"round-robin","stickyRoundRobinLimit":3}`)
	r.add(t, "p", "a", nil)
	r.add(t, "p", "b", nil)
	if got := r.pick(t, Request{Provider: "p"}).Name; got != "a" {
		t.Fatal(got)
	}
	r.advance(time.Millisecond)
	fresh := NewSelector(SelectorOptions{Conns: r.st.Connections(), Settings: settingsFn(func(context.Context) (document.Doc, error) { return document.From(r.conf), nil }), Now: r.clock})
	sel, err := fresh.Select(context.Background(), Request{Provider: "p"})
	if err != nil || sel.Conn.Name != "a" {
		t.Fatalf("a restart lost the rotation state: %v %v", sel.Conn.Name, err)
	}
}

func TestRoundRobinNeverUsedGoesFirstAndTiesFollowPriority(t *testing.T) {
	r := newRig(t, `{"fallbackStrategy":"round-robin","stickyRoundRobinLimit":1}`)
	r.add(t, "p", "a", nil)
	r.add(t, "p", "b", nil)
	r.add(t, "p", "c", nil)
	if got := r.pick(t, Request{Provider: "p"}).Name; got != "a" {
		t.Fatalf("first pick %s", got)
	}
	r.advance(time.Millisecond)
	if got := r.pick(t, Request{Provider: "p"}).Name; got != "b" {
		t.Fatalf("a never-used connection did not go next: %s", got)
	}
}

func TestTwoUsesInOneMillisecondStillOrder(t *testing.T) {
	r := newRig(t, `{"fallbackStrategy":"round-robin","stickyRoundRobinLimit":1}`)
	r.add(t, "p", "a", nil)
	r.add(t, "p", "b", nil)
	var got []string
	for range 4 { // the clock never moves
		got = append(got, r.pick(t, Request{Provider: "p"}).Name)
	}
	if fmt.Sprint(got) != "[a b a b]" {
		t.Fatalf("%v: uses in the same millisecond did not order", got)
	}
}

// The use happened whether or not the caller is still waiting for its answer.
func TestAUseIsRecordedEvenWhenTheCallerHasGone(t *testing.T) {
	r := newRig(t, `{"fallbackStrategy":"round-robin"}`)
	c := r.add(t, "p", "a", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.sel.recordUse(ctx, c, true, r.clock())
	if _, ok := r.get(t, c.ID).Doc().GetString("lastUsedAt"); !ok {
		t.Fatal("the use of a connection was not recorded because its caller left")
	}
}

func TestStickyLimitReading(t *testing.T) {
	cases := map[string]struct {
		settings string
		want     int
	}{
		"default":                        {`{}`, 3},
		"global number":                  {`{"stickyRoundRobinLimit":5}`, 5},
		"global string":                  {`{"stickyRoundRobinLimit":"4"}`, 4},
		"zero falls through":             {`{"stickyRoundRobinLimit":0}`, 3},
		"negative falls through":         {`{"stickyRoundRobinLimit":-2}`, 3},
		"unparsable falls through":       {`{"stickyRoundRobinLimit":"many"}`, 3},
		"provider wins":                  {`{"stickyRoundRobinLimit":5,"providerStrategies":{"p":{"stickyRoundRobinLimit":2}}}`, 2},
		"provider zero falls to global":  {`{"stickyRoundRobinLimit":5,"providerStrategies":{"p":{"stickyRoundRobinLimit":0}}}`, 5},
		"dotted provider id":             {`{"providerStrategies":{"a.b":{"stickyRoundRobinLimit":7}}}`, 3},
		"global off ignores its limit":   {`{"routingEnabled":false,"stickyRoundRobinLimit":5}`, 3},
		"provider wins while global off": {`{"routingEnabled":false,"stickyRoundRobinLimit":5,"providerStrategies":{"p":{"stickyRoundRobinLimit":2}}}`, 2},
	}
	for name, c := range cases {
		prov := "p"
		if name == "dotted provider id" {
			prov = "a.b"
			c.want = 7
		}
		if got := stickyLimit(document.From(c.settings), prov); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

func TestStrategyReading(t *testing.T) {
	for settings, want := range map[string]string{
		`{}`: "fill-first", `{"fallbackStrategy":"round-robin"}`: "round-robin", `{"fallbackStrategy":"surprise"}`: "fill-first",
		`{"fallbackStrategy":"least-busy"}`:                                                               "least-busy",
		`{"fallbackStrategy":"round-robin","providerStrategies":{"p":"least-busy"}}`:                      "least-busy",
		`{"providerStrategies":{"p":{"fallbackStrategy":"least-busy"}}}`:                                  "least-busy",
		`{"routingEnabled":false,"fallbackStrategy":"least-busy"}`:                                        "fill-first",
		`{"fallbackStrategy":"round-robin","providerStrategies":{"p":{"fallbackStrategy":"fill-first"}}}`: "fill-first",
		`{"providerStrategies":{"p":{"fallbackStrategy":"round-robin"}}}`:                                 "round-robin",
		`{"providerStrategies":{"p":{"fallbackStrategy":"nonsense"}},"fallbackStrategy":"round-robin"}`:   "fill-first",
		// The settings write accepts the bare word too, so the selector must read it.
		`{"providerStrategies":{"p":"round-robin"}}`:                                 "round-robin",
		`{"fallbackStrategy":"round-robin","providerStrategies":{"p":"fill-first"}}`: "fill-first",
		`{"providerStrategies":{"p":"nonsense"},"fallbackStrategy":"round-robin"}`:   "fill-first",
		// Global routing off leaves the provider's own entry alone.
		`{"routingEnabled":false,"fallbackStrategy":"round-robin"}`:                                       "fill-first",
		`{"routingEnabled":true,"fallbackStrategy":"round-robin"}`:                                        "round-robin",
		`{"routingEnabled":false,"providerStrategies":{"p":{"fallbackStrategy":"round-robin"}}}`:          "round-robin",
		`{"routingEnabled":false,"providerStrategies":{"p":"round-robin"}}`:                               "round-robin",
		`{"routingEnabled":false,"providerStrategies":{"p":"nonsense"},"fallbackStrategy":"round-robin"}`: "fill-first",
	} {
		if got := strategyFor(document.From(settings), "p"); got != want {
			t.Errorf("%s: %s, want %s", settings, got, want)
		}
	}
}

// The settings write refuses a name the selector does not act on, so a saved
// strategy is never a silent fill-first.
func TestKnownStrategyIsExactlyWhatTheSelectorActsOn(t *testing.T) {
	for name, want := range map[string]bool{
		"fill-first": true, "round-robin": true, "least-busy": true,
		"fallback": false, "smart": false, "fusion": false, "": false, "Round-Robin": false,
	} {
		if got := KnownStrategy(name); got != want {
			t.Errorf("KnownStrategy(%q) = %t, want %t", name, got, want)
		}
		if want && strategyFor(document.From(`{"fallbackStrategy":"`+name+`"}`), "p") != name {
			t.Errorf("%q is accepted but the selector does not act on it", name)
		}
	}
}

func TestAFailedSettingsReadIsAnErrorAndIsNotCached(t *testing.T) {
	r := newRig(t, `{}`)
	r.add(t, "p", "a", nil)
	fail := true
	r.sel = NewSelector(SelectorOptions{Conns: r.st.Connections(), Now: r.clock, Settings: settingsFn(func(context.Context) (document.Doc, error) {
		if fail {
			return document.Doc{}, errors.New("disk")
		}
		return document.From(`{}`), nil
	})})
	if _, err := r.sel.Select(context.Background(), Request{Provider: "p"}); err == nil {
		t.Fatal("a failed read became a guess")
	}
	fail = false
	if _, err := r.sel.Select(context.Background(), Request{Provider: "p"}); err != nil {
		t.Fatalf("the failure was cached: %v", err)
	}
}

func TestTheSettingsSnapshotRefreshesAtTheTTLAndOnInvalidate(t *testing.T) {
	r := newRig(t, `{}`)
	reads := 0
	cache := newSettingsCache(settingsFn(func(context.Context) (document.Doc, error) { reads++; return document.From(`{}`), nil }), r.clock)
	ctx := context.Background()
	for range 3 {
		_, _ = cache.get(ctx)
	}
	r.advance(SettingsTTL - time.Millisecond)
	_, _ = cache.get(ctx)
	if reads != 1 {
		t.Fatalf("%d reads before the TTL", reads)
	}
	r.advance(time.Millisecond)
	_, _ = cache.get(ctx)
	if reads != 2 {
		t.Fatalf("%d reads at the TTL", reads)
	}
	cache.drop()
	_, _ = cache.get(ctx)
	if reads != 3 {
		t.Fatalf("%d reads after drop", reads)
	}
}

func TestAllLockedGivesTheEarliestEndAndTheLeadError(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	b := r.add(t, "p", "b", nil)
	r.fail(t, a.ID, 401, "bad key a")
	r.fail(t, b.ID, 429, "slow down b")
	_, err := r.sel.Select(context.Background(), Request{Provider: "p", Model: "m"})
	var locked *AllLockedError
	if !errors.As(err, &locked) {
		t.Fatalf("err %v", err)
	}
	if want := r.now.Add(2 * time.Second); !locked.RetryAt.Equal(want) {
		t.Errorf("RetryAt %v, want %v", locked.RetryAt, want)
	}
	if locked.LastError != "slow down b" || locked.LastErrorCode != 429 || locked.Human != "reset after 2s" {
		t.Errorf("%+v", locked)
	}
	r.advance(3 * time.Second)
	if got := r.pick(t, Request{Provider: "p", Model: "m"}); got.ID != b.ID {
		t.Fatalf("b should be free again, got %s", got.Name)
	}
}

func TestALockOnAnotherModelDoesNotBlock(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	r.fail(t, a.ID, 429, "")
	if got := r.pick(t, Request{Provider: "p", Model: "other"}); got.ID != a.ID {
		t.Fatal("a lock on model m blocked model other")
	}
}

func TestACorruptRowIsSkippedAndNeverWritten(t *testing.T) {
	r := newRig(t, `{"fallbackStrategy":"round-robin"}`)
	bad := r.add(t, "p", "bad", nil)
	good := r.add(t, "p", "good", nil)
	if err := r.st.SQ.DB.Statement(`UPDATE "providerConnections" SET "data"='{"a":1,"a":2}' WHERE "id"=?`, bad.ID); err != nil {
		t.Fatal(err)
	}
	sel, err := r.sel.Select(context.Background(), Request{Provider: "p"})
	if err != nil || sel.Conn.ID != good.ID || sel.Skipped != 1 {
		t.Fatalf("%v %+v", err, sel)
	}
	if r.get(t, bad.ID).Data != `{"a":1,"a":2}` {
		t.Fatal("the corrupt row was rewritten")
	}
	_, err = r.sel.Select(context.Background(), Request{Provider: "p", Exclude: map[string]bool{good.ID: true}})
	if !errors.Is(err, ErrNoConnections) {
		t.Fatalf("a corrupt row was the last resort: %v", err)
	}
}

func TestACancelledContextFailsBeforeAnyRead(t *testing.T) {
	r := newRig(t, `{}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.sel.Select(ctx, Request{Provider: "p"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}

func TestSelectionIsSerializedPerProvider(t *testing.T) {
	r := newRig(t, `{"fallbackStrategy":"round-robin","stickyRoundRobinLimit":1000}`)
	r.add(t, "p", "a", nil)
	r.add(t, "p", "b", nil)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.sel.Select(context.Background(), Request{Provider: "p"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var total int64
	for _, c := range func() []repository.Connection {
		l, _ := r.st.Connections().List(context.Background(), repository.ConnFilter{Provider: "p"})
		return l
	}() {
		n, _ := c.Doc().GetInt("consecutiveUseCount")
		total += n
	}
	if total != 20 {
		t.Fatalf("counters add up to %d, want 20: concurrent picks raced", total)
	}
}

func TestADeclinedLockWritesNothingForARequestScopedError(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	before := r.get(t, a.ID)
	out := r.fail(t, a.ID, 400, "context too long")
	if out.Fallback || !out.RequestScoped {
		t.Fatalf("%+v", out)
	}
	after := r.get(t, a.ID)
	if before.Data != after.Data || before.UpdatedAt != after.UpdatedAt {
		t.Fatal("a request-scoped error wrote the row")
	}
}

func TestFailGrowsTheBackoffAndSucceedResetsIt(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	for i, want := range []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second} {
		r.fail(t, a.ID, 429, "")
		d := r.get(t, a.ID).Doc()
		until, _ := lockUntil(d, repository.LockKey("m"))
		if got := until.Sub(r.now); got != want {
			t.Errorf("failure %d: cooldown %v, want %v", i+1, got, want)
		}
		if lvl, _ := d.GetInt("backoffLevel"); int(lvl) != i+1 {
			t.Errorf("level %d", lvl)
		}
	}
	// the repository stamps failures with the wall clock, so "the request began
	// after the failure" is a real time after it
	started := time.Now().Add(time.Minute)
	if err := r.rep.Succeed(context.Background(), a.ID, "m", started); err != nil {
		t.Fatal(err)
	}
	d := r.get(t, a.ID).Doc()
	if lvl, _ := d.GetInt("backoffLevel"); lvl != 0 {
		t.Errorf("level after success %d", lvl)
	}
	if st, _ := d.GetString("testStatus"); st != "active" {
		t.Errorf("status %q", st)
	}
	if LockActive(d, "m", r.now) {
		t.Error("the lock survived a success")
	}
}

func TestAFixedCooldownBetweenTwo429sKeepsTheLevel(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	r.fail(t, a.ID, 429, "")
	r.fail(t, a.ID, 401, "")
	r.fail(t, a.ID, 429, "")
	if lvl, _ := r.get(t, a.ID).Doc().GetInt("backoffLevel"); lvl != 2 {
		t.Fatalf("level %d: the 401 reset the backoff", lvl)
	}
}

func TestConcurrentFailuresAllCount(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.rep.Fail(context.Background(), FailInput{ConnID: a.ID, Provider: "p", Model: "m", Status: 429}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if lvl, _ := r.get(t, a.ID).Doc().GetInt("backoffLevel"); lvl != 12 {
		t.Fatalf("level %d, want 12: the level was read outside the write", lvl)
	}
}

// The upstream's own message is what tells an operator why an account was
// locked, so it goes to the log as well as to the dashboard.
func TestTheUpstreamTextIsStoredAndLogged(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	r.fail(t, a.ID, 500, "upstream said the route is down")
	if last, _ := r.get(t, a.ID).Doc().GetString("lastError"); last == "" {
		t.Fatal("the dashboard has no error to show")
	}
	lines := r.log.Lines()
	for _, want := range []string{"account lock", "provider=p", "conn=" + a.ID, "status=500", "upstream said the route is down"} {
		if !anyLine(lines, want) {
			t.Errorf("no log line carries %q: %v", want, lines)
		}
	}
}

// A refusal of the request itself has its own line and still locks nothing.
func TestARequestScopedRefusalIsLoggedAndLocksNothing(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	if got := r.fail(t, a.ID, 400, "no such model"); got.Fallback || !got.RequestScoped {
		t.Fatalf("%+v", got)
	}
	d := r.get(t, a.ID).Doc()
	if v, _ := d.GetString("testStatus"); v == "unavailable" {
		t.Fatal("a request-scoped refusal locked the account")
	}
	if lvl, _ := d.GetInt("backoffLevel"); lvl != 0 {
		t.Fatalf("backoff level %d", lvl)
	}
	if !anyLine(r.log.Lines(), "no such model") {
		t.Fatalf("the refusal was not logged: %v", r.log.Lines())
	}
}

func anyLine(lines []string, sub string) bool {
	for _, line := range lines {
		if contains(line, sub) {
			return true
		}
	}
	return false
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func TestAccountWideLockBlocksEveryModel(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "github", "gh", nil)
	r.rep = NewReporter(r.st.Connections(), r.log, func() time.Time { return time.Date(2026, 3, 31, 23, 0, 0, 0, time.UTC) })
	r.now = time.Date(2026, 3, 31, 23, 0, 0, 0, time.UTC)
	if _, err := r.rep.Fail(context.Background(), FailInput{ConnID: a.ID, Provider: "github", Model: "gpt-5", Status: 402, Text: "You've reached your additional usage limit for your plan"}); err != nil {
		t.Fatal(err)
	}
	d := r.get(t, a.ID).Doc()
	if !LockActive(d, "some-other-model", r.now) {
		t.Fatalf("the account lock does not cover other models: %s", d.String())
	}
	if _, ok := d.GetString(repository.LockKey("gpt-5")); ok {
		t.Fatal("a per-model lock was written for an account-wide error")
	}
}

func TestSucceedKeepsAFailureNewerThanTheRequest(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	started := time.Now().Add(-time.Minute)
	r.fail(t, a.ID, 500, "boom")
	if err := r.rep.Succeed(context.Background(), a.ID, "m", started); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.get(t, a.ID).Doc().GetString("testStatus"); st != "unavailable" {
		t.Fatalf("an older success undid a newer failure: %q", st)
	}
}

func TestEmptyConnectionIDsAreIgnored(t *testing.T) {
	r := newRig(t, `{}`)
	if out, err := r.rep.Fail(context.Background(), FailInput{Status: 500}); err != nil || out.Fallback {
		t.Fatalf("%+v %v", out, err)
	}
	if err := r.rep.Succeed(context.Background(), "", "m", time.Time{}); err != nil {
		t.Fatal(err)
	}
}

var _ = dialect.Now

func TestOnlyExpiredAccountsAreReportedAsAllExpired(t *testing.T) {
	r := newRig(t, `{}`)
	r.add(t, "p", "dead1", map[string]string{"apiKey": `"k"`, "testStatus": `"expired"`})
	r.add(t, "p", "dead2", map[string]string{"apiKey": `"k"`, "testStatus": `"expired"`})
	_, err := r.sel.Select(context.Background(), Request{Provider: "p"})
	if !errors.Is(err, ErrAllExpired) || !errors.Is(err, ErrNoConnections) {
		t.Fatalf("err = %v", err)
	}
}

func TestAnExpiredAccountBesideALiveOneIsNotAllExpired(t *testing.T) {
	r := newRig(t, `{}`)
	r.add(t, "p", "dead", map[string]string{"apiKey": `"k"`, "testStatus": `"expired"`})
	live := r.add(t, "p", "live", nil)
	if got := r.pick(t, Request{Provider: "p"}); got.ID != live.ID {
		t.Fatalf("picked %s", got.Name)
	}
	_, err := r.sel.Select(context.Background(), Request{Provider: "p", Exclude: map[string]bool{live.ID: true}})
	if !errors.Is(err, ErrAllExpired) {
		t.Fatalf("with the live one tried, only the dead one is left: %v", err)
	}
}

func TestNothingAtAllIsNotAllExpired(t *testing.T) {
	r := newRig(t, `{}`)
	_, err := r.sel.Select(context.Background(), Request{Provider: "nobody"})
	if !errors.Is(err, ErrNoConnections) || errors.Is(err, ErrAllExpired) {
		t.Fatalf("err = %v", err)
	}
	live := r.add(t, "p", "live", nil)
	_, err = r.sel.Select(context.Background(), Request{Provider: "p", Exclude: map[string]bool{live.ID: true}})
	if !errors.Is(err, ErrNoConnections) || errors.Is(err, ErrAllExpired) {
		t.Fatalf("an excluded live account is not an expired one: %v", err)
	}
}

func TestAHeldConnectionIsSkippedAndTheOtherServes(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "antigravity", "a", nil)
	b := r.add(t, "antigravity", "b", nil)
	until := r.now.Add(time.Hour)
	hold := func(id string) (time.Time, bool) { return until, id == a.ID }
	for range 6 {
		if got := r.pick(t, Request{Provider: "antigravity", Model: "m", Hold: hold}); got.ID != b.ID {
			t.Fatalf("a held connection was chosen: %s", got.ID)
		}
	}
}

func TestEveryConnectionHeldReportsTheEarliestFreeTime(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "antigravity", "a", nil)
	b := r.add(t, "antigravity", "b", nil)
	soon, late := r.now.Add(10*time.Minute), r.now.Add(2*time.Hour)
	hold := func(id string) (time.Time, bool) {
		if id == a.ID {
			return late, true
		}
		return soon, id == b.ID
	}
	_, err := r.sel.Select(context.Background(), Request{Provider: "antigravity", Model: "m", Hold: hold})
	var locked *AllLockedError
	if !errors.As(err, &locked) || !locked.RetryAt.Equal(soon) {
		t.Fatalf("%v", err)
	}
}

func TestAHoldThatHasEndedOrNoHoldChangesNothing(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "antigravity", "a", nil)
	past := func(string) (time.Time, bool) { return r.now.Add(-time.Second), true }
	if got := r.pick(t, Request{Provider: "antigravity", Model: "m", Hold: past}); got.ID != a.ID {
		t.Fatal("an ended hold still skipped the connection")
	}
	if got := r.pick(t, Request{Provider: "antigravity", Model: "m"}); got.ID != a.ID {
		t.Fatal("no hold changed the pick")
	}
}

func TestALockedConnectionIsReportedByItsLockWhateverTheHoldSays(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "antigravity", "a", nil)
	reset := r.now.Add(3 * time.Hour)
	if _, err := r.rep.Fail(context.Background(), FailInput{ConnID: a.ID, Provider: "antigravity", Model: "m", Status: 429, Text: "x", ResetAt: reset}); err != nil {
		t.Fatal(err)
	}
	_, err := r.sel.Select(context.Background(), Request{Provider: "antigravity", Model: "m", Hold: func(string) (time.Time, bool) { return r.now.Add(5 * time.Minute), true }})
	var locked *AllLockedError
	if !errors.As(err, &locked) || !locked.RetryAt.Equal(reset) {
		t.Fatalf("%v", err)
	}
}

// A second gateway on the same database has its own selector and its own
// reporter: a lock one writes is the other's to honour, because the lock lives
// in the row and not in either process. Run against PostgreSQL by make test-pg.
func TestALockOneGatewayWritesHoldsOnAnotherOnTheSameDatabase(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	b := r.add(t, "p", "b", nil)

	other := NewSelector(SelectorOptions{Conns: r.st.Connections(), Settings: settingsFn(func(context.Context) (document.Doc, error) { return document.From(r.conf), nil }), Now: r.clock})
	r.fail(t, a.ID, 429, "slow down")

	sel, err := other.Select(context.Background(), Request{Provider: "p", Model: "m"})
	if err != nil || sel.Conn.ID != b.ID {
		t.Fatalf("the second gateway used the account the first locked: %v %v", sel.Conn.Name, err)
	}
	r.advance(5 * time.Second)
	sel, err = other.Select(context.Background(), Request{Provider: "p", Model: "m"})
	if err != nil || sel.Conn.ID != a.ID {
		t.Fatalf("the lock did not end on the second gateway: %v %v", sel.Conn.Name, err)
	}
}

func TestTwoGatewaysFailingOneAccountAtOnceLeaveOneConsistentLock(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	second := NewReporter(r.st.Connections(), r.log, r.clock)
	var wg sync.WaitGroup
	for _, rep := range []*Reporter{r.rep, second} {
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = rep.Fail(context.Background(), FailInput{ConnID: a.ID, Provider: "p", Model: "m", Status: 429, Text: "slow"})
			}()
		}
	}
	wg.Wait()
	got := r.get(t, a.ID)
	if !strings.Contains(got.Data, "modelLock_m") {
		t.Fatalf("no lock was written: %s", got.Data)
	}
	if _, err := r.sel.Select(context.Background(), Request{Provider: "p", Model: "m"}); err == nil {
		t.Fatal("the only account is still selectable after twelve failures")
	}
}

// Two rows can carry different offsets, so the rotation must order by the
// instant a timestamp names and not by its bytes.
func TestByLastUseOrdersByInstantNotBytes(t *testing.T) {
	mk := func(id, at string) repository.Connection {
		return repository.Connection{ID: id, Data: `{"lastUsedAt":"` + at + `"}`}
	}
	early := mk("early", "2026-10-29T14:00:00.000+07:00") // 07:00Z
	late := mk("late", "2026-10-29T08:00:00.000Z")        // 08:00Z

	if got := byLastUse([]repository.Connection{late, early}, false); got[0].ID != "early" {
		t.Fatalf("least recent first = %s, want early", got[0].ID)
	}
	if got := byLastUse([]repository.Connection{early, late}, true); got[0].ID != "late" {
		t.Fatalf("most recent first = %s, want late", got[0].ID)
	}
}

func (r *rig) addOAuth(t *testing.T, provider, name string) repository.Connection {
	t.Helper()
	c, err := r.st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: provider, AuthType: "oauth", Name: name, Fields: map[string]string{"accessToken": `"t"`},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A service that bills a key and has no login of its own (xAI speech) must never
// be served by a login that happens to belong to the same provider.
func TestAnAuthTypeRequestSkipsEveryOtherKindOfConnection(t *testing.T) {
	r := newRig(t, `{}`)
	login := r.addOAuth(t, "p", "login")
	key := r.add(t, "p", "key", nil)
	if got := r.pick(t, Request{Provider: "p"}); got.ID != login.ID {
		t.Fatalf("without a restriction the first by priority serves: %s", got.Name)
	}
	if got := r.pick(t, Request{Provider: "p", AuthType: "apikey"}); got.ID != key.ID {
		t.Fatalf("an apikey request was served by %s", got.Name)
	}
	if got := r.pick(t, Request{Provider: "p", AuthType: "oauth"}); got.ID != login.ID {
		t.Fatalf("an oauth request was served by %s", got.Name)
	}
}

func TestAnAuthTypeRequestWithOnlyOtherKindsFindsNoConnection(t *testing.T) {
	r := newRig(t, `{}`)
	r.addOAuth(t, "p", "login")
	if _, err := r.sel.Select(context.Background(), Request{Provider: "p", AuthType: "apikey"}); !errors.Is(err, ErrNoConnections) {
		t.Fatalf("err %v, want no connections: a login must not answer for a key", err)
	}
}

func TestAnAuthTypeRequestAlsoRestrictsAPeek(t *testing.T) {
	r := newRig(t, `{}`)
	r.addOAuth(t, "p", "login")
	key := r.add(t, "p", "key", nil)
	sel, err := r.sel.Peek(context.Background(), Request{Provider: "p", AuthType: "apikey"})
	if err != nil || sel.Conn.ID != key.ID {
		t.Fatalf("%v %s", err, sel.Conn.Name)
	}
}

// A serving account does not hide the locked ones: the caller may ask the
// provider whether their limit is still real, in the background.
func TestASelectionThatServesStillNamesTheLockedAccounts(t *testing.T) {
	r := newRig(t, `{}`)
	a := r.add(t, "p", "a", nil)
	b := r.add(t, "p", "b", nil)
	r.fail(t, a.ID, 429, "slow down a")
	sel, err := r.sel.Select(context.Background(), Request{Provider: "p", Model: "m"})
	if err != nil || sel.Conn.ID != b.ID {
		t.Fatalf("%v %v", sel.Conn.ID, err)
	}
	if len(sel.Locked) != 1 || sel.Locked[0].ID != a.ID {
		t.Fatalf("locked %+v", sel.Locked)
	}
}
