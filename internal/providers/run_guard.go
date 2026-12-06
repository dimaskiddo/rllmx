package providers

import (
	"sync"
	"time"
)

// runnerGrace bounds how long a Shutdown waits for its Run to return. A Run that
// ignores its context would otherwise hold every store behind it open.
const runnerGrace = 5 * time.Second

// runGuard lets a runner's Shutdown wait for its Run, so the store is not closed
// under work that is still writing. The zero value is ready; a Run that never
// started is not waited for.
type runGuard struct {
	mu   sync.Mutex
	done chan struct{}
}

// enter marks the Run as started and returns the function that marks it ended.
func (g *runGuard) enter() func() {
	g.mu.Lock()
	done := make(chan struct{})
	g.done = done
	g.mu.Unlock()
	return func() { close(done) }
}

// wait blocks until the Run has returned, or for at most grace.
func (g *runGuard) wait(grace time.Duration) {
	g.mu.Lock()
	done := g.done
	g.mu.Unlock()
	if done == nil {
		return
	}
	t := time.NewTimer(grace)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
}
