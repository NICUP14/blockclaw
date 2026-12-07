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
		// OutputChars bounds a check's output kept for next time and
		// shown to the judgement.
		OutputChars int `yaml:"output_chars"`
		// ErrorChars bounds a failed check call's error, as the run sees it.
		ErrorChars int `yaml:"error_chars"`
		// BrokenRetry is how long a job whose check keeps failing waits
		// between full runs, so a broken check does not cost one each time.
		BrokenRetry time.Duration `yaml:"broken_retry"`
	} `yaml:"check"`
	// RunningFor bounds how long a run counts as running when its end is
	// never heard: a run the owner stopped ends without one.
	RunningFor time.Duration `yaml:"running_for"`
	// Overview is /jobs and jobs.list.
	Overview struct {
		PromptChars   int `yaml:"prompt_chars"`
		NotebookChars int `yaml:"notebook_chars"`
	} `yaml:"overview"`
	// Runs is jobs.runs, the list of a job's runs.
	Runs runsSettings `yaml:"runs"`
	// Notify says whether the jobs' reports make the owner's phone buzz.
	// A report its job marks urgent always does.
	Notify notifySettings `yaml:"notify"`
}

// runsSettings are what jobs.runs lists when the call does not say.
type runsSettings struct {
	// Window is how far back it looks.
	Window time.Duration `yaml:"window"`
	// Default is how many runs it lists, and Most the most whatever the
	// call says.
	Default int `yaml:"default"`
	Most    int `yaml:"most"`
}

// Check holds the default to the most.
func (r runsSettings) Check() error {
	if r.Default > r.Most {
		return fmt.Errorf("runs: default (%d) is more than most (%d)", r.Default, r.Most)
	}
	return nil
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
	s.Check.OutputChars, s.Check.ErrorChars, s.Check.BrokenRetry = 24000, 300, 6*time.Hour
	s.Overview.PromptChars, s.Overview.NotebookChars = 160, 160
	s.Runs.Window, s.Runs.Default, s.Runs.Most = 7*24*time.Hour, 30, 200
	s.Notify.JobReport, s.Notify.Digest = reportWhenRelevant, true
	return s
}

// limits returns the settings in force.
func (j *Jobs) limits() Settings {
	if j.config == nil {
		return Defaults()
	}
	return j.config.Get()
}
