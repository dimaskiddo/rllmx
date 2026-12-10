package health

import (
	"container/list"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

// The breaker's fixed constants. None of them is a setting: no operator has
// asked to tune them, and a wrong value is a support call either way.
const (
	// emaAlpha weights the newest latency sample. Only a success carries one.
	emaAlpha = 0.2
	// failThreshold is how many failures in a row open the breaker.
	failThreshold = 5
	// openFor is how long an open breaker turns everything away; after it, one
	// outcome decides.
	openFor = 60 * time.Second
	// decayAt is when the two counters are scaled back, so a provider that
	// worked for a month and broke today does not look healthy forever.
	decayAt = 100
	// maxPairs bounds the breaker table. A model name comes from the client, so
	// the table cannot grow with what a caller types.
	maxPairs = 4096
	// maxKey is the longest provider or model name the breaker keeps.
	maxKey = 256
)

// Circuit states, as the dashboard reads them.
const (
	Closed   = "closed"
	Open     = "open"
	HalfOpen = "half-open"
)

// State is one provider's health as the dashboard shows it. Its circuit state
// is the worst of the provider's models.
type State struct {
	EMALatency       int64    `json:"emaLatency"`
	SuccessCount     int64    `json:"successCount"`
	FailCount        int64    `json:"failCount"`
	SuccessRate      *float64 `json:"successRate"`
	CircuitState     string   `json:"circuitState"`
	ConsecutiveFails int      `json:"consecutiveFails"`
}

// Breaker is one model's breaker while it is open or waiting for a trial.
type Breaker struct {
	Provider         string `json:"provider"`
	Model            string `json:"model"`
	State            string `json:"state"`
	ConsecutiveFails int    `json:"consecutiveFails"`
	// RetryAfterSec is what is left of the wait; zero once a trial may go.
	RetryAfterSec int `json:"retryAfterSec"`
}

// entry is a provider's rate and latency. It carries no breaker state: that
// belongs to a (provider, model) pair.
type entry struct {
	ema     float64
	success float64
	fail    float64
}

// pair is one model's run of failures. It exists only between a failure and the
// next success, so a model that works costs nothing.
type pair struct {
	provider    string
	model       string
	consecutive int
	openedAt    time.Time
}

type key struct{ provider, model string }

// Tracker holds provider health and per-model breakers for this process.
// Nothing is persisted: a restart starts every provider clean, which is what a
// memory-only signal can honestly claim.
type Tracker struct {
	mu    sync.Mutex
	items map[string]*entry
	pairs map[key]*list.Element // of *pair
	order *list.List            // front is the most recently failed
	now   func() time.Time
}

// NewTracker builds an empty tracker.
func NewTracker(now func() time.Time) *Tracker {
	if now == nil {
		now = time.Now
	}
	return &Tracker{items: map[string]*entry{}, pairs: map[key]*list.Element{}, order: list.New(), now: now}
}

// Record notes one finished attempt. A failure counts only when the account
// loop moved on: a request-scoped answer is not the provider's fault.
func (t *Tracker) Record(provider, model string, ok bool, latency time.Duration) {
	if t == nil || provider == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e, found := t.items[provider]
	if !found {
		e = &entry{}
		t.items[provider] = e
	}
	if ok {
		if ms := latency.Seconds() * 1000; ms > 0 {
			if e.ema == 0 {
				e.ema = ms
			} else {
				e.ema = e.ema*(1-emaAlpha) + ms*emaAlpha
			}
		}
		e.decay()
		e.success++
		// A success closes the breaker whatever it was doing, including a
		// half-open trial. Leaving it open on a success is how the reference
		// gets a provider stuck open while it serves.
		t.forget(key{provider, model})
		return
	}
	e.decay()
	e.fail++
	t.failed(provider, model)
}

// failed adds one failure to a pair. An opening, or a half-open trial that
// failed, starts the wait again.
func (t *Tracker) failed(provider, model string) {
	if model == "" || len(provider) > maxKey || len(model) > maxKey {
		return
	}
	now := t.now()
	k := key{provider, model}
	el, found := t.pairs[k]
	if !found {
		if len(t.pairs) >= maxPairs {
			t.evict(now)
		}
		el = t.order.PushFront(&pair{provider: provider, model: model})
		t.pairs[k] = el
	} else {
		t.order.MoveToFront(el)
	}
	p := el.Value.(*pair)
	p.consecutive++
	if p.consecutive < failThreshold {
		return
	}
	if p.openedAt.IsZero() || now.Sub(p.openedAt) >= openFor {
		p.openedAt = now
	}
}

// evict drops the oldest pair whose breaker is not open, or the oldest of all
// when every one is. A flood of made-up model names then pushes out other
// made-up names before it touches a real model that is cooling down.
func (t *Tracker) evict(now time.Time) {
	for el := t.order.Back(); el != nil; el = el.Prev() {
		if !el.Value.(*pair).open(now) {
			t.drop(el)
			return
		}
	}
	if el := t.order.Back(); el != nil {
		t.drop(el)
	}
}

func (t *Tracker) drop(el *list.Element) {
	p := t.order.Remove(el).(*pair)
	delete(t.pairs, key{p.provider, p.model})
}

func (t *Tracker) forget(k key) bool {
	el, found := t.pairs[k]
	if found {
		t.drop(el)
	}
	return found
}

func (p *pair) open(now time.Time) bool {
	return !p.openedAt.IsZero() && now.Sub(p.openedAt) < openFor
}

// decay scales both counters back once they are full, so the rate keeps meaning
// something and no counter grows without bound.
func (e *entry) decay() {
	if e.success+e.fail < decayAt {
		return
	}
	e.success *= 0.99
	e.fail *= 0.99
}

// Open reports whether this model is currently turned away. It reads; the
// half-open state is derived, never stored, so a read cannot change routing.
func (t *Tracker) Open(provider, model string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	el, found := t.pairs[key{provider, model}]
	return found && el.Value.(*pair).open(t.now())
}

// Reset closes one model's breaker and forgets its failures, and reports
// whether there was anything to clear.
func (t *Tracker) Reset(provider, model string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.forget(key{provider, model})
}

// Breakers lists the models whose breaker is open or waiting for a trial.
func (t *Tracker) Breakers() []Breaker {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	var out []Breaker
	for el := t.order.Front(); el != nil; el = el.Next() {
		p := el.Value.(*pair)
		if p.openedAt.IsZero() {
			continue
		}
		b := Breaker{Provider: p.provider, Model: p.model, State: Open, ConsecutiveFails: p.consecutive}
		if left := openFor - now.Sub(p.openedAt); left > 0 {
			b.RetryAfterSec = int(left.Round(time.Second) / time.Second)
		} else {
			b.State = HalfOpen
		}
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b Breaker) int {
		if c := strings.Compare(a.Provider, b.Provider); c != 0 {
			return c
		}
		return strings.Compare(a.Model, b.Model)
	})
	return out
}

// Snapshot copies every provider's state for the dashboard feed.
func (t *Tracker) Snapshot() map[string]State {
	if t == nil {
		return map[string]State{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	worst := map[string]State{}
	for el := t.order.Front(); el != nil; el = el.Next() {
		p := el.Value.(*pair)
		s := worst[p.provider]
		s.ConsecutiveFails = max(s.ConsecutiveFails, p.consecutive)
		switch {
		case p.openedAt.IsZero():
		case p.open(now):
			s.CircuitState = Open
		case s.CircuitState != Open:
			s.CircuitState = HalfOpen
		}
		worst[p.provider] = s
	}
	out := make(map[string]State, len(t.items))
	for name, e := range t.items {
		s := State{
			EMALatency:   int64(math.Round(e.ema)),
			SuccessCount: int64(math.Round(e.success)),
			FailCount:    int64(math.Round(e.fail)),
			CircuitState: Closed,
		}
		if w, ok := worst[name]; ok {
			s.ConsecutiveFails = w.ConsecutiveFails
			if w.CircuitState != "" {
				s.CircuitState = w.CircuitState
			}
		}
		if total := e.success + e.fail; total > 0 {
			rate := e.success / total
			s.SuccessRate = &rate
		}
		out[name] = s
	}
	return out
}
