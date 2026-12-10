package health

import (
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// clock is a hand-cranked time source, so the breaker's window is exact.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func newClock() *clock { return &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

const model = "gpt-x"

func fail(t *testing.T, tr *Tracker, provider string, n int) {
	t.Helper()
	failModel(t, tr, provider, model, n)
}

func failModel(t *testing.T, tr *Tracker, provider, m string, n int) {
	t.Helper()
	for range n {
		tr.Record(provider, m, false, 0)
	}
}

func TestTheFifthFailureInARowOpensTheBreaker(t *testing.T) {
	c := newClock()
	tr := NewTracker(c.Now)
	// Four, not "one below the threshold": the rule is four, and a constant the
	// test derives from itself would pass whatever the constant became.
	fail(t, tr, "openai", 4)
	if tr.Open("openai", model) {
		t.Fatal("four failures opened the breaker")
	}
	if got := tr.Snapshot()["openai"]; got.CircuitState != Closed {
		t.Fatalf("state %q after four failures", got.CircuitState)
	}
	fail(t, tr, "openai", 1)
	if !tr.Open("openai", model) {
		t.Fatal("the fifth failure left the breaker closed")
	}
	if got := tr.Snapshot()["openai"]; got.CircuitState != Open {
		t.Fatalf("state %q", got.CircuitState)
	}
}

func TestASuccessBetweenFailuresKeepsTheBreakerClosed(t *testing.T) {
	tr := NewTracker(newClock().Now)
	fail(t, tr, "openai", 4)
	tr.Record("openai", model, true, 100*time.Millisecond)
	fail(t, tr, "openai", 4)
	if tr.Open("openai", model) {
		t.Fatal("failures separated by a success opened the breaker")
	}
}

func TestTheBreakerWaitsSixtySecondsThenAllowsOneTrial(t *testing.T) {
	c := newClock()
	tr := NewTracker(c.Now)
	fail(t, tr, "openai", 5)
	c.Add(openFor - time.Second)
	if !tr.Open("openai", model) {
		t.Fatalf("open %s after opening", openFor-time.Second)
	}
	c.Add(time.Second)
	if tr.Open("openai", model) {
		t.Fatalf("still turned away at %s", openFor)
	}
	if got := tr.Snapshot()["openai"].CircuitState; got != HalfOpen {
		t.Fatalf("state %q", got)
	}
}

func TestASuccessClosesTheBreakerFromAnyState(t *testing.T) {
	c := newClock()
	tr := NewTracker(c.Now)
	fail(t, tr, "openai", 5)
	tr.Record("openai", model, true, 10*time.Millisecond)
	if tr.Open("openai", model) {
		t.Fatal("a success while open left the breaker open")
	}
	if got := tr.Snapshot()["openai"].CircuitState; got != Closed {
		t.Fatalf("state %q", got)
	}
}

func TestAFailedHalfOpenTrialStartsTheWaitAgain(t *testing.T) {
	c := newClock()
	tr := NewTracker(c.Now)
	fail(t, tr, "openai", 5)
	c.Add(openFor)
	if tr.Open("openai", model) {
		t.Fatal("not half-open")
	}
	tr.Record("openai", model, false, 0)
	if !tr.Open("openai", model) {
		t.Fatal("a failed trial left the breaker half-open")
	}
	c.Add(openFor - time.Second)
	if !tr.Open("openai", model) {
		t.Fatal("the wait was measured from the first opening, not the trial")
	}
	c.Add(time.Second)
	if tr.Open("openai", model) {
		t.Fatal("the second wait did not end")
	}
}

func TestLatencyIsASmoothedAverageOfSuccessesOnly(t *testing.T) {
	tr := NewTracker(newClock().Now)
	tr.Record("openai", model, true, 100*time.Millisecond)
	if got := tr.Snapshot()["openai"].EMALatency; got != 100 {
		t.Fatalf("first sample %d", got)
	}
	tr.Record("openai", model, true, 200*time.Millisecond)
	if got := tr.Snapshot()["openai"].EMALatency; got != 120 {
		t.Fatalf("second sample %d, want 120", got)
	}
	tr.Record("openai", model, false, 5*time.Second)
	if got := tr.Snapshot()["openai"].EMALatency; got != 120 {
		t.Fatalf("a failure moved the average to %d", got)
	}
}

func TestTheCountersDecaySoTheRateStaysAboutToday(t *testing.T) {
	tr := NewTracker(newClock().Now)
	tr.Record("openai", model, true, time.Millisecond)
	fail(t, tr, "openai", 200)
	got := tr.Snapshot()["openai"]
	if got.FailCount > decayAt+1 {
		t.Fatalf("%d failures never decayed", got.FailCount)
	}
	if got.SuccessRate == nil || *got.SuccessRate > 0.02 {
		t.Fatalf("rate %v after 200 failures against 1 success", got.SuccessRate)
	}
}

func TestAnUnknownProviderIsClosedAndRateLess(t *testing.T) {
	tr := NewTracker(newClock().Now)
	if tr.Open("nobody", model) {
		t.Fatal("an unknown provider is turned away")
	}
	if _, ok := tr.Snapshot()["nobody"]; ok {
		t.Fatal("an unknown provider has a state")
	}
	var nilTracker *Tracker
	if nilTracker.Open("openai", model) {
		t.Fatal("a nil tracker turns traffic away")
	}
	if len(nilTracker.Snapshot()) != 0 {
		t.Fatal("a nil tracker has a snapshot")
	}
	nilTracker.Record("openai", model, true, 0)
}

func TestRecordingIsSafeFromManyGoroutines(t *testing.T) {
	tr := NewTracker(newClock().Now)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			for j := range 50 {
				tr.Record("openai", model, (i+j)%7 != 0, time.Duration(j)*time.Millisecond)
				tr.Open("openai", model)
				tr.Snapshot()
				tr.Breakers()
			}
		})
	}
	wg.Wait()
}

func TestOneModelsFailuresOpenOnlyThatModel(t *testing.T) {
	tr := NewTracker(newClock().Now)
	failModel(t, tr, "a", "model-1", 5)
	if !tr.Open("a", "model-1") {
		t.Fatal("five failures left the model closed")
	}
	if tr.Open("a", "model-2") {
		t.Fatal("another model of the same provider was turned away")
	}
	if tr.Open("b", "model-1") {
		t.Fatal("the same model name on another provider was turned away")
	}
	if got := tr.Snapshot()["a"].CircuitState; got != Open {
		t.Fatalf("the provider's state is %q while one of its models is open", got)
	}
}

func TestFailuresOnDifferentModelsDoNotAddUp(t *testing.T) {
	tr := NewTracker(newClock().Now)
	for _, m := range []string{"m1", "m2", "m3", "m4", "m5"} {
		failModel(t, tr, "a", m, 1)
	}
	for _, m := range []string{"m1", "m2", "m3", "m4", "m5"} {
		if tr.Open("a", m) {
			t.Fatalf("%s was turned away by one failure", m)
		}
	}
	if got := tr.Snapshot()["a"].CircuitState; got != Closed {
		t.Fatalf("state %q", got)
	}
}

func TestASuccessOnOneModelLeavesAnotherOpen(t *testing.T) {
	tr := NewTracker(newClock().Now)
	failModel(t, tr, "a", "m1", 5)
	failModel(t, tr, "a", "m2", 5)
	tr.Record("a", "m1", true, time.Millisecond)
	if tr.Open("a", "m1") {
		t.Fatal("a success left its own model open")
	}
	if !tr.Open("a", "m2") {
		t.Fatal("a success on m1 closed m2")
	}
}

func TestAHalfOpenTrialClosesOrReopensOneModel(t *testing.T) {
	c := newClock()
	tr := NewTracker(c.Now)
	failModel(t, tr, "a", "m1", 5)
	failModel(t, tr, "a", "m2", 5)
	c.Add(openFor)
	if got := tr.Breakers(); len(got) != 2 || got[0].State != HalfOpen || got[1].State != HalfOpen || got[0].RetryAfterSec != 0 {
		t.Fatalf("%+v", got)
	}
	tr.Record("a", "m1", true, time.Millisecond)
	tr.Record("a", "m2", false, 0)
	if tr.Open("a", "m1") {
		t.Fatal("a good trial left the model open")
	}
	if !tr.Open("a", "m2") {
		t.Fatal("a failed trial did not open the model again")
	}
	got := tr.Breakers()
	if len(got) != 1 || got[0].Model != "m2" || got[0].State != Open || got[0].RetryAfterSec != int(openFor/time.Second) {
		t.Fatalf("%+v", got)
	}
}

func TestResetClearsOneModelOnly(t *testing.T) {
	tr := NewTracker(newClock().Now)
	failModel(t, tr, "a", "m1", 5)
	failModel(t, tr, "a", "m2", 5)
	if !tr.Reset("a", "m1") {
		t.Fatal("a reset of an open breaker reported nothing")
	}
	if tr.Open("a", "m1") || !tr.Open("a", "m2") {
		t.Fatal("the reset reached the wrong model")
	}
	if tr.Reset("a", "m1") {
		t.Fatal("a second reset reported a clear")
	}
	if tr.Reset("a", "never-failed") {
		t.Fatal("a reset of an unknown model reported a clear")
	}
	failModel(t, tr, "a", "m1", 4)
	if tr.Open("a", "m1") {
		t.Fatal("a reset kept the old failures")
	}
}

func TestTheBreakerTableIsBounded(t *testing.T) {
	tr := NewTracker(newClock().Now)
	failModel(t, tr, "a", "real", 5)
	for i := range maxPairs * 3 {
		failModel(t, tr, "a", "junk-"+strconv.Itoa(i), 1)
	}
	if n := len(tr.pairs); n > maxPairs || tr.order.Len() != n {
		t.Fatalf("%d pairs, %d in the list, cap %d", n, tr.order.Len(), maxPairs)
	}
	if !tr.Open("a", "real") {
		t.Fatal("made-up names pushed out a breaker that was open")
	}
	if tr.Open("a", "junk-0") {
		t.Fatal("the oldest made-up name was kept")
	}
}

func TestTheTableDropsAnOpenBreakerOnlyWhenNothingElseIsLeft(t *testing.T) {
	c := newClock()
	tr := NewTracker(c.Now)
	for i := range maxPairs {
		failModel(t, tr, "a", "m"+strconv.Itoa(i), 5)
	}
	failModel(t, tr, "a", "one-more", 1)
	if len(tr.pairs) != maxPairs {
		t.Fatalf("%d pairs", len(tr.pairs))
	}
	if tr.Open("a", "m0") {
		t.Fatal("the oldest breaker was kept over the new name")
	}
}

func TestAHugeNameIsNotKept(t *testing.T) {
	tr := NewTracker(newClock().Now)
	failModel(t, tr, "a", strings.Repeat("m", maxKey+1), 5)
	if len(tr.pairs) != 0 {
		t.Fatal("an oversized model name was stored")
	}
	failModel(t, tr, "a", "", 5)
	if len(tr.pairs) != 0 {
		t.Fatal("an empty model name was stored")
	}
}

func TestTheProviderRateSurvivesTheBreakerMoving(t *testing.T) {
	tr := NewTracker(newClock().Now)
	tr.Record("a", "m1", true, 100*time.Millisecond)
	failModel(t, tr, "a", "m2", 5)
	tr.Reset("a", "m2")
	got := tr.Snapshot()["a"]
	if got.SuccessCount != 1 || got.FailCount != 5 || got.EMALatency != 100 || got.CircuitState != Closed {
		t.Fatalf("%+v", got)
	}
}
