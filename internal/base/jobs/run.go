package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/textutil"
)

// What happens when a job is due. A job with a check runs it first, from
// the cheapest step up, and stops as soon as one settles it:
//
//  1. its read-only calls run without a model; if their output is exactly
//     what it was last time, the run ends there;
//  2. the fast model compares the two outputs with the job's question and
//     says whether the change matters (instructions in prompts/watch.md);
//  3. only a change that needs looking into, or a check that no longer
//     works, starts a full run, which does the job's work without the
//     check. A run never changes the check: the owner does in the job's
//     file, or another task with jobs.save for the agent's own jobs.
//
// decide works out what a due job does: nothing, tell the owner, or start
// a task; start then does it through the host, and records the run
// (runs.go) whichever way it went.

// outcome is what a due job does.
type outcome struct {
	// report, when set, is told to the owner instead of starting a task.
	report *report
	// goal, when set, starts a full run of the job with this as its goal.
	goal string
	// checked are the check's calls when goal holds their output.
	checked []contract.Call
	// run is what is recorded of it: how it went and why. Starting the
	// task fills in its number.
	run Run
	// ended is set when the watch found what it waited for and ended:
	// it is gone, with its runs, so nothing is recorded.
	ended bool
}

// report is a message from a check that settled a run by itself.
type report struct {
	text   string
	urgent bool
}

// start does what a due job asks, and records how it went.
func (j *Jobs) start(ctx context.Context, job Job) error {
	decided := j.decide(ctx, job)
	run := decided.run
	var err error
	switch {
	case decided.report != nil:
		level := j.level(job, false)
		if decided.report.urgent {
			level = contract.LevelUrgent
		}
		err = j.host.Post(ctx, contract.Message{
			Chat: j.reportChat(job), Text: decided.report.text, Level: level,
			// The finding is the message: a press of the reply is the owner's
			// reply to it, so the finding reaches a task only as Claw's
			// message quoted there, never as the owner's words.
			Replies: []string{"Look into it"},
		})
	case decided.goal != "":
		run.Task, err = j.launch(ctx, job, decided.goal, decided.checked)
	}
	if err != nil {
		run = Run{Outcome: runFailed, Detail: err.Error()}
	}
	if !decided.ended {
		j.record(job.Name, run)
	}
	return err
}

// launch starts a full run of a job with goal, and keeps when it started
// until its end is heard (TaskEnded), so a run started by hand never
// doubles one still going. checked are the check's calls whose output
// the goal holds, which count as what the run ran. It returns the task's
// number.
func (j *Jobs) launch(ctx context.Context, job Job, goal string, checked []contract.Call, asked ...string) (int64, error) {
	// For a run started by hand, also the owner's messages that asked
	// for it.
	intent := append(judgedOn(job), asked...)
	j.mu.Lock()
	j.running[job.Name] = j.host.Now()
	j.mu.Unlock()
	task, err := j.host.StartTask(ctx, contract.TaskRequest{
		Chat: runChat(job), Goal: goal, Intent: intent, Role: j.role(job),
		ReadOnly: job.Mode == ModeRead, Ran: checked, Label: job.Name, Level: j.level(job, true),
	})
	if err != nil {
		j.ended(job.Name)
	}
	return task, err
}

// level is how much a job's report asks of the owner's attention, from the
// notify settings: a run's result, or a report its check settled, which is
// worth telling by then. A digest buzzes when the owner wants digests to;
// another report always, never, or when it is worth it: a check's report
// always is, and a run's result is when the run marks it important. A
// report marked urgent buzzes whatever these say.
func (j *Jobs) level(job Job, run bool) contract.Level {
	notify := j.limits().Notify
	always := notify.JobReport == reportAlways
	never := notify.JobReport == reportNever
	if job.Notify == NotifyDigest {
		always, never = notify.Digest, !notify.Digest
	}
	switch {
	case never:
		return contract.LevelQuiet
	case always && run:
		return contract.LevelUrgent // every result buzzes, not only the important ones
	}
	return contract.LevelNormal
}

// runningSince returns when the job's run that has not ended yet started.
func (j *Jobs) runningSince(name string) (time.Time, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	started, ok := j.running[name]
	if !ok || j.host.Now().Sub(started) >= j.limits().RunningFor {
		return time.Time{}, false
	}
	return started, true
}

// ended forgets that a job's run is going.
func (j *Jobs) ended(name string) {
	j.mu.Lock()
	delete(j.running, name)
	j.mu.Unlock()
}

// asked is what the owner asked of one run started by hand, beside what
// its job does.
type asked struct {
	// request is what the run is asked also to do, in the agent's words;
	// "" for nothing more.
	request string
	// intent is the owner's messages of the task that asked: the run is
	// judged against them too, never against the request's wording.
	intent []string
}

// runNow starts one full run of a job at once, because the owner asked:
// as its schedule would start it, but without its check, which could
// settle the run without doing what was asked, and without touching its
// schedule. A job switched off in chat runs this once and stays off. It returns what to tell the owner, and whether it started;
// list is what lists the jobs for whoever asked.
func (j *Jobs) runNow(ctx context.Context, name, list string, also asked) (string, bool) {
	job, err := j.files.Get(name)
	switch {
	case errors.Is(err, errOff):
		return fmt.Sprintf("%v: it does not run while its file in /etc/claw/jobs is empty", err), false
	case errors.Is(err, errNoJob):
		return fmt.Sprintf("%v; %s lists them", err, list), false
	case err != nil:
		return fmt.Sprintf("job %s cannot be read, so it cannot run: %v", name, err), false
	}
	if since, running := j.runningSince(name); running {
		return fmt.Sprintf("%s is already running: its run started at %s and has not finished",
			name, since.In(j.host.Now().Location()).Format("Mon 2 Jan 15:04")), false
	}
	task, err := j.launch(ctx, job, goal(job, "", also.request), nil, also.intent...)
	if err != nil {
		j.record(name, Run{Outcome: runFailed, Detail: "started by hand: " + err.Error()})
		return fmt.Sprintf("the run of %s could not start: %v", name, err), false
	}
	j.record(name, Run{Outcome: runStarted, Task: task, Detail: "started by hand"})
	if job.off {
		return fmt.Sprintf("Started a run of %s now; it reports in the chat %s. It stays switched off.", name, j.reportChat(job)), true
	}
	return fmt.Sprintf("Started a run of %s now; it reports in the chat %s. Its schedule is unchanged.", name, j.reportChat(job)), true
}

// role is the model role a job's runs use: the one it names, else the
// jobs' settings' role (fast), as a message goes to a task on fast unless
// it is hard. A job file naming a role that config.yaml does not have
// (written for another setup, or the role was removed since) runs on the
// settings' role rather than not at all; Health names it.
func (j *Jobs) role(job Job) string {
	for _, role := range []string{job.Role, j.limits().Role} {
		if role != "" && slices.Contains(j.host.Roles(), role) {
			return role
		}
	}
	return "" // neither is configured: the task's own default; Health says so
}

// reportChat is where the job's own reports go, those its check settled
// without a run: the chat its last full run reported in, so they follow
// wherever the agent chose to post. Before any run has reported, the job's
// chat.
func (j *Jobs) reportChat(job Job) string {
	return textutil.Or(j.files.readState(job.Name, "thread"), runChat(job))
}

// runChat is the chat a job's runs start in: the one its file names, else
// the module's own. A run is told where it is by where it runs, so its
// posts land there without the model having to name the chat.
func runChat(job Job) string {
	return textutil.Or(strings.TrimSpace(job.Chat), Chat)
}

// decide works out what a due job does, and what to record of it.
func (j *Jobs) decide(ctx context.Context, job Job) outcome {
	if len(job.Check) == 0 {
		return outcome{goal: goal(job, "", ""), run: Run{Outcome: runStarted}}
	}
	output, err := j.runCheck(ctx, job)
	if err != nil {
		if j.retryBrokenCheck(job, err) {
			return outcome{goal: goal(job, "", ""), run: Run{Outcome: runBroken, Detail: err.Error() + "; a full run started instead"}}
		}
		detail := err.Error() + "; a full run started recently"
		if last, parseErr := time.Parse(time.RFC3339, j.files.readState(job.Name, "broken")); parseErr == nil {
			detail = fmt.Sprintf("%v; a full run started %s, and the next may start from %s", err,
				last.In(j.host.Now().Location()).Format("Mon 2 Jan 15:04"),
				last.Add(j.limits().Check.BrokenRetry).In(j.host.Now().Location()).Format("Mon 2 Jan 15:04"))
		}
		return outcome{run: Run{Outcome: runBrokenWaiting, Detail: detail}}
	}
	j.clearBroken(job.Name)

	previous := j.files.readState(job.Name, "output")
	if output == previous {
		return outcome{run: Run{Outcome: runUnchanged}} // nothing changed: no model at all
	}
	j.files.writeState(job.Name, "output", output)

	verdict, err := j.judge(ctx, watchInput{Question: job.Prompt, Until: job.Until, Notebook: job.Notebook, Previous: previous, Current: output})
	switch {
	case err != nil:
		return outcome{goal: goal(job, output, ""), checked: job.Check, run: Run{Outcome: runStarted, Detail: "the check's output changed, and judging it failed: " + err.Error()}}
	case verdict.NeedsRun:
		return outcome{goal: goal(job, output, ""), checked: job.Check, run: Run{Outcome: runStarted, Detail: "the check's output changed, and the judge asked for a full run: " + verdict.Reason}}
	case !verdict.Relevant:
		return outcome{run: Run{Outcome: runNotWorthTelling, Detail: verdict.Reason}}
	}
	found := &report{text: verdict.Summary, urgent: verdict.Urgent}
	ended := verdict.Done && j.end(job.Name)
	if ended {
		found.text += "\n\n" + watchEnded
	}
	return outcome{report: found, run: Run{Outcome: runTold, Detail: verdict.Summary}, ended: ended}
}

// watchEnded is said when a watch found what it waited for.
const watchEnded = "This watch has ended."

// end deletes a watch that found what it waited for, and what it kept,
// and reports whether it did. Only a watch with an end condition ends,
// and never a protected job: a run saying it is done cannot delete a
// chore. A backup is kept, as for a delete.
func (j *Jobs) end(name string) bool {
	j.edit.Lock()
	defer j.edit.Unlock()
	job, err := j.files.Get(name)
	if err != nil || job.protected || job.Until == "" {
		return false
	}
	backup, err := j.backup(job)
	if err != nil {
		j.host.Logger().Error("could not keep a copy of an ended watch", "job", name, "error", err)
		return false
	}
	if err := j.files.Delete(name); err != nil {
		return false
	}
	j.forget(name)
	j.host.Logger().Info("a watch ended", "job", name, "backup", backup)
	return true
}

// judgedOn is what a job's calls are judged against, in its check and
// its runs alike: its prompt, the owner's own or one the classifier let
// the agent save on the owner's words (jobs.save is judged like any
// call, prompt and all). Never its goal, which also holds its notebook
// and what its check read.
func judgedOn(job Job) []string { return []string{job.Prompt} }

// runCheck runs a job's check and returns its output. Each call is made as
// a run of the job: limited to reading, and judged against what the
// job's runs are (judgedOn), with its arguments filled in from the
// notebook's (arguments.go).
func (j *Jobs) runCheck(ctx context.Context, job Job) (string, error) {
	origin := guard.Origin{Chat: job.Chat, Intent: judgedOn(job), ReadOnly: true, Module: Name, Label: job.Name}
	var parts []string
	for _, call := range job.Check {
		if err := j.host.Looks(call); err != nil {
			return "", fmt.Errorf("%s cannot be checked: %w", call.Tool, err)
		}
		filled, err := fillArguments(call.Args, notebookArguments(job.Notebook))
		if err != nil {
			return "", fmt.Errorf("%s cannot be checked: its arguments: %w", call.Tool, err)
		}
		call.Args = filled
		result, err := j.host.Call(ctx, origin, call)
		if err != nil {
			return "", fmt.Errorf("%s failed: %w", call.Tool, err)
		}
		if result.IsError {
			return "", fmt.Errorf("%s failed: %s", call.Tool, strings.TrimSpace(result.Text()))
		}
		parts = append(parts, fmt.Sprintf("## %s\n%s", call.Tool, result.Text()))
	}
	// Past the input guard, as for a task's tool results: saved whole
	// where a run can read it, the beginning shown. Each job keeps only
	// its latest such output: the earlier ones go, unless a run of the
	// job, which may still read one, is going.
	output := strings.Join(parts, "\n\n")
	if most := j.host.InputBytes(); len(output) > most {
		dir := filepath.Join(j.host.Workspace(), "checks", job.Name)
		if _, running := j.runningSince(job.Name); !running {
			os.RemoveAll(dir)
		}
		output = contract.Spill(dir, output, most)
	}
	return output, nil
}

// retryBrokenCheck files a check that does not work, and says whether a
// full run, which does the job's work without the check, should start now.
func (j *Jobs) retryBrokenCheck(job Job, cause error) bool {
	now := j.host.Now()
	last, _ := time.Parse(time.RFC3339, j.files.readState(job.Name, "broken"))
	if !last.IsZero() && now.Sub(last) < j.limits().Check.BrokenRetry {
		return false
	}
	j.files.writeState(job.Name, "broken", now.Format(time.RFC3339))
	j.host.Problem(contract.Problem{Kind: "tool-failure", Where: "job " + job.Name,
		Summary: "the check of job " + job.Name + " does not work", Evidence: cause.Error()})
	return true
}

func (j *Jobs) clearBroken(name string) { os.Remove(j.files.statePath(name, "broken")) }

// goal is what a full run of a job is given: its prompt, then what it
// needs to do it, as data under plain headings. What to do with each is
// the using-jobs skill's, which every run starts with: code gives the
// model data, never instructions. A section with nothing in it is left
// out, but a job that keeps a notebook always shows one, so its run knows
// to write it.
func goal(job Job, checked, request string) string {
	goal := job.Prompt
	section := func(heading, text string) {
		goal += "\n\n# " + heading + "\n" + text
	}
	if job.Until != "" {
		section("Watch ends when", job.Until)
	}
	if request = strings.TrimSpace(request); request != "" {
		section("The owner asks this run also", request)
	}
	if job.keepsNotebook() {
		section("Notebook", textutil.Or(job.Notebook, "(empty)"))
	}
	if checked != "" {
		section("What the check found", checked)
	}
	return goal
}

// --- the judgement -------------------------------------------------------------

// watchInput is what the judgement of a changed output is shown.
type watchInput struct {
	Question string `json:"question"`
	Until    string `json:"until"`
	Notebook string `json:"notebook"`
	// Previous is the check's output last time, "" on its first run.
	Previous string `json:"previous_output"`
	Current  string `json:"current_output"`
}

// watchVerdict is the judgement.
type watchVerdict struct {
	// Relevant is true when the change is worth telling the owner.
	Relevant bool `json:"relevant"`
	// Urgent asks for the owner's phone to buzz.
	Urgent bool `json:"urgent"`
	// Done is true when the watch's until has been met.
	Done bool `json:"done"`
	// NeedsRun asks for a full run: the change needs looking into, or the
	// output no longer looks like what the check expects.
	NeedsRun bool `json:"needs_run"`
	// Summary is what to tell the owner, when Relevant.
	Summary string `json:"summary"`
	// Reason says in a sentence why, kept with the run's record.
	Reason string `json:"reason"`
}

var watchSchema = func() map[string]any {
	boolean := map[string]any{"type": "boolean"}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{"relevant": boolean, "urgent": boolean, "done": boolean, "needs_run": boolean,
			"summary": map[string]any{"type": "string"}, "reason": map[string]any{"type": "string"}},
		"required":             []string{"relevant", "urgent", "done", "needs_run", "summary", "reason"},
		"additionalProperties": false,
	}
}()

// purposeWatch books the judgement's cost, for the budget breakdown.
const purposeWatch = "watch"

// judge has the fast model say what a changed output means, following
// prompts/watch.md. When it fails, the answer is a full run.
func (j *Jobs) judge(ctx context.Context, input watchInput) (watchVerdict, error) {
	var verdict watchVerdict
	err := j.host.Ask(ctx, purposeWatch, provider.Question{
		Instructions: j.host.Prompt("watch"), Input: input, Schema: watchSchema,
	}, &verdict)
	if err != nil {
		return watchVerdict{NeedsRun: true}, err
	}
	verdict.Summary, verdict.Reason = strings.TrimSpace(verdict.Summary), strings.TrimSpace(verdict.Reason)
	// Something worth telling must say something; if it does not, a full
	// run works it out.
	if verdict.Relevant && verdict.Summary == "" {
		verdict.NeedsRun = true
	}
	return verdict, nil
}

// forget drops what a job kept (jobFiles.statePath), when it is deleted
// or ends, and when one of its name is created: a new job must not run at
// once on an old one's last run, nor compare its check with the old one's.
func (j *Jobs) forget(name string) {
	// Under the runs' lock, so a run being recorded as the job goes does
	// not leave its file behind.
	j.runsMu.Lock()
	for _, what := range []string{"output", "broken", "last-run", "notebook", "thread", "off", "runs"} {
		os.Remove(j.files.statePath(name, what))
	}
	j.runsMu.Unlock()
	j.mu.Lock()
	delete(j.firstSeen, name)
	j.mu.Unlock()
}
