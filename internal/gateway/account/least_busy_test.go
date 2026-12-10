package account

import (
	"context"
	"sync"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/store/document"
)

// load is a counting Load: Start raises an account's count and its release
// lowers it, like the real table.
type load struct {
	mu     sync.Mutex
	counts map[string]int
	starts int
}

func newLoad(counts map[string]int) *load { return &load{counts: counts} }

func (l *load) InFlight(id string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.counts[id]
}

func (l *load) Start(_, _, id string) func(bool) {
	l.mu.Lock()
	l.counts[id]++
	l.starts++
	l.mu.Unlock()
	var once sync.Once
	return func(bool) {
		once.Do(func() {
			l.mu.Lock()
			l.counts[id]--
			l.mu.Unlock()
		})
	}
}

func withLoad(r *rig, l Load) *rig {
	src := settingsFn(func(context.Context) (document.Doc, error) { return document.From(r.conf), nil })
	r.sel = NewSelector(SelectorOptions{Conns: r.st.Connections(), Settings: src, Load: l, Log: r.log, Now: r.clock})
	return r
}

func leastRig(t *testing.T, l Load) *rig {
	t.Helper()
	return withLoad(newRig(t, `{"fallbackStrategy":"least-busy"}`), l)
}

func TestLeastBusyPicksTheAccountServingFewest(t *testing.T) {
	l := newLoad(map[string]int{})
	r := leastRig(t, l)
	a := r.add(t, "p", "a", nil)
	b := r.add(t, "p", "b", nil)
	c := r.add(t, "p", "c", nil)
	l.counts[a.ID], l.counts[b.ID], l.counts[c.ID] = 2, 0, 1
	if got := r.pick(t, Request{Provider: "p", Model: "m"}); got.ID != b.ID {
		t.Fatalf("picked %s, want the idle one", got.Name)
	}
}

func TestLeastBusySkipsLockedExcludedAndExpiredAccounts(t *testing.T) {
	l := newLoad(map[string]int{})
	r := leastRig(t, l)
	locked := r.add(t, "p", "locked", nil)
	excluded := r.add(t, "p", "excluded", nil)
	dead := r.add(t, "p", "dead", map[string]string{"apiKey": `"k"`, "testStatus": `"expired"`})
	busy := r.add(t, "p", "busy", nil)
	r.fail(t, locked.ID, 429, "")
	l.counts[busy.ID] = 5
	got := r.pick(t, Request{Provider: "p", Model: "m", Exclude: map[string]bool{excluded.ID: true}})
	if got.ID != busy.ID {
		t.Fatalf("picked %s (dead %s): the only usable account is the busy one", got.Name, dead.Name)
	}
}

func TestLeastBusyTiesGoToTheLeastRecentlyPicked(t *testing.T) {
	l := newLoad(map[string]int{})
	r := leastRig(t, l)
	ids := []string{r.add(t, "p", "a", nil).ID, r.add(t, "p", "b", nil).ID, r.add(t, "p", "c", nil).ID}
	var got []string
	for range 4 {
		sel, err := r.sel.Select(context.Background(), Request{Provider: "p", Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		sel.Release(false)
		got = append(got, sel.Conn.ID)
	}
	want := []string{ids[0], ids[1], ids[2], ids[0]}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("pick %d was %s, want %s: idle accounts must take turns", i, got[i], want[i])
		}
	}
}

func TestLeastBusyClaimsTheSlotInsideThePick(t *testing.T) {
	l := newLoad(map[string]int{})
	r := leastRig(t, l)
	const n = 6
	for i := 0; i < n; i++ {
		r.add(t, "p", string(rune('a'+i)), nil)
	}
	var wg sync.WaitGroup
	picked := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sel, err := r.sel.Select(context.Background(), Request{Provider: "p", Model: "m"})
			if err != nil {
				t.Error(err)
				return
			}
			picked <- sel.Conn.ID
		}()
	}
	wg.Wait()
	close(picked)
	seen := map[string]bool{}
	for id := range picked {
		seen[id] = true
	}
	if len(seen) != n {
		t.Fatalf("a burst of %d picks reached %d accounts: the count was read before the slot was claimed", n, len(seen))
	}
}

func TestAPeekUnderLeastBusyClaimsNothingAndKeepsTheTurn(t *testing.T) {
	l := newLoad(map[string]int{})
	r := leastRig(t, l)
	a := r.add(t, "p", "a", nil)
	r.add(t, "p", "b", nil)
	for range 3 {
		sel, err := r.sel.Peek(context.Background(), Request{Provider: "p", Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		if sel.Conn.ID != a.ID || sel.Release != nil {
			t.Fatalf("a peek moved: %s %v", sel.Conn.Name, sel.Release != nil)
		}
	}
	if l.starts != 0 {
		t.Fatalf("a peek claimed %d slots", l.starts)
	}
}

func TestLeastBusyWithNoLoadStillTakesTurns(t *testing.T) {
	r := leastRig(t, nil)
	a := r.add(t, "p", "a", nil)
	b := r.add(t, "p", "b", nil)
	first := r.pick(t, Request{Provider: "p", Model: "m"})
	second := r.pick(t, Request{Provider: "p", Model: "m"})
	if first.ID != a.ID || second.ID != b.ID {
		t.Fatalf("%s then %s", first.Name, second.Name)
	}
}

func TestOtherStrategiesClaimNoSlot(t *testing.T) {
	for _, conf := range []string{`{}`, `{"fallbackStrategy":"round-robin"}`} {
		l := newLoad(map[string]int{})
		r := withLoad(newRig(t, conf), l)
		r.add(t, "p", "a", nil)
		sel, err := r.sel.Select(context.Background(), Request{Provider: "p", Model: "m"})
		if err != nil || sel.Release != nil || l.starts != 0 {
			t.Fatalf("%s: err %v release %v starts %d", conf, err, sel.Release != nil, l.starts)
		}
	}
}
