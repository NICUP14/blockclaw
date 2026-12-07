package jobs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/base/internal/hosttest"
	"blockclaw/internal/contract"
)

// clock moves a module's host to a time of day on Monday 30 November 2026
// and lets the scheduler look.
type clock struct {
	t    *testing.T
	jobs *Jobs
	host *hosttest.Host
}

func newClock(t *testing.T, start string) *clock {
	t.Helper()
	j, host := openJobs(t)
	c := &clock{t: t, jobs: j, host: host}
	c.set(start)
	return c
}

func (c *clock) set(at string) {
	parsed, err := time.ParseInLocation("2006-01-02 15:04", "2026-11-30 "+at, time.Local)
	if err != nil {
		c.t.Fatal(err)
	}
	c.host.Clock = parsed
}

func (c *clock) at(at string) {
	c.set(at)
	c.jobs.startDue(context.Background())
}

func (c *clock) started() int { return len(c.host.Tasks()) }

func TestTheSchedulerRunsJobsOnSchedule(t *testing.T) {
	c := newClock(t, "07:00")
	c.jobs.files.Save(Job{Name: "morning-mail", Schedule: "40 7 * * 1-5", Prompt: "Triage mail.", Chat: "inbox", Role: "fast",
		Mode: ModeRead, Notify: NotifyDigest, Intent: []string{"triage my mail every weekday"}})

	c.at("07:00")
	c.at("07:39")
	if c.started() != 0 {
		t.Fatalf("the job ran before its time: %v", c.host.Tasks())
	}
	c.at("07:40")
	if c.started() != 1 {
		t.Fatalf("the job did not run at 07:40: %v", c.host.Tasks())
	}
	// The task carries everything about the job the kernel needs.
	task := c.host.Tasks()[0]
	if task.Label != "morning-mail" || task.Chat != "inbox" || task.Role != "fast" || !task.ReadOnly || task.Level != contract.LevelUrgent ||
		len(task.Intent) != 1 || task.Intent[0] != "triage my mail every weekday" {
		t.Errorf("task = %+v", task)
	}
	c.at("07:40") // the same minute, checked again half a minute later
	c.at("12:00")
	if c.started() != 1 {
		t.Errorf("the job ran %d times in one day", c.started())
	}

	next, err := c.jobs.nextRun(Job{Name: "morning-mail", Schedule: "40 7 * * 1-5"})
	if err != nil || next.Day() != 1 || next.Hour() != 7 || next.Minute() != 40 {
		t.Errorf("nextRun = %v, %v; want Tuesday 07:40", next, err)
	}
}

func TestMissedRunsAreCaughtUpOnce(t *testing.T) {
	c := newClock(t, "07:00")
	c.jobs.files.Save(Job{Name: "hourly", Schedule: "0 * * * *", Prompt: "Look."})
	c.at("07:00") // the scheduler's first look, as at start-up
	c.at("08:00")
	if c.started() != 1 {
		t.Fatalf("started = %d", c.started())
	}
	// Claw was down from 08:00 to 13:30: five runs were missed.
	c.at("13:30")
	c.at("13:31")
	if c.started() != 2 {
		t.Errorf("after a gap the job ran %d more times, want exactly once", c.started()-1)
	}
}

func TestANewJobIsPickedUpWithoutARestartAndDoesNotRunAtOnce(t *testing.T) {
	c := newClock(t, "07:00")
	c.at("09:00")
	// Created at 09:10 with a schedule whose last slot was 09:00.
	c.jobs.files.Save(Job{Name: "hourly", Schedule: "0 * * * *", Prompt: "Look."})
	c.at("09:10")
	c.at("09:30")
	if c.started() != 0 {
		t.Fatalf("a job that was just created ran for a slot that had passed: %v", c.host.Tasks())
	}
	c.at("10:00")
	if c.started() != 1 {
		t.Errorf("the new job did not run at its next slot: %v", c.host.Tasks())
	}
}

func TestAFailingStartIsNotRetriedInALoop(t *testing.T) {
	c := newClock(t, "07:00")
	c.host.FailTask = errors.New("queue full")
	c.jobs.files.Save(Job{Name: "hourly", Schedule: "0 * * * *", Prompt: "Look."})
	c.at("07:00")
	c.at("08:00")
	c.at("08:01")
	c.at("08:02")
	if c.started() != 1 {
		t.Errorf("a failed start was retried %d times within the same slot", c.started()-1)
	}
}

func TestTheLastRunSurvivesARestart(t *testing.T) {
	c := newClock(t, "07:00")
	c.jobs.files.Save(Job{Name: "hourly", Schedule: "0 * * * *", Prompt: "Look."})
	c.at("07:00")
	c.at("08:00")
	// A new module over the same folder, as after a restart at 08:30.
	reopened, err := open(c.host)
	if err != nil {
		t.Fatal(err)
	}
	c.jobs = reopened.(*Jobs)
	c.at("08:30")
	if c.started() != 1 {
		t.Errorf("a restart ran the job again: %d runs", c.started())
	}
	c.at("09:00")
	if c.started() != 2 {
		t.Errorf("the next slot after a restart did not run: %d runs", c.started())
	}
}

// A job scheduled for when Claw is idle runs only when the kernel says
// it is, and at most once in its interval however often that is; the
// scheduler's clock never starts it.
func TestAnIdleJobRunsWhenIdleAtMostAtItsInterval(t *testing.T) {
	c := newClock(t, "07:00")
	c.jobs.files.Save(Job{Name: "cleanup", Schedule: "idle 24h", Prompt: "Clean up."})
	idle := func(at string) {
		c.set(at)
		c.jobs.Idle(context.Background())
	}
	c.at("07:00")
	c.at("23:59")
	if c.started() != 0 {
		t.Fatalf("the scheduler started an idle job: %v", c.host.Tasks())
	}
	idle("08:00")
	if c.started() != 1 || c.host.Tasks()[0].Label != "cleanup" {
		t.Fatalf("the first idle spell did not run it: %v", c.host.Tasks())
	}
	idle("10:00")
	idle("23:00")
	if c.started() != 1 {
		t.Errorf("the job ran %d times within its interval", c.started())
	}
	// A day later, after a restart, the next idle spell runs it again.
	reopened, err := open(c.host)
	if err != nil {
		t.Fatal(err)
	}
	c.jobs = reopened.(*Jobs)
	c.host.Clock = c.host.Clock.Add(10 * time.Hour) // 09:00 the next day
	c.jobs.Idle(context.Background())
	if c.started() != 2 {
		t.Errorf("the job did not run once its interval had passed: %d runs", c.started())
	}
	// It has no time of its own to show.
	if overview := c.jobs.overview(); !strings.Contains(overview, "job cleanup (idle 24h): Clean up.") {
		t.Errorf("overview =\n%s", overview)
	}
	// The built-in cleanup waits for an idle hour too.
	if job, err := parseJob([]byte(shippedJobs(t)["retention"])); err != nil || job.Schedule != "idle 24h" {
		t.Errorf("retention = %+v, %v", job, err)
	}
}

func TestTheSchedulerStopsWithItsContext(t *testing.T) {
	j, _ := openJobs(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- j.Run(ctx) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the scheduler did not stop")
	}
}
