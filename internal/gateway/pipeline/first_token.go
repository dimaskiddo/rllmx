package pipeline

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/dimaskiddo/rllmx/internal/gateway/combo"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
)

// errFirstToken is the cause a member's context carries when its first-token
// timer ended it, so a timer is never mistaken for the client leaving.
var errFirstToken = errors.New("pipeline: the member did not start answering in time")

// firstTokenSlack keeps the held stream's own deadline behind the timer, so a
// hold that runs out can never commit the stream before the timer has decided.
const firstTokenSlack = time.Second

// firstTokenGuard ends one combo member's context when no content has been
// committed to the client in time. Committing the stream stops it for good.
type firstTokenGuard struct {
	timer  *time.Timer
	done   chan struct{}
	parent *firstTokenGuard
	hold   time.Duration
	once   sync.Once
	fired  bool
}

// stop disarms this guard and reports whether its timer had already fired.
// Whichever of the timer and the commit comes first wins.
func (g *firstTokenGuard) stop() bool {
	if g == nil {
		return false
	}
	g.once.Do(func() {
		if !g.timer.Stop() {
			<-g.done
			g.fired = true
		}
	})
	return g.fired
}

// commit is the answer reaching the client: it disarms this guard and the ones
// of the combos around it, because a committed answer is nobody's to cancel. It
// reports whether any had already fired.
func (g *firstTokenGuard) commit() bool {
	if g == nil {
		return false
	}
	return g.parent.commit() || g.stop()
}

// armFirstToken puts the combo's first-token timer on a member that a later
// member can replace. The last member keeps the gateway's own deadlines, so the
// setting never makes a combo fail sooner than it would without it.
//
// The returned func ends the guard and reports whether the member timed out
// before it answered: the walk then moves on as for any member that did not
// start, and the grace table keeps the member out of the next requests.
func (c *call) armFirstToken(ctx context.Context, p combo.Policy, m routing.Member, notLast bool) (context.Context, func(parent context.Context, out Output, fail *accountFail) bool) {
	if p.FirstTokenMS <= 0 || !notLast || m.Combo != "" {
		return ctx, func(context.Context, Output, *accountFail) bool { return false }
	}
	d := time.Duration(p.FirstTokenMS) * time.Millisecond
	mctx, cancel := context.WithCancelCause(ctx)
	g := &firstTokenGuard{done: make(chan struct{}), parent: c.firstToken, hold: d + firstTokenSlack}
	g.timer = time.AfterFunc(d, func() {
		cancel(errFirstToken)
		close(g.done)
	})
	outer := c.firstToken
	c.firstToken = g
	return mctx, func(parent context.Context, out Output, fail *accountFail) bool {
		fired := g.stop()
		c.firstToken = outer
		cancel(nil)
		// A member that served before the timer fired keeps its answer; one that
		// ended on the cancel or failed with it does not.
		return fired && parent.Err() == nil && (fail != nil || out.Status == statusClientClosed)
	}
}

// firstTokenTimedOut is the failure of a member that did not start answering in
// time. It locks no account: the member may be slow only for now.
func (c *call) firstTokenTimedOut() (Output, *accountFail) {
	c.rowStatus = 0
	return Output{}, &accountFail{
		status: http.StatusGatewayTimeout, class: "timeout", text: "The model did not start answering in time", firstToken: true,
	}
}

// skipGraced drops the members that timed out lately, unless that would leave
// the combo with none.
func (c *call) skipGraced(name string, order []routing.Member) []routing.Member {
	if c.p.d.Grace == nil {
		return order
	}
	now := c.p.d.Now()
	kept := slices.DeleteFunc(slices.Clone(order), func(m routing.Member) bool {
		return c.p.d.Grace.Held(name, graceMember(m), now)
	})
	if len(kept) == 0 {
		return order
	}
	return kept
}

// graceMember names a member in the grace table; a nested combo has no model.
func graceMember(m routing.Member) string {
	if m.Combo != "" {
		return "combo/" + m.Combo
	}
	return combo.MemberKey(m)
}
