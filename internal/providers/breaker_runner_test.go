package providers

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/gateway/health"
	"github.com/dimaskiddo/rllmx/internal/gateway/probe"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests/store"
)

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func halfOpen(provider, model string) health.Breaker {
	return health.Breaker{Provider: provider, Model: model, State: health.HalfOpen}
}

func conn(id, provider string, active bool, data string) repository.Connection {
	return repository.Connection{ID: id, Provider: provider, IsActive: active, Data: data}
}

func TestOnlyAHalfOpenModelGetsATrial(t *testing.T) {
	open := []health.Breaker{
		{Provider: "a", Model: "m1", State: health.Open, RetryAfterSec: 30},
		halfOpen("a", "m2"),
	}
	jobs := dueChecks(open, []repository.Connection{conn("c1", "a", true, `{}`)}, map[string]time.Time{}, epoch)
	if len(jobs) != 1 || jobs[0].model != "m2" || jobs[0].conn.ID != "c1" {
		t.Fatalf("%+v", jobs)
	}
}

func TestAModelIsTriedOncePerGap(t *testing.T) {
	last := map[string]time.Time{}
	conns := []repository.Connection{conn("c1", "a", true, `{}`)}
	open := []health.Breaker{halfOpen("a", "m1")}
	if jobs := dueChecks(open, conns, last, epoch); len(jobs) != 1 {
		t.Fatalf("%d trials on the first tick", len(jobs))
	}
	if jobs := dueChecks(open, conns, last, epoch.Add(breakerGap-time.Second)); len(jobs) != 0 {
		t.Fatalf("%d trials inside the gap", len(jobs))
	}
	if jobs := dueChecks(open, conns, last, epoch.Add(breakerGap)); len(jobs) != 1 {
		t.Fatalf("%d trials after the gap", len(jobs))
	}
}

func TestATrialSkipsAConnectionThatCannotServeTheModel(t *testing.T) {
	lock := dialect.FormatTimestamp(epoch.Add(time.Hour))
	conns := []repository.Connection{
		conn("off", "a", false, `{}`),
		conn("bad", "a", true, `{}`),
		conn("locked", "a", true, `{"`+repository.LockKey("m1")+`":"`+lock+`"}`),
		conn("other", "b", true, `{}`),
		conn("good", "a", true, `{}`),
	}
	conns[1].Corrupt = true
	jobs := dueChecks([]health.Breaker{halfOpen("a", "m1")}, conns, map[string]time.Time{}, epoch)
	if len(jobs) != 1 || jobs[0].conn.ID != "good" {
		t.Fatalf("%+v", jobs)
	}
}

func TestAModelWithNoUsableConnectionIsLeftToTraffic(t *testing.T) {
	last := map[string]time.Time{}
	jobs := dueChecks([]health.Breaker{halfOpen("a", "m1")}, []repository.Connection{conn("c", "b", true, `{}`)}, last, epoch)
	if len(jobs) != 0 || len(last) != 0 {
		t.Fatalf("a trial was planned with no connection: %+v %v", jobs, last)
	}
}

func TestATickStartsAtMostEightTrials(t *testing.T) {
	var open []health.Breaker
	for i := range 20 {
		open = append(open, halfOpen("a", "m"+strconv.Itoa(i)))
	}
	jobs := dueChecks(open, []repository.Connection{conn("c1", "a", true, `{}`)}, map[string]time.Time{}, epoch)
	if len(jobs) != breakerPerTick {
		t.Fatalf("%d trials, want %d", len(jobs), breakerPerTick)
	}
}

func TestTheRunnerForgetsAModelWhoseBreakerClosed(t *testing.T) {
	r := &breakerRunner{last: map[string]time.Time{"a\x00m1": epoch, "a\x00m2": epoch}}
	r.forgetGone([]health.Breaker{halfOpen("a", "m2")})
	if len(r.last) != 1 || r.last["a\x00m2"].IsZero() {
		t.Fatalf("%v", r.last)
	}
}

type fakeChecker struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeChecker) Check(_ context.Context, c repository.Connection, model string) probe.Result {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c.ID+"/"+model)
	return probe.Result{OK: true}
}

// A tick reads the connections from the store, trials the half-open model and
// leaves a breaker that is still open alone.
func TestATickTriesAHalfOpenModelThroughItsConnection(t *testing.T) {
	st := store.Migrated(t)
	ctx := context.Background()
	created, err := st.Connections().Create(ctx, repository.ConnInput{
		Provider: "openai", AuthType: "apikey", Name: "k1", Fields: map[string]string{"apiKey": `"k1"`},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	clock := epoch
	tr := health.NewTracker(func() time.Time { return clock })
	for range 5 {
		tr.Record("openai", "gpt-x", false, 0)
		tr.Record("openai", "gpt-y", false, 0)
	}
	clock = clock.Add(time.Minute)
	for range 5 {
		tr.Record("openai", "gpt-z", false, 0)
	}
	check := &fakeChecker{}
	r := &breakerRunner{
		tracker: tr, checker: check, now: func() time.Time { return clock }, last: map[string]time.Time{},
		store: func() *repository.Store { return st.Store },
	}
	r.tick(ctx)
	if len(check.calls) != 2 {
		t.Fatalf("%v", check.calls)
	}
	for _, c := range check.calls {
		if c != created.ID+"/gpt-x" && c != created.ID+"/gpt-y" {
			t.Fatalf("an unexpected trial %q in %v", c, check.calls)
		}
	}
	r.tick(ctx)
	if len(check.calls) != 2 {
		t.Fatalf("a second tick inside the gap tried again: %v", check.calls)
	}
}

func TestATickWithNoBreakerTouchesNothing(t *testing.T) {
	check := &fakeChecker{}
	r := &breakerRunner{
		tracker: health.NewTracker(nil), checker: check, now: time.Now, last: map[string]time.Time{},
		store: func() *repository.Store { panic("a tick with no breaker read the store") },
	}
	r.tick(context.Background())
	if len(check.calls) != 0 {
		t.Fatalf("%v", check.calls)
	}
}

func TestTheRunnerStopsWhenItsContextEnds(t *testing.T) {
	app := newApp(nil)
	h, err := NewHTTP(app)
	if err != nil {
		t.Fatal(err)
	}
	r := newBreakerRunner(app, h)
	done := make(chan error, 1)
	go func() { done <- r.Run() }()
	if err := r.Shutdown(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after Shutdown")
	}
}
