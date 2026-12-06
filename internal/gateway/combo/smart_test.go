package combo

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// conf is a reported confidence.
func conf(v float64) *float64 { return &v }

// scriptedRouter answers every question with one choice, or an error.
type scriptedRouter struct {
	choice Choice
	err    error
	asked  int
	model  string
	models []string
}

func (r *scriptedRouter) Choose(_ context.Context, model, _ string, models []string) (Choice, error) {
	r.asked++
	r.model, r.models = model, models
	return r.choice, r.err
}

func TestASmartChoiceLeadsAndIsRemembered(t *testing.T) {
	router := &scriptedRouter{choice: Choice{Model: "p/b", Confidence: conf(0.9)}}
	sticky := NewSticky()
	p := Policy{Name: "fast", Strategy: StrategySmart, Threshold: 0.8, Sticky: true}
	smart := &Smart{Router: router, Sticky: sticky, State: "hi", Session: "s1", Now: func() time.Time { return time.Unix(100, 0) }}
	out, _ := Order(context.Background(), p, members("a", "b", "c"), nil, nil, needsNone(), NewRotation(), smart)
	if names(out)[0] != "b" {
		t.Fatalf("%v", names(out))
	}
	if got := sticky.Get("fast", "s1", time.Unix(100, 0)); got != "p/b" {
		t.Fatalf("sticky = %q", got)
	}
}

func TestASmartChoiceBelowTheThresholdKeepsTheOrder(t *testing.T) {
	router := &scriptedRouter{choice: Choice{Model: "p/b", Confidence: conf(0.5)}}
	p := Policy{Name: "fast", Strategy: StrategySmart, Threshold: 0.8, Sticky: true}
	smart := &Smart{Router: router, Sticky: NewSticky(), State: "hi", Session: "s1"}
	out, _ := Order(context.Background(), p, members("a", "b", "c"), nil, nil, needsNone(), NewRotation(), smart)
	if names(out)[0] != "a" {
		t.Fatalf("%v", names(out))
	}
}

func TestAFailingRouterKeepsTheOrder(t *testing.T) {
	for _, r := range []*scriptedRouter{
		{err: errors.New("down")},
		{choice: Choice{Model: "notin", Confidence: conf(0.99)}},
	} {
		p := Policy{Name: "fast", Strategy: StrategySmart, Threshold: 0.8, Sticky: true}
		out, _ := Order(context.Background(), p, members("a", "b"), nil, nil, needsNone(), NewRotation(), &Smart{Router: r, Sticky: NewSticky(), State: "hi", Session: "s1"})
		if names(out)[0] != "a" {
			t.Fatalf("%v", names(out))
		}
	}
}

func TestAStrictPolicyKeepsTheStickyChoiceWithoutAsking(t *testing.T) {
	router := &scriptedRouter{choice: Choice{Model: "p/c", Confidence: conf(0.99)}}
	sticky := NewSticky()
	sticky.Put("fast", "s1", "p/b", time.Now())
	p := Policy{Name: "fast", Strategy: StrategySmart, Threshold: 0.8, Sticky: true, SmartPolicy: "strict"}
	smart := &Smart{Router: router, Sticky: sticky, State: "hi", Session: "s1"}
	out, _ := Order(context.Background(), p, members("a", "b", "c"), nil, nil, needsNone(), NewRotation(), smart)
	if names(out)[0] != "b" || router.asked != 0 {
		t.Fatalf("order %v, router asked %d times", names(out), router.asked)
	}
}

func TestAPerTurnPolicyReasksEveryTurn(t *testing.T) {
	router := &scriptedRouter{choice: Choice{Model: "p/c", Confidence: conf(0.99)}}
	sticky := NewSticky()
	sticky.Put("fast", "s1", "p/b", time.Now())
	p := Policy{Name: "fast", Strategy: StrategySmart, Threshold: 0.8, Sticky: true, SmartPolicy: "per-turn"}
	smart := &Smart{Router: router, Sticky: sticky, State: "hi", Session: "s1"}
	out, _ := Order(context.Background(), p, members("a", "b", "c"), nil, nil, needsNone(), NewRotation(), smart)
	if router.asked != 1 {
		t.Fatalf("the router was asked %d times", router.asked)
	}
	if names(out)[0] != "c" {
		t.Fatalf("%v", names(out))
	}
	// Per-turn asks again on the next turn, and the choice leads each time.
	out, _ = Order(context.Background(), p, members("a", "b", "c"), nil, nil, needsNone(), NewRotation(), smart)
	if router.asked != 2 || names(out)[0] != "c" {
		t.Fatalf("asked %d, order %v", router.asked, names(out))
	}
}

func TestAStickyChoiceThatLeftTheComboIsForgotten(t *testing.T) {
	sticky := NewSticky()
	sticky.Put("fast", "s1", "gone", time.Now())
	p := Policy{Name: "fast", Strategy: StrategySmart, Threshold: 0.8, Sticky: true}
	out, _ := Order(context.Background(), p, members("a", "b"), nil, nil, needsNone(), NewRotation(), &Smart{Router: nil, Sticky: sticky, State: "hi", Session: "s1"})
	if names(out)[0] != "a" {
		t.Fatalf("%v", names(out))
	}
}

func TestTheStickyStoreAgesAndBoundsItself(t *testing.T) {
	sticky := NewSticky()
	sticky.Put("fast", "s1", "a", time.Unix(0, 0))
	sticky.Put("fast", "s1", "p/b", time.Unix(100, 0))
	// Within the life the last choice wins; past it, nothing.
	if got := sticky.Get("fast", "s1", time.Unix(1000, 0)); got != "p/b" {
		t.Fatalf("got %q", got)
	}
	if got := sticky.Get("fast", "s1", time.Unix(1000, 0).Add(stickyLife+time.Second)); got != "" {
		t.Fatalf("aged entry %q", got)
	}
	// A session with nothing remembers nothing.
	if got := sticky.Get("fast", "other", time.Unix(100, 0)); got != "" {
		t.Fatalf("another session %q", got)
	}
	// The store stays bounded.
	for i := 0; i < stickyLimit+10; i++ {
		sticky.Put("fast", "s", string(rune('a'+i%26))+strconv.Itoa(i), time.Unix(int64(i), 0))
	}
	if n := sticky.len(); n > stickyLimit {
		t.Fatalf("store holds %d entries", n)
	}
	// Drop forgets one combo only.
	sticky.Put("other", "s1", "x", time.Unix(50, 0))
	sticky.Drop("fast")
	if sticky.len() != 1 {
		t.Fatalf("after drop: %d entries", sticky.len())
	}
}

func needsNone() translate.Needs { return translate.Needs{} }

func TestTheRouterIsAskedOnTheCombosOwnModel(t *testing.T) {
	router := &scriptedRouter{choice: Choice{Model: "p/b", Confidence: conf(0.9)}}
	p := Policy{Name: "fast", Strategy: StrategySmart, Threshold: 0.8, RouterModel: "openai/gpt-4o"}
	Order(context.Background(), p, members("a", "b"), nil, nil, needsNone(), NewRotation(), &Smart{Router: router, Sticky: NewSticky(), State: "hi"})
	if router.model != "openai/gpt-4o" {
		t.Fatalf("asked %q", router.model)
	}
}

type ctxRouter struct{ got context.Context }

func (r *ctxRouter) Choose(ctx context.Context, _, _ string, _ []string) (Choice, error) {
	r.got = ctx
	return Choice{}, ErrNoChoice
}

func TestTheRouterRunsOnTheRequestsContext(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "mine")
	router := &ctxRouter{}
	p := Policy{Name: "fast", Strategy: StrategySmart}
	Order(ctx, p, members("a", "b"), nil, nil, needsNone(), NewRotation(), &Smart{Router: router, Sticky: NewSticky(), State: "hi"})
	if router.got == nil || router.got.Value(key{}) != "mine" {
		t.Fatal("the router did not get the request's context")
	}
}

func TestAFullStickyStoreDropsItsOldestWriteAndKeepsARewrittenOne(t *testing.T) {
	sticky := NewSticky()
	at := time.Unix(1000, 0)
	for i := 0; i < stickyLimit; i++ {
		sticky.Put("c", "s"+strconv.Itoa(i), "m", at)
	}
	// s0 is the oldest; writing it again makes s1 the oldest.
	sticky.Put("c", "s0", "m2", at)
	sticky.Put("c", "new", "m", at)
	if sticky.len() != stickyLimit {
		t.Fatalf("%d entries", sticky.len())
	}
	if got := sticky.Get("c", "s0", at); got != "m2" {
		t.Fatalf("the rewritten entry was dropped: %q", got)
	}
	if got := sticky.Get("c", "s1", at); got != "" {
		t.Fatalf("the oldest write was kept: %q", got)
	}
}

// A single member or a turn with no text is not a question: the router is not
// asked, and the order stands.
func TestTheRouterIsNotAskedForOneMemberOrAnEmptyTurn(t *testing.T) {
	router := &scriptedRouter{choice: Choice{Model: "p/a", Confidence: conf(0.9)}}
	p := Policy{Name: "fast", Strategy: StrategySmart, Threshold: 0.8, Sticky: true}
	Order(context.Background(), p, members("a"), nil, nil, needsNone(), NewRotation(),
		&Smart{Router: router, Sticky: NewSticky(), State: "hi", Session: "s1"})
	Order(context.Background(), p, members("a", "b"), nil, nil, needsNone(), NewRotation(),
		&Smart{Router: router, Sticky: NewSticky(), Session: "s1"})
	if router.asked != 0 {
		t.Fatalf("the router was asked %d times", router.asked)
	}
}

// The router names a member by provider and model, so two providers carrying
// the same model id are told apart.
func TestTheRouterKeysMembersByProviderAndModel(t *testing.T) {
	router := &scriptedRouter{choice: Choice{Model: "p/b", Confidence: conf(0.9)}}
	p := Policy{Name: "fast", Strategy: StrategySmart, Threshold: 0.8, Sticky: true}
	Order(context.Background(), p, members("a", "b"), nil, nil, needsNone(), NewRotation(),
		&Smart{Router: router, Sticky: NewSticky(), State: "hi", Session: "s1"})
	if len(router.models) != 2 || router.models[0] != "p/a" || router.models[1] != "p/b" {
		t.Fatalf("the router was asked about %v", router.models)
	}
}

// A first choice needs no confidence; switching an established one does.
func TestASwitchNeedsAConfidenceAndAFirstChoiceDoesNot(t *testing.T) {
	p := Policy{Name: "fast", Strategy: StrategySmart, Threshold: 0.8, Sticky: true}
	first := &scriptedRouter{choice: Choice{Model: "p/b"}}
	out, _ := Order(context.Background(), p, members("a", "b"), nil, nil, needsNone(), NewRotation(),
		&Smart{Router: first, Sticky: NewSticky(), State: "hi", Session: "s1"})
	if names(out)[0] != "b" {
		t.Fatalf("a first choice without a confidence was refused: %v", names(out))
	}

	sticky := NewSticky()
	sticky.Put("fast", "s1", "p/a", time.Unix(100, 0))
	noConfidence := &scriptedRouter{choice: Choice{Model: "p/b"}}
	out, _ = Order(context.Background(), p, members("a", "b"), nil, nil, needsNone(), NewRotation(),
		&Smart{Router: noConfidence, Sticky: sticky, State: "hi", Session: "s1", Now: func() time.Time { return time.Unix(100, 0) }})
	if names(out)[0] != "a" {
		t.Fatalf("a switch without a confidence was accepted: %v", names(out))
	}

	sure := &scriptedRouter{choice: Choice{Model: "p/b", Confidence: conf(0.9)}}
	out, _ = Order(context.Background(), p, members("a", "b"), nil, nil, needsNone(), NewRotation(),
		&Smart{Router: sure, Sticky: sticky, State: "hi", Session: "s1", Now: func() time.Time { return time.Unix(100, 0) }})
	if names(out)[0] != "b" {
		t.Fatalf("a confident switch was refused: %v", names(out))
	}
}

// The members the router did not choose follow in the order of its own
// probabilities.
func TestTheRestFollowTheRouterProbabilities(t *testing.T) {
	router := &scriptedRouter{choice: Choice{Model: "p/b", Confidence: conf(0.9),
		Probabilities: map[string]float64{"p/c": 0.7, "p/a": 0.2}}}
	p := Policy{Name: "fast", Strategy: StrategySmart, Threshold: 0.8, Sticky: true}
	out, _ := Order(context.Background(), p, members("a", "b", "c"), nil, nil, needsNone(), NewRotation(),
		&Smart{Router: router, Sticky: NewSticky(), State: "hi", Session: "s1"})
	if got := names(out); got[0] != "b" || got[1] != "c" || got[2] != "a" {
		t.Fatalf("%v", got)
	}
}
