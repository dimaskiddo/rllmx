package bootstrap

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/providers"
	"github.com/dimaskiddo/rllmx/internal/store/data"
)

// scheduleGrace bounds how long a stop waits for a running job. The jobs end
// with the process context, so this only covers one that is mid-statement.
const scheduleGrace = 10 * time.Second

// scheduleRunner starts the maintenance crons. A job whose previous run is
// still going is skipped, so a slow upkeep never overlaps itself, and a job that
// panics is logged instead of ending the process.
type scheduleRunner struct {
	set *data.JobSet
	ctx context.Context
	log redactor.Log

	mu   sync.Mutex
	done chan struct{}
}

func newScheduleRunner(app *providers.App) providers.Runner {
	if len(app.Data().Jobs.Scheduled()) == 0 {
		return nil
	}
	return &scheduleRunner{set: app.Data().Jobs, ctx: app.Context(), log: app.Log}
}

func (r *scheduleRunner) Run() error {
	done := make(chan struct{})
	r.mu.Lock()
	r.done = done
	r.mu.Unlock()
	defer close(done)
	c := cron.New(
		cron.WithLocation(time.Local),
		cron.WithParser(settings.Parser()),
		cron.WithLogger(cronLog{r.log}),
		// Recover sits inside the skip: a panic that passed through it would never
		// hand the skip its token back, and every later run would be skipped.
		cron.WithChain(cron.SkipIfStillRunning(cronLog{r.log}), cron.Recover(cronLog{r.log})),
	)
	for _, s := range r.set.Scheduled() {
		if _, err := c.AddFunc(s.Spec, s.Run); err != nil {
			// The expressions are validated at start, so this is a bug in the
			// program rather than an operator value.
			return err
		}
	}
	c.Start()
	<-r.ctx.Done()
	stopped := c.Stop()
	t := time.NewTimer(scheduleGrace)
	defer t.Stop()
	select {
	case <-stopped.Done():
	case <-t.C:
	}
	return nil
}

// Shutdown waits for Run to finish stopping the cron, so the stores are not
// closed under a job that is still writing.
func (r *scheduleRunner) Shutdown() error {
	r.mu.Lock()
	done := r.done
	r.mu.Unlock()
	if done == nil {
		return nil
	}
	t := time.NewTimer(scheduleGrace + time.Second)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
	return nil
}

// cronLog sends the scheduler's own lines through the redacting logger; its
// default writes to standard output outside it.
type cronLog struct{ log redactor.Log }

func (l cronLog) Info(msg string, kv ...any) {
	if l.log != nil {
		l.log.Debugf("schedule: %s%s", msg, fields(kv))
	}
}

func (l cronLog) Error(err error, msg string, kv ...any) {
	if l.log != nil {
		l.log.Errorf("schedule: %s: %v%s", msg, err, fields(kv))
	}
}

// fields renders the key and value pairs a scheduler line carries. A panic's
// stack is one of them, and it is the part worth keeping.
func fields(kv []any) string {
	out := ""
	for i := 0; i+1 < len(kv); i += 2 {
		out += fmt.Sprintf(" %v=%v", kv[i], kv[i+1])
	}
	return out
}
