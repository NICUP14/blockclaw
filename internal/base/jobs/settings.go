package jobs

import (
	"fmt"
	"time"
)

// Settings are the jobs module's timings and limits, from
// /etc/claw/jobs/config.yaml over these defaults (package settings).
// The file etc/jobs/config.yaml lists them with what each does. The jobs
// themselves, the built-in ones included, are files of their own beside it.
type Settings struct {
	// Every is how often the schedules are looked at. Cron works in
	// minutes, so at most a minute never misses one.
	Every time.Duration `yaml:"every" max:"1m"`
	// IdleLeast is the least an idle job waits between runs: the quiet
	// hours are for chores, not for watching.
	IdleLeast time.Duration `yaml:"idle_least"`
	Check     struct {
		// BrokenRetry is how long a job whose check keeps failing waits
		// between full runs, so a broken check does not cost one each time.
		BrokenRetry time.Duration `yaml:"broken_retry"`
	} `yaml:"check"`
	// RunningFor bounds how long a run counts as running when its end is
	// never heard: a run the owner stopped ends without one.
	RunningFor time.Duration `yaml:"running_for"`
	// Notify says whether the jobs' reports make the owner's phone buzz.
	// A report its job marks urgent always does.
	Notify notifySettings `yaml:"notify"`
	// Role is the model role the runs of a job that names none use, and
	// of one naming a role config.yaml lacks.
	Role string `yaml:"role"`
}

// notifySettings say whether the jobs' reports buzz.
type notifySettings struct {
	// JobReport is for every job but a digest: "true", "false" or
	// "when_relevant" (when the run, or the check, finds it worth it).
	JobReport string `yaml:"job_report"`
	// Digest is for a job with notify: digest.
	Digest bool `yaml:"digest"`
}

// The values of notify.job_report.
const (
	reportAlways       = "true"
	reportNever        = "false"
	reportWhenRelevant = "when_relevant"
)

// Check holds job_report to its three values.
func (n notifySettings) Check() error {
	switch n.JobReport {
	case reportAlways, reportNever, reportWhenRelevant:
		return nil
	}
	return fmt.Errorf("job_report must be true, false or when_relevant, not %q", n.JobReport)
}

// Defaults are the settings without a file.
func Defaults() Settings {
	var s Settings
	s.Every, s.IdleLeast, s.RunningFor = 30*time.Second, time.Hour, 2*time.Hour
	s.Check.BrokenRetry = 6 * time.Hour
	s.Notify.JobReport, s.Notify.Digest = reportWhenRelevant, true
	s.Role = "fast"
	return s
}

// limits returns the settings in force.
func (j *Jobs) limits() Settings {
	return j.config.Get()
}
