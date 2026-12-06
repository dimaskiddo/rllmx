package bootstrap

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/providers"
)

type orderRunner struct {
	name  string
	ctx   context.Context
	mu    *sync.Mutex
	order *[]string
}

func (r *orderRunner) Run() error {
	<-r.ctx.Done()
	return nil
}

func (r *orderRunner) Shutdown() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	*r.order = append(*r.order, r.name)
	return nil
}

func TestTheListenerClosesFirstAndTheDataRunnerLast(t *testing.T) {
	data, login, listener := &orderRunner{name: "data"}, &orderRunner{name: "login"}, &orderRunner{name: "listener"}
	runners := runnerList(data, []providers.Runner{listener, login}, nil)
	if len(runners) != 3 || runners[0] != data || runners[1] != login || runners[2] != listener {
		t.Fatalf("runners = %v, want data, login, listener", names(runners))
	}
	schedule := &orderRunner{name: "schedule"}
	runners = runnerList(data, []providers.Runner{listener, login}, schedule)
	if len(runners) != 4 || runners[2] != schedule || runners[3] != listener {
		t.Fatalf("runners = %v, want data, login, schedule, listener", names(runners))
	}
}

func TestRunShutsRunnersDownInReverseStartOrder(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var order []string
	mk := func(name string) *orderRunner {
		return &orderRunner{name: name, ctx: ctx, mu: &mu, order: &order}
	}
	data, login, listener := mk("data"), mk("login"), mk("listener")
	app := &App{ctx: ctx, stop: cancel, runners: runnerList(data, []providers.Runner{listener, login}, nil)}
	done := make(chan error, 1)
	go func() { done <- app.Run() }()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"listener", "login", "data"}
	if len(order) != len(want) || order[0] != want[0] || order[1] != want[1] || order[2] != want[2] {
		t.Fatalf("shutdown order = %v, want %v", order, want)
	}
}

func names(runners []providers.Runner) []string {
	out := make([]string, len(runners))
	for i, r := range runners {
		out[i] = r.(*orderRunner).name
	}
	return out
}

func TestTheReleaseAnswerAsksForJSONAndTheArchiveForBytes(t *testing.T) {
	for address, want := range map[string]string{
		"https://api.github.com/repos/dimaskiddo/rllmx/releases/latest":                      "application/vnd.github+json",
		"https://github.com/dimaskiddo/rllmx/releases/download/v1.0.0/rllmx_1.0.0_linux.zip": "application/octet-stream",
		"https://github.com/dimaskiddo/rllmx/releases/download/v1.0.0/checksums.txt":         "application/octet-stream",
	} {
		if got := releaseAccept(address); got != want {
			t.Errorf("%s: Accept %q, want %q", address, got, want)
		}
	}
}

func TestAnUpdateRelaunchesTheBinaryItNamedOnceAndNothingElse(t *testing.T) {
	var started []string
	start := func(exe string) error { started = append(started, exe); return nil }
	stopped := false
	a := &App{stop: func() { stopped = true }}
	if err := a.relaunch(start); err != nil || len(started) != 0 {
		t.Fatalf("started %v (err %v) with no update pending", started, err)
	}
	a.restart("/opt/rllmx")
	if !stopped {
		t.Fatal("an update did not stop the application")
	}
	exe := "/opt/rllmx"
	_ = a.relaunch(start)
	_ = a.relaunch(start)
	if len(started) != 1 || started[0] != exe {
		t.Fatalf("started %v, want the named binary once", started)
	}
}

// A binary that could not be started is an error the process exits on: exit 0
// would tell a supervisor everything went as planned.
func TestAFailedRelaunchIsReturned(t *testing.T) {
	a := &App{stop: func() {}}
	a.restart("/opt/rllmx")
	want := errors.New("exec failed")
	if err := a.relaunch(func(string) error { return want }); !errors.Is(err, want) {
		t.Fatalf("relaunch = %v, want the start error", err)
	}
}
