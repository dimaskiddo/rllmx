package bootstrap

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/store/data"
	"github.com/dimaskiddo/rllmx/tests"
)

// everySecond is a cron the scheduler accepts with a seconds field.
const everySecond = "* * * * * *"

func runnerFor(ctx context.Context, lg *tests.Log, jobs ...data.Job) *scheduleRunner {
	return &scheduleRunner{set: data.NewJobSet(jobs, true, ctx, lg, time.Now), ctx: ctx, log: lg}
}

// A panic inside a job is logged and the next tick still runs: before, it
// ended the whole process.
func TestAJobThatPanicsIsLoggedAndTheCronGoesOn(t *testing.T) {
	lg := &tests.Log{}
	ctx, cancel := context.WithCancel(context.Background())
	var runs atomic.Int32
	r := runnerFor(ctx, lg, data.Job{Name: "boom", Cron: everySecond, Run: func(context.Context) error {
		runs.Add(1)
		panic("job exploded")
	}})
	done := make(chan error, 1)
	go func() { done <- r.Run() }()
	deadline := time.After(5 * time.Second)
	for runs.Load() < 2 {
		select {
		case <-deadline:
			t.Fatalf("the job ran %d times; a panic ended the schedule", runs.Load())
		case <-time.After(20 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(lg.Lines(), "\n"), "job exploded") {
		t.Fatalf("the panic was not logged: %v", lg.Lines())
	}
}

// Shutdown returns only after a job that was mid-run has finished, so the stores
// are not closed under it.
func TestShutdownWaitsForAJobThatIsStillRunning(t *testing.T) {
	lg := &tests.Log{}
	ctx, cancel := context.WithCancel(context.Background())
	started, release := make(chan struct{}), make(chan struct{})
	var finished atomic.Bool
	r := runnerFor(ctx, lg, data.Job{Name: "slow", Cron: everySecond, Run: func(context.Context) error {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		finished.Store(true)
		return nil
	}})
	go func() { _ = r.Run() }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the job never started")
	}
	cancel()
	go func() {
		time.Sleep(150 * time.Millisecond)
		close(release)
	}()
	if err := r.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if !finished.Load() {
		t.Fatal("Shutdown returned while the job was still running")
	}
}

func TestACronErrorLineCarriesItsFields(t *testing.T) {
	lg := &tests.Log{}
	cronLog{lg}.Error(errors.New("boom"), "panic", "stack", "trace")
	got := strings.Join(lg.Lines(), "\n")
	if !strings.Contains(got, "boom") || !strings.Contains(got, "stack=trace") {
		t.Fatalf("log = %q", got)
	}
}
