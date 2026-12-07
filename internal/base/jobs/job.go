package jobs

// A job is a small YAML file: a name, a schedule and a prompt, and for a
// watch an end condition, a check and a notebook. Every run is a fresh
// task, started the same way as one from chat and held to the same guard.
// Reports such as the daily digest are ordinary jobs: changing one means
// editing its prompt.
//
// Job files live in two places (jobFiles). The agent's own jobs are in the
// module's folder, where its tools write. The protected jobs, which it
// cannot write, are the owner's, in the module's folder in /etc/claw,
// which is root's: the ones Claw ships (etc/jobs, which bootstrap
// installs there and the owner edits in place), a block's, and the
// owner's own. The binary holds no second copy, so a job's schedule changes
// in one place, without a new binary. config.yaml beside them is the
// module's settings, not a job.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	"gopkg.in/yaml.v3"

	"blockclaw/internal/contract"
	"blockclaw/internal/settings"
)

// Job modes.
const (
	// ModeDefault runs under the same guard as any task.
	ModeDefault = ""
	// ModeRead limits the job to read-class tools, for jobs that should
	// only look and report.
	ModeRead = "read"
)

// Which notification policy a job's report falls under.
const (
	NotifyJobReport = ""       // the job_report line of the notify block
	NotifyDigest    = "digest" // the digest line
)

// Job is one scheduled job.
type Job struct {
	Name string `yaml:"name"`
	// Schedule is a five-field cron expression, such as "40 7 * * 1-5",
	// or "idle" for a chore run when Claw is idle, followed by how
	// often at most, such as "idle 24h" (see parseSchedule).
	Schedule string `yaml:"schedule"`
	// Chat names the chat the job reports in; empty means the module's
	// own chat, Jobs (runChat).
	Chat   string `yaml:"chat,omitempty"`
	Prompt string `yaml:"prompt"`
	Mode   string `yaml:"mode,omitempty"`
	Notify string `yaml:"notify,omitempty"`
	// Intent holds the owner's messages that asked for this job. The
	// classifier judges the job's actions against them, so a job the agent
	// created cannot approve its own actions through its prompt.
	Intent []string `yaml:"intent,omitempty"`
	// Role is the model role its runs use; empty means default.
	Role string `yaml:"role,omitempty"`
	// Until, for a job that watches for something, says when it is done.
	// The run that finds it so deletes the job.
	Until string `yaml:"until,omitempty"`
	// Check, if set, is a list of read-only tool calls that answer the
	// job's question. They run first, without a model, and a full run
	// starts only when their output changed in a way that matters.
	Check []contract.Call `yaml:"check,omitempty"`
	// Notebook is what the job's runs keep for the next one: where to
	// look, how to check, what was found last time.
	Notebook string `yaml:"notebook,omitempty"`
	// KeepNotebook false says the job's runs keep no notebook: none is
	// asked for, none is accepted, and one kept before is not shown. A
	// chore that needs no memory between runs stays clean this way, since
	// a notebook counts as outside content. Unset means true.
	KeepNotebook *bool `yaml:"keep_notebook,omitempty"`

	// protected is set on a job the agent cannot write: the owner's. It is
	// where the job was found, never part of a file.
	protected bool
	// off is set on a job switched off in chat (jobs.switch). It is kept
	// with the job's other state, never in a file, so the owner's jobs can
	// be switched off too, and one way serves every job.
	off bool
}

// keepsNotebook reports whether the job's runs keep a notebook.
func (j Job) keepsNotebook() bool { return j.KeepNotebook == nil || *j.KeepNotebook }

// Watches reports whether the job watches for something rather than doing
// a recurring chore: it has an end condition or a check.
func (j Job) Watches() bool { return j.Until != "" || len(j.Check) > 0 }

// validJobName is the shape of a job name; it is also the file name.
var validJobName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,60}$`)

// settingsName is the name a job cannot have: the module's settings file,
// config.yaml, sits among the owner's jobs.
var settingsName = strings.TrimSuffix(settings.FileName, ".yaml")

// isJobName reports whether name can name a job.
func isJobName(name string) bool { return validJobName.MatchString(name) && name != settingsName }

// parseJob decodes and validates a job file.
func parseJob(data []byte) (Job, error) {
	var job Job
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&job); err != nil {
		if errors.Is(err, io.EOF) {
			return Job{}, errors.New("the job file is empty")
		}
		return Job{}, errors.New(strings.TrimPrefix(err.Error(), "yaml: "))
	}
	if !job.keepsNotebook() {
		job.Notebook = ""
	}
	return job, job.Validate()
}

// Validate checks a job's fields.
func (j Job) Validate() error {
	if !isJobName(j.Name) {
		return fmt.Errorf("job name %q must be lower-case letters, digits and dashes, starting with a letter, and not %s", j.Name, settingsName)
	}
	if _, err := parseSchedule(j.Schedule); err != nil {
		return fmt.Errorf("job %s: %w", j.Name, err)
	}
	if strings.TrimSpace(j.Prompt) == "" {
		return fmt.Errorf("job %s: prompt is required", j.Name)
	}
	if j.Mode != ModeDefault && j.Mode != ModeRead {
		return fmt.Errorf("job %s: mode %q must be left out or be read", j.Name, j.Mode)
	}
	if j.Notify != NotifyJobReport && j.Notify != NotifyDigest {
		return fmt.Errorf("job %s: notify %q must be left out or be digest", j.Name, j.Notify)
	}
	for i, call := range j.Check {
		if !strings.Contains(call.Tool, ".") {
			return fmt.Errorf("job %s: check %d: %q is not an ability.tool name", j.Name, i+1, call.Tool)
		}
	}
	return nil
}

// fiveFields reads the five standard cron fields and nothing else: no
// @every or @daily, which the documentation does not promise.
var fiveFields = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// idleSchedule starts a schedule that runs a job when Claw is idle.
const idleSchedule = "idle"

// schedule is when a job runs: at the slots of a cron expression, or when
// Claw is idle (contract.IdleListener), at most once every idleEvery.
type schedule struct {
	cron      cron.Schedule
	idleEvery time.Duration
}

func (s schedule) idle() bool { return s.cron == nil }

// parseSchedule reads a schedule: five cron fields, or "idle" and a
// duration such as "idle 24h".
func parseSchedule(expression string) (schedule, error) {
	fields := strings.Fields(expression)
	switch {
	case len(fields) == 0:
		return schedule{}, errors.New("schedule is required: five cron fields such as \"30 20 * * *\", or \"idle 24h\" for a chore run when Claw is idle, at most once a day")
	case fields[0] == idleSchedule:
		if len(fields) != 2 {
			return schedule{}, fmt.Errorf("schedule %q says idle without how often at most: write it as \"idle 24h\"", expression)
		}
		// Its least (the settings' idle_least) is held by the scheduler,
		// and by save for the agent's jobs, not by the file's format.
		every, err := time.ParseDuration(fields[1])
		if err != nil || every <= 0 {
			return schedule{}, fmt.Errorf("schedule %q: after idle comes how often at most, such as 24h or 168h", expression)
		}
		return schedule{idleEvery: every}, nil
	case len(fields) != 5:
		return schedule{}, fmt.Errorf("schedule %q is not a cron expression: it has %d fields, not five such as \"30 20 * * *\"", expression, len(fields))
	}
	parsed, err := fiveFields.Parse(expression)
	if err != nil {
		return schedule{}, fmt.Errorf("schedule %q is not a cron expression: %v", expression, err)
	}
	return schedule{cron: parsed}, nil
}

// errNoJob says a job does not exist; errOff that the owner switched it
// off. Neither is a broken file.
var (
	errNoJob = errors.New("there is no job named")
	errOff   = errors.New("the owner switched off the job")
)

// errProtected is the answer to the agent changing a protected job.
var errProtected = errors.New("is protected: only the owner can change or delete it, on the host; jobs.switch switches it off or on")

func protectedError(name string) error { return fmt.Errorf("%s %w", name, errProtected) }

// jobFiles are the job files, one YAML file per job, named after it, read
// afresh every time. Where a name has both, the owner's file wins over the
// agent's. An empty file of the owner's (or a link to /dev/null) switches
// off the job of its name.
type jobFiles struct {
	// dir is the agent's: the module's folder, which only Claw writes.
	dir string
	// owner is the owner's folder of protected jobs; "" means none.
	owner string
}

func (f jobFiles) path(name string) string { return filepath.Join(f.dir, name+".yaml") }

// protectedJob returns the owner's job of a name, and whether there is
// one. A name the owner switched off is protected and answers errOff.
func (f jobFiles) protectedJob(name string) (Job, bool, error) {
	if !isJobName(name) || f.owner == "" {
		return Job{}, false, nil
	}
	path := filepath.Join(f.owner, name+".yaml")
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Job{}, false, nil
	case err != nil:
		// Unreadable is still the owner's: the agent may not take the name.
		return Job{}, true, err
	case len(bytes.TrimSpace(data)) == 0:
		return Job{}, true, fmt.Errorf("%w %s", errOff, name)
	}
	job, err := parseNamed(path, name, data)
	if err != nil {
		return Job{}, true, err
	}
	job.protected = true
	// The owner's file is root's, so a run keeps its notebook with the
	// job's other state.
	if notebook := f.readState(name, "notebook"); notebook != "" && job.keepsNotebook() {
		job.Notebook = notebook
	}
	return job, true, nil
}

// isProtected reports whether the agent may not write a job of this name.
func (f jobFiles) isProtected(name string) bool {
	_, protected, _ := f.protectedJob(name)
	return protected
}

// parseNamed reads a job file and checks that it is named after its job.
func parseNamed(path, name string, data []byte) (Job, error) {
	job, err := parseJob(data)
	if err != nil {
		return Job{}, fmt.Errorf("%s: %w", path, err)
	}
	if job.Name != name {
		return Job{}, fmt.Errorf("%s: the file must be named %s.yaml after its job", path, job.Name)
	}
	return job, nil
}

// List returns the jobs that run, by name, and one error per file that
// could not be loaded. A broken file never hides the others.
func (f jobFiles) List() ([]Job, []error) {
	names := map[string]bool{}
	for _, dir := range []string{f.dir, f.owner} {
		if dir == "" {
			continue
		}
		files, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
		for _, file := range files {
			if name := strings.TrimSuffix(filepath.Base(file), ".yaml"); name != settingsName {
				names[name] = true
			}
		}
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)

	var jobs []Job
	var problems []error
	for _, name := range sorted {
		job, err := f.Get(name)
		switch {
		case errors.Is(err, errOff):
		case err != nil:
			problems = append(problems, err)
		default:
			jobs = append(jobs, job)
		}
	}
	return jobs, problems
}

// Get returns one job, from wherever it lives, and whether it was
// switched off in chat.
func (f jobFiles) Get(name string) (Job, error) {
	job, err := f.load(name)
	if err == nil {
		job.off = f.readState(name, "off") != ""
	}
	return job, err
}

// load reads one job's file, from wherever it lives.
func (f jobFiles) load(name string) (Job, error) {
	if !isJobName(name) {
		return Job{}, fmt.Errorf("%q is not a job name", name)
	}
	if job, protected, err := f.protectedJob(name); protected {
		return job, err
	}
	data, err := os.ReadFile(f.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return Job{}, fmt.Errorf("%w %q", errNoJob, name)
	}
	if err != nil {
		return Job{}, err
	}
	return parseNamed(f.path(name), name, data)
}

// Save writes one of the agent's jobs, creating or replacing its file.
func (f jobFiles) Save(job Job) error {
	if err := job.Validate(); err != nil {
		return err
	}
	if f.isProtected(job.Name) {
		return protectedError(job.Name)
	}
	data, err := yaml.Marshal(job)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		return err
	}
	// Write to a temporary file first so a crash never leaves half a job.
	temporary := f.path(job.Name) + ".tmp"
	if err := os.WriteFile(temporary, data, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, f.path(job.Name))
}

// Delete removes one of the agent's jobs.
func (f jobFiles) Delete(name string) error {
	if !isJobName(name) {
		return fmt.Errorf("%q is not a job name", name)
	}
	if f.isProtected(name) {
		return protectedError(name)
	}
	err := os.Remove(f.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w %q", errNoJob, name)
	}
	return err
}

// --- what a job keeps between runs ----------------------------------------------

// A job keeps when it last started, its check's last output, when its
// check last failed, when it was switched off in chat and, for a protected
// job, its notebook in small files
// next to the agent's job files, so everything about jobs stays in the
// module's own folder.

func (f jobFiles) statePath(name, what string) string {
	sum := sha256.Sum256([]byte(name))
	return filepath.Join(f.dir, ".state", name+"-"+hex.EncodeToString(sum[:4])+"."+what)
}

func (f jobFiles) readState(name, what string) string {
	data, _ := os.ReadFile(f.statePath(name, what))
	return string(data)
}

func (f jobFiles) writeState(name, what, value string) error {
	path := f.statePath(name, what)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(value), 0o600)
}
