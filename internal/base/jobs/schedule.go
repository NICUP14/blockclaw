package jobs

import (
	"context"
	"strings"
	"time"
)

// The scheduler is the module's own thread (contract.Runner): every half
// minute (the settings' every) it reads the job files afresh and starts each job whose time has
// come. A job scheduled for when Claw is idle is started instead when
// the kernel says it is (Idle), if it last ran long enough ago. When a job
// last started is kept with the job's other state, so a restart of Claw
// neither repeats a run nor forgets one.

// Run implements contract.Runner: it starts due jobs until ctx ends,
// looking every "every" of the settings (read afresh each time).
func (j *Jobs) Run(ctx context.Context) error {
	for {
		j.startDue(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(j.limits().Every):
		}
	}
}

// startDue starts every job that is due, but one switched off. Job files are read afresh each
// time, so a job that was just created or edited is picked up without a
// restart.
func (j *Jobs) startDue(ctx context.Context) {
	jobs, problems := j.files.List()
	j.reportBrokenFiles(problems)
	now := j.host.Now()
	for _, job := range jobs {
		if ctx.Err() != nil {
			return
		}
		next, err := j.nextRun(job)
		if err != nil {
			j.host.Logger().Error("could not check a job", "job", job.Name, "error", err)
			continue
		}
		if next.IsZero() || next.After(now) {
			continue
		}
		if job.off {
			// A slot that passes while the job is switched off is
			// skipped, not saved up: switched on, it runs at its next.
			j.files.writeState(job.Name, "last-run", now.Format(time.RFC3339))
			continue
		}
		j.startNow(ctx, job, now)
	}
}

// Idle implements contract.IdleListener: it starts every job scheduled
// for when Claw is idle whose last run is long enough ago, but one
// switched off.
func (j *Jobs) Idle(ctx context.Context) {
	jobs, _ := j.files.List()
	now := j.host.Now()
	for _, job := range jobs {
		schedule, err := parseSchedule(job.Schedule)
		if err != nil || !schedule.idle() || job.off || ctx.Err() != nil {
			continue
		}
		last, err := time.Parse(time.RFC3339, j.files.readState(job.Name, "last-run"))
		if err == nil && now.Sub(last) < max(schedule.idleEvery, j.limits().IdleLeast) {
			continue
		}
		j.startNow(ctx, job, now)
	}
}

// startNow starts a job. The run is recorded before it starts: a job that
// crashes Claw must not be started again in a loop.
func (j *Jobs) startNow(ctx context.Context, job Job, now time.Time) {
	j.files.writeState(job.Name, "last-run", now.Format(time.RFC3339))
	if err := j.start(ctx, job); err != nil {
		j.host.Logger().Error("could not start a job", "job", job.Name, "error", err)
	}
}

// reportBrokenFiles logs the job files that could not be read, once for
// each change in what is broken rather than every half minute.
func (j *Jobs) reportBrokenFiles(problems []error) {
	messages := make([]string, len(problems))
	for i, problem := range problems {
		messages[i] = problem.Error()
	}
	joined := strings.Join(messages, "\n")
	j.mu.Lock()
	changed := joined != j.lastBroken
	j.lastBroken = joined
	j.mu.Unlock()
	if changed {
		for _, problem := range problems {
			j.host.Logger().Warn("job file ignored", "error", problem)
		}
	}
}

// nextRun returns when a job will next start: the first slot of its
// schedule after its last run, or after it was first seen if it never ran.
// After Claw was down, a job that missed several runs starts once, not
// once per missed run. A job run when Claw is idle has no time: zero.
func (j *Jobs) nextRun(job Job) (time.Time, error) {
	schedule, err := parseSchedule(job.Schedule)
	if err != nil || schedule.idle() {
		return time.Time{}, err
	}
	last, err := time.Parse(time.RFC3339, j.files.readState(job.Name, "last-run"))
	if err != nil {
		// Never run (or its record is unreadable): measured from when it
		// was first seen, so creating a job never runs it for a slot that
		// had already passed.
		j.mu.Lock()
		seen, known := j.firstSeen[job.Name]
		if !known {
			seen = j.host.Now()
			j.firstSeen[job.Name] = seen
		}
		j.mu.Unlock()
		last = seen
	}
	return schedule.cron.Next(last), nil
}
