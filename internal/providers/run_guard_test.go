package providers

import (
	"testing"
	"time"
)

func TestShutdownWaitsForARunThatIsStillGoing(t *testing.T) {
	var g runGuard
	leave := g.enter()
	waited := make(chan struct{})
	go func() {
		g.wait(time.Second)
		close(waited)
	}()
	select {
	case <-waited:
		t.Fatal("wait returned while the run was going")
	case <-time.After(50 * time.Millisecond):
	}
	leave()
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("wait did not return after the run ended")
	}
}

func TestShutdownDoesNotWaitForARunThatNeverStartedOrNeverEnds(t *testing.T) {
	var g runGuard
	start := time.Now()
	g.wait(time.Second)
	if time.Since(start) > 100*time.Millisecond {
		t.Fatal("waited for a run that never started")
	}
	g.enter()
	start = time.Now()
	g.wait(50 * time.Millisecond)
	if d := time.Since(start); d < 40*time.Millisecond || d > time.Second {
		t.Fatalf("a stuck run was waited %v, want about 50ms", d)
	}
}
