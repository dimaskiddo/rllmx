package data

import (
	"context"
	"sync"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
)

// Job is one piece of upkeep.
type Job struct {
	Name string
	// Cron is the schedule in the scheduler's format. Empty means the job
	// has no periodic run and only runs at start.
	Cron string
	// Offset delays each run, so jobs on one schedule do not start together. The
	// scheduler has no jitter of its own.
	Offset time.Duration
	// SkipStartup keeps the job out of the run at start: a step that rewrites or
	// mass-deletes waits for its cron, so a restart never pays for it.
	SkipStartup bool
	// PerInstance marks a job whose work lives in this process memory alone, as
	// an agent fingerprint does. It is registered even when the scheduler is off:
	// a second instance of a shared database still needs its own copy.
	PerInstance bool
	Run         func(ctx context.Context) error
}

// Status is what the API reports about a job.
type Status struct {
	LastStart time.Time
	LastEnd   time.Time
	LastErr   string
	Runs      int
	Failures  int
}

// RunningJob wraps a Job with the application context, a clock and its status.
type RunningJob struct {
	Job Job
	ctx context.Context
	log redactor.Log
	now func() time.Time

	mu sync.Mutex
	st Status
}

// NewJob wraps j. The scheduler gives a job no context, so it is passed here and
// checked before every run; now is the clock, replaced in tests.
func NewJob(j Job, ctx context.Context, l redactor.Log, now func() time.Time) *RunningJob {
	return &RunningJob{Job: j, ctx: ctx, log: l, now: now}
}

// Run waits for the offset, runs the job once and records the outcome. It does
// nothing once the application context has ended, and a failure is logged and
// kept, never raised: upkeep never blocks the start or a request.
func (r *RunningJob) Run() {
	if r.Job.Offset > 0 {
		t := time.NewTimer(r.Job.Offset)
		defer t.Stop()
		select {
		case <-t.C:
		case <-r.ctx.Done():
			return
		}
	}
	r.runNow()
}

// runNow is Run without the offset, for the run at start.
func (r *RunningJob) runNow() {
	if r.ctx.Err() != nil {
		return
	}
	start := r.now()
	err := r.Job.Run(r.ctx)
	end := r.now()

	r.mu.Lock()
	r.st.LastStart, r.st.LastEnd = start, end
	r.st.Runs++
	r.st.LastErr = ""
	if err != nil {
		r.st.LastErr = err.Error()
		r.st.Failures++
	}
	r.mu.Unlock()
	if err != nil {
		r.log.Warnf("maintenance job %s failed: %v", r.Job.Name, err)
	}
}

// Status returns the last outcome.
func (r *RunningJob) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.st
}

// Scheduled is one job a cron should start: its spec and the run to call.
type Scheduled struct {
	Name string
	Spec string
	Run  func()
}

// JobSet is the maintenance jobs of one process.
type JobSet struct {
	jobs      []*RunningJob
	scheduled []Scheduled
	enabled   bool
	log       redactor.Log
	now       func() time.Time
}

// NewJobSet wraps each job and builds its named event, which skips a run while
// the last one is still going. With enabled false no event is built: the
// start-up pass is all a secondary instance needs.
func NewJobSet(jobs []Job, enabled bool, ctx context.Context, l redactor.Log, now func() time.Time) *JobSet {
	set := &JobSet{enabled: enabled, log: l, now: now}
	for _, j := range jobs {
		rj := NewJob(j, ctx, l, now)
		set.jobs = append(set.jobs, rj)
		if j.Cron != "" && (enabled || j.PerInstance) {
			set.scheduled = append(set.scheduled, Scheduled{Name: j.Name, Spec: j.Cron, Run: rj.Run})
		}
	}
	return set
}

// Scheduled returns the jobs a cron starts, each already skipping a run while
// its previous one is still going.
func (s *JobSet) Scheduled() []Scheduled { return s.scheduled }

// LogStart writes the schedule that was registered and the next run of each
// job, in the server's local time.
func (s *JobSet) LogStart() {
	if s.log == nil {
		return
	}
	if !s.enabled {
		s.log.Infof("schedule disabled; start-up maintenance only timezone=%s", time.Local.String())
	} else {
		s.log.Infof("schedule started jobs=%d timezone=%s", len(s.scheduled), time.Local.String())
	}
	for _, rj := range s.jobs {
		if !s.enabled && !rj.Job.PerInstance {
			continue
		}
		if rj.Job.Cron == "" {
			s.log.Infof("schedule job=%s next=start-up only", rj.Job.Name)
			continue
		}
		next := "unknown"
		if parsed, err := settings.ParseCron(rj.Job.Cron); err == nil {
			next = parsed.Next(s.now()).Add(rj.Job.Offset).Format(time.RFC3339)
		}
		s.log.Infof("schedule job=%s cron=%q offset=%s next=%s", rj.Job.Name, rj.Job.Cron, rj.Job.Offset, next)
	}
}

// RunStartup runs every periodic job once, in order, except the ones marked to
// wait for their cron. The data runner calls it when the stores are open; a
// failure is recorded and the next job still runs.
func (s *JobSet) RunStartup() {
	for _, j := range s.jobs {
		if !j.Job.SkipStartup {
			j.runNow()
		}
	}
}

// Status returns the status of a job by name.
func (s *JobSet) Status(name string) (Status, bool) {
	for _, j := range s.jobs {
		if j.Job.Name == name {
			return j.Status(), true
		}
	}
	return Status{}, false
}
