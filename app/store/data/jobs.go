package data

import (
	"context"
	"sync"
	"time"

	"github.com/goravel/framework/contracts/log"
	"github.com/goravel/framework/contracts/schedule"
	frameworkschedule "github.com/goravel/framework/schedule"

	"rllmx/app/platform/settings"
)

// Job is one piece of upkeep.
type Job struct {
	Name string
	// Cron is the schedule in the Schedule facade's format. Empty means the job
	// has no periodic run and only runs at start.
	Cron string
	// Offset delays each run, so jobs on one schedule do not start together. The
	// Schedule facade has no jitter of its own.
	Offset time.Duration
	// BeforeServe marks the jobs that run before the gate opens, so they never
	// contend with request writes.
	BeforeServe bool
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
	log log.Log
	now func() time.Time

	mu sync.Mutex
	st Status
}

// NewJob wraps j. The facade gives a job no context, so it is passed here and
// checked before every run; now is the clock, replaced in tests.
func NewJob(j Job, ctx context.Context, l log.Log, now func() time.Time) *RunningJob {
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
		r.log.Warningf("maintenance job %s failed: %v", r.Job.Name, err)
	}
}

// Status returns the last outcome.
func (r *RunningJob) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.st
}

// JobSet is the maintenance jobs registered with the Schedule facade.
type JobSet struct {
	jobs    []*RunningJob
	events  []schedule.Event
	enabled bool
	log     log.Log
	now     func() time.Time
}

// NewJobSet wraps each job and builds its named event, which skips a run while
// the last one is still going. With enabled false no event is built: the
// start-up pass is all a secondary instance needs.
func NewJobSet(jobs []Job, enabled bool, ctx context.Context, l log.Log, now func() time.Time) *JobSet {
	set := &JobSet{enabled: enabled, log: l, now: now}
	for _, j := range jobs {
		rj := NewJob(j, ctx, l, now)
		set.jobs = append(set.jobs, rj)
		if j.Cron != "" && (enabled || j.PerInstance) {
			set.events = append(set.events, frameworkschedule.NewCallbackEvent(rj.Run).Cron(j.Cron).Name(j.Name).SkipIfStillRunning())
		}
	}
	return set
}

// Events returns the events for WithSchedule.
func (s *JobSet) Events() []schedule.Event { return s.events }

// LogStart writes the schedule that was registered and the next run of each
// job, in the server's local time.
func (s *JobSet) LogStart() {
	if s.log == nil {
		return
	}
	if !s.enabled {
		s.log.Infof("schedule disabled; start-up maintenance only timezone=%s", time.Local.String())
	} else {
		s.log.Infof("schedule started jobs=%d timezone=%s", len(s.events), time.Local.String())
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

// RunBeforeServe runs the jobs marked for the pre-serve pass, before the gate
// opens.
func (s *JobSet) RunBeforeServe() {
	for _, j := range s.jobs {
		if j.Job.BeforeServe {
			j.runNow()
		}
	}
}

// RunStartup runs every periodic job once, in order. The data runner calls it
// when the stores are open; a failure is recorded and the next job still runs.
func (s *JobSet) RunStartup() {
	for _, j := range s.jobs {
		if !j.Job.BeforeServe {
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
