package jobs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"blockclaw/internal/base/internal/toolcall"
	"blockclaw/internal/contract"
	"blockclaw/internal/textutil"
)

// Every time a job is due, or started by hand, its run is recorded: when,
// and which way it went (run.go). The records are found and read with
// jobs.runs and jobs.run_info, as tasks are with system.tasks and
// system.task. They are kept like tasks, for good, and go with the job
// when it is deleted or a watch ends (forget).

// How a run went: every way the code can end one.
const (
	// runUnchanged: the check's output was what it was last time.
	runUnchanged = "unchanged"
	// runNotWorthTelling: it changed, and the judge found the change not
	// worth telling; Detail is the judge's reason.
	runNotWorthTelling = "not worth telling"
	// runTold: the judge found it worth telling, and the module posted it
	// to the owner itself; Detail is what it said.
	runTold = "told the owner"
	// runStarted: a full run started, as Task; Detail says why.
	runStarted = "started a task"
	// runBroken: the check failed, Detail says how, and a full run
	// started, as Task, which does the job's work without the check.
	runBroken = "check broken"
	// runBrokenWaiting: the check failed again, but a full run started
	// recently, so nothing ran this time.
	runBrokenWaiting = "check broken, waiting"
	// runFailed: the task could not be started, or the finding not
	// posted; Detail is the error.
	runFailed = "could not go on"
)

// Run is one recorded run of a job.
type Run struct {
	// Number counts the job's runs from 1; it is the line of the record.
	Number  int       `json:"-"`
	At      time.Time `json:"at"`
	Outcome string    `json:"outcome"`
	Detail  string    `json:"detail,omitempty"`
	// Task is the task the run started, 0 for none.
	Task int64 `json:"task,omitempty"`
}

// line writes a run on one line, for the list.
func (r Run) line(location *time.Location) string {
	text := fmt.Sprintf("- #%d %s: %s", r.Number, r.At.In(location).Format("Mon 2 Jan 15:04"), r.Outcome)
	if r.Task != 0 {
		text += fmt.Sprintf(", task #%d", r.Task)
	}
	if r.Detail != "" {
		text += ": " + textutil.Flatten(r.Detail)
	}
	return text
}

// record appends a run to the job's records. A run whose record cannot be
// written still happened: it is logged, never refused.
func (j *Jobs) record(name string, run Run) {
	run.At = j.host.Now()
	data, err := json.Marshal(run)
	if err == nil {
		err = j.appendRun(name, data)
	}
	if err != nil {
		j.host.Logger().Warn("could not record a job's run", "job", name, "error", err)
	}
}

func (j *Jobs) appendRun(name string, data []byte) error {
	j.runsMu.Lock()
	defer j.runsMu.Unlock()
	path := j.files.statePath(name, "runs")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(append(data, '\n')); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

// runs reads a job's records, oldest first.
func (j *Jobs) runs(name string) ([]Run, error) {
	j.runsMu.Lock()
	data, err := os.ReadFile(j.files.statePath(name, "runs"))
	j.runsMu.Unlock()
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var runs []Run
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(nil, len(data)+1)
	for number := 1; scanner.Scan(); number++ {
		var run Run
		if json.Unmarshal(scanner.Bytes(), &run) != nil {
			// A line cut short by a crash: the others still count.
			continue
		}
		run.Number = number
		runs = append(runs, run)
	}
	return runs, scanner.Err()
}

// runsArgs are the arguments of jobs.runs and jobs.run_info.
type runsArgs struct {
	Name       string   `json:"name"`
	SinceHours *float64 `json:"since_hours"`
	Limit      int      `json:"limit"`
	Run        int      `json:"run"`
}

// listRuns answers jobs.runs: a job's runs, newest first.
func (j *Jobs) listRuns(raw json.RawMessage) (contract.Result, error) {
	var args runsArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return toolcall.Result("", toolcall.Problemf("invalid arguments: %v", err))
	}
	runs, result := j.runsOf(args.Name)
	if runs == nil {
		return result, nil
	}
	limits := j.limits().Runs
	window := limits.Window
	if args.SinceHours != nil {
		window = time.Duration(*args.SinceHours * float64(time.Hour))
	}
	limit := limits.Default
	if args.Limit > 0 {
		limit = min(args.Limit, limits.Most)
	}
	since := j.host.Now().Add(-window)
	location := j.host.Now().Location()
	var lines []string
	for i := len(runs) - 1; i >= 0 && len(lines) < limit; i-- {
		if runs[i].At.Before(since) {
			break
		}
		lines = append(lines, runs[i].line(location))
	}
	if len(lines) == 0 {
		return contract.TextResult(fmt.Sprintf("%s did not run in that period; its last run was #%d, %s.", args.Name,
			runs[len(runs)-1].Number, runs[len(runs)-1].At.In(location).Format("Mon 2 Jan 15:04"))), nil
	}
	return contract.TextResult(fmt.Sprintf("Runs of %s, newest first (jobs.run_info reads one):\n%s", args.Name, strings.Join(lines, "\n"))), nil
}

// readRun answers jobs.run_info: one run whole.
func (j *Jobs) readRun(raw json.RawMessage) (contract.Result, error) {
	var args runsArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return toolcall.Result("", toolcall.Problemf("invalid arguments: %v", err))
	}
	runs, result := j.runsOf(args.Name)
	if runs == nil {
		return result, nil
	}
	for _, run := range runs {
		if run.Number != args.Run {
			continue
		}
		text := fmt.Sprintf("Run #%d of %s, %s: %s.", run.Number, args.Name, run.At.In(j.host.Now().Location()).Format("Mon 2 Jan 2006 15:04"), run.Outcome)
		if run.Detail != "" {
			text += "\n" + run.Detail
		}
		if run.Task != 0 {
			text += fmt.Sprintf("\nIt started task #%d: read it with system action task.", run.Task)
		}
		return contract.TextResult(text), nil
	}
	return toolcall.Result("", toolcall.Problemf("%s has no run #%d; its runs are #1 to #%d (jobs.runs lists them)", args.Name, args.Run, runs[len(runs)-1].Number))
}

// runsOf reads a job's runs, or says why there are none to show.
func (j *Jobs) runsOf(name string) ([]Run, contract.Result) {
	runs, err := j.runs(name)
	switch {
	case err != nil:
		return nil, contract.ErrorResult(fmt.Sprintf("the runs of %s cannot be read: %v", name, err))
	case len(runs) == 0:
		if _, err := j.files.Get(name); errors.Is(err, errNoJob) {
			return nil, contract.ErrorResult(fmt.Sprintf("%v; jobs.list lists the jobs", err))
		}
		return nil, contract.TextResult(name + " has not run yet.")
	}
	return runs, contract.Result{}
}
