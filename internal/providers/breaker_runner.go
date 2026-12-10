package providers

import (
	"context"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/health"
	"github.com/dimaskiddo/rllmx/internal/gateway/probe"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

const (
	// breakerEvery is how often the runner looks for a breaker waiting for a trial.
	breakerEvery = 30 * time.Second
	// breakerGap is the least time between two trials of one model. A model
	// that is still down costs one tiny request per gap, not one per tick.
	breakerGap = 5 * time.Minute
	// breakerPerTick bounds the trials one tick starts, so a provider-wide
	// outage cannot turn into a burst of pings.
	breakerPerTick = 8
	// breakerParallel is how many trials run at once.
	breakerParallel = 3
)

// modelChecker is the one prober method the runner needs.
type modelChecker interface {
	Check(ctx context.Context, conn repository.Connection, model string) probe.Result
}

// breakerRunner gives a breaker that has waited out its time a real trial, so
// it closes because the model answered and not only because traffic happened to
// reach it. The trial is an ordinary pipeline request, which records its own
// outcome: nothing here writes to the health table.
type breakerRunner struct {
	app     *App
	tracker *health.Tracker
	probes  *ProbeSource
	// store reads the open configuration store; nil until the data has started.
	store func() *repository.Store
	// checker overrides the prober, for a test.
	checker modelChecker
	now     func() time.Time
	ctx     context.Context
	cancel  context.CancelFunc
	life    runGuard
	// last is when each model was last tried; only Run's goroutine touches it.
	last map[string]time.Time
}

func newBreakerRunner(app *App, h *HTTP) *breakerRunner {
	ctx, cancel := context.WithCancel(app.Context())
	return &breakerRunner{
		app: app, tracker: h.Health, probes: h.Probes, now: time.Now, ctx: ctx, cancel: cancel, last: map[string]time.Time{},
		store: func() *repository.Store { return app.Data().Runner.Store() },
	}
}

// Run waits for the store, then looks every breakerEvery until shutdown.
func (r *breakerRunner) Run() error {
	defer r.life.enter()()
	if !r.app.Data().Gate.Wait(r.ctx) {
		return nil
	}
	for {
		r.tick(r.ctx)
		t := time.NewTimer(breakerEvery)
		select {
		case <-r.ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
	}
}

func (r *breakerRunner) Shutdown() error {
	r.cancel()
	r.life.wait(runnerGrace)
	return nil
}

// tick tries each due model once. It reads the connections only when a breaker
// is actually waiting, so an idle router does no work here.
func (r *breakerRunner) tick(ctx context.Context) {
	open := r.tracker.Breakers()
	r.forgetGone(open)
	if !anyHalfOpen(open) {
		return
	}
	store := r.store()
	if store == nil {
		return
	}
	active := true
	conns, err := store.Connections().List(ctx, repository.ConnFilter{IsActive: &active})
	if err != nil {
		return
	}
	check := r.checker
	if check == nil {
		built, err := r.probes.Get()
		if err != nil {
			return
		}
		check = built.Prober
	}
	var g errgroup.Group
	g.SetLimit(breakerParallel)
	for _, job := range dueChecks(open, conns, r.last, r.now()) {
		g.Go(func() error {
			check.Check(ctx, job.conn, job.model)
			return nil
		})
	}
	_ = g.Wait()
}

// forgetGone drops the memory of a model whose breaker is no longer listed, so
// the map follows the table's own bound.
func (r *breakerRunner) forgetGone(open []health.Breaker) {
	if len(r.last) == 0 {
		return
	}
	keep := make(map[string]bool, len(open))
	for _, b := range open {
		keep[breakerKey(b)] = true
	}
	for k := range r.last {
		if !keep[k] {
			delete(r.last, k)
		}
	}
}

func anyHalfOpen(list []health.Breaker) bool {
	for _, b := range list {
		if b.State == health.HalfOpen {
			return true
		}
	}
	return false
}

func breakerKey(b health.Breaker) string { return b.Provider + "\x00" + b.Model }

type breakerJob struct {
	conn  repository.Connection
	model string
}

// dueChecks picks the trials to start: a half-open model not tried within
// breakerGap, through the first active connection of its provider that is not
// locked for it. It stamps last for what it picks. A model with no such
// connection is left to real traffic.
func dueChecks(open []health.Breaker, conns []repository.Connection, last map[string]time.Time, now time.Time) []breakerJob {
	var out []breakerJob
	for _, b := range open {
		if len(out) >= breakerPerTick {
			break
		}
		if b.State != health.HalfOpen {
			continue
		}
		k := breakerKey(b)
		if at, ok := last[k]; ok && now.Sub(at) < breakerGap {
			continue
		}
		for _, c := range conns {
			if c.Provider != b.Provider || !c.IsActive || c.Corrupt || account.LockActive(c.Doc(), b.Model, now) {
				continue
			}
			last[k] = now
			out = append(out, breakerJob{conn: c, model: b.Model})
			break
		}
	}
	return out
}
