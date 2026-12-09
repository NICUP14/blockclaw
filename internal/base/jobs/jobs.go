// Package jobs is the module of scheduled jobs and watches.
//
// A job is a prompt run on a schedule, or when Claw is idle (job.go). Some jobs do a recurring
// chore, such as the evening digest; others watch for something, such as
// a reply or a product release, and end when they find it. Both are the
// same thing here: a watch is a job with an end condition (until) or a
// check, and the notebook it keeps for its next run.
//
// The module runs its own scheduler (schedule.go) and decides what a due
// job does (run.go). The agent manages its own jobs through its tools; the
// protected ones, the defaults and the owner's, it cannot change (job.go),
// but it switches any job off and on when the owner asks (jobs.switch).
// Every change says how to undo it; what a change replaced is kept in a
// small undo folder next to the jobs, so an undo puts back exactly what
// was there, including whose request the job was made for.
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"blockclaw/internal/base/internal/toolcall"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/settings"
	"blockclaw/internal/textutil"
)

// Jobs is the open module. Besides its tools it runs the scheduler
// (contract.Runner), starts the jobs that wait for a quiet hour
// (contract.IdleListener), answers /jobs (contract.Commander), ends a watch
// whose run found what it waited for (contract.TaskListener) and reports
// broken job files (contract.HealthReporter).
type Jobs struct {
	host  contract.Host
	files jobFiles

	// edit serialises the changes to job files, each a read, a change and
	// a write: a tool call, a run keeping its notebook and a watch ending
	// never undo each other.
	edit sync.Mutex

	mu sync.Mutex
	// firstSeen is when each job that never ran was first seen; see nextRun.
	firstSeen map[string]time.Time
	// lastBroken is the broken job files last logged.
	lastBroken string
	// running is when each job's run that has not ended started (launch).
	running map[string]time.Time
	// runsMu serialises the reading and appending of runs' records (runs.go).
	runsMu sync.Mutex
	// config is the settings file.
	config *settings.File[Settings]
}

// Name implements contract.Builtin.
func (j *Jobs) Name() string { return Name }

// Description implements contract.Builtin.
func (j *Jobs) Description() string {
	return "Scheduled jobs and watches: run a prompt on a schedule, or watch for something (a reply, a release, a price) until it happens."
}

const checkProperty = `"check":{"type":"array","items":{"type":"object","properties":{` +
	`"tool":{"type":"string","description":"ability.tool, a tool that only looks"},` +
	`"args":{"type":"object","description":"The tool's arguments. A string written $ and a name, such as \"$last-check\", is the value of the link [last-check](…) in the job's notebook, or empty while it has none."}},"required":["tool"],"additionalProperties":false},` +
	`"description":"Read-only tool calls that answer the question. They are run first, without a model; a full run starts only when their output changes in a way that matters."}`

// Tools implements contract.Builtin.
func (j *Jobs) Tools() []contract.Tool {
	return []contract.Tool{
		{Name: "list", Effect: guard.Read, Description: "List the scheduled jobs and watches.", Schema: toolcall.Object("")},
		{Name: "save", Effect: guard.Local,
			Description: "Create or change a job. A watch is a job with until (and usually a check). Changing a job keeps what is not given. " +
				"A run never changes its job's check: save refuses a check from a run of that same job.",
			Schema: toolcall.Object(`"name":{"type":"string","description":"Lower-case letters, digits and dashes"},`+
				`"schedule":{"type":"string","description":"Five cron fields, such as \"40 7 * * 1-5\" or \"*/15 * * * *\"; or for a chore that can wait for a quiet hour, idle and how often at most, such as \"idle 24h\""},`+
				`"prompt":{"type":"string","description":"What each run should do or look for"},`+
				`"chat":{"type":"string","description":"The name of the chat to report in, such as Jobs; it is opened the first time. Defaults to this one"},`+
				`"mode":{"type":"string","enum":["read"],"description":"read limits runs to tools that only look"},`+
				`"role":{"type":"string","description":"The model role runs use; left out, the jobs' default role (fast)"},`+
				`"until":{"type":"string","description":"For a watch: when it is done, such as \"the supplier's offer arrived\""},`+
				`"notify":{"type":"string","enum":["digest"],"description":"digest files its reports with the digest instead of notifying"},`+
				checkProperty, "name")},
		{Name: "delete", Effect: guard.Local, Description: "Delete a job.",
			Schema: toolcall.Object(`"name":{"type":"string"}`, "name")},
		{Name: "notebook", Effect: guard.Read,
			Description: "For a run of a job: replace its notebook with what the next run needs (where to look, how to check, what was already reported). Every markdown link in it, [name](value), is an argument its check reads as $name, never a link to follow.",
			Schema:      toolcall.Object(`"text":{"type":"string","description":"The whole notebook; it replaces the old one"}`, "text")},
		{Name: "restore", Effect: guard.Local, Description: "Put back a job as it was before a change, to undo it.",
			Schema: toolcall.Object(`"backup":{"type":"string","description":"The backup id a change returned"}`, "backup")},
		{Name: "run", Effect: guard.Local,
			Description: "Start one run of a job now: a full run, as its schedule would start it, without its check. " +
				"Its schedule is unchanged. A job switched off in chat runs this once and stays off. " +
				"Refused for a job switched off on the host or already running. " +
				"Only the job's own runs read and write its notebook.",
			Schema: toolcall.Object(`"name":{"type":"string"},`+
				`"request":{"type":"string","description":"What the owner asks this run also to do, in your words; the run is judged against the job's prompt and the owner's own messages"}`, "name")},
		{Name: "runs", Effect: guard.Read,
			Description: "List a job's runs, newest first: when each ran and how it went (output unchanged, not worth telling and why, told the owner, started a task, check broken).",
			Schema: toolcall.Object(`"name":{"type":"string","description":"The job's name"},`+
				`"since_hours":{"type":"number","minimum":0,"description":"How far back to look, in hours; without it, every run"},`+
				`"limit":{"type":"integer","minimum":1,"description":"The most runs to return, newest first; without it, all"}`, "name")},
		{Name: "run_info", Effect: guard.Read,
			Description: "Read one run of a job whole: when it ran, how it went and why. A run that started a task names it.",
			Schema: toolcall.Object(`"name":{"type":"string","description":"The job's name"},`+
				`"run":{"type":"integer","minimum":1,"description":"The run's number, as jobs.runs lists it"}`, "name", "run")},
		{Name: "switch", Effect: guard.Local,
			Description: "Switch a job off or on: any job, the protected ones too. " +
				"Switched off, it keeps everything but does not run until it is switched on again. " +
				"Refused to switch on a job the owner switched off on the host.",
			Schema: toolcall.Object(`"name":{"type":"string"},"on":{"type":"boolean","description":"false switches the job off, true switches it on again"}`, "name", "on")},
	}
}

// Call implements contract.Builtin.
func (j *Jobs) Call(ctx context.Context, tool string, args json.RawMessage) (contract.Result, error) {
	j.edit.Lock()
	defer j.edit.Unlock()
	switch tool {
	case "list":
		return contract.TextResult(j.overview()), nil
	case "save":
		return j.save(ctx, args)
	case "delete":
		return j.delete(args)
	case "notebook":
		return j.notebook(ctx, args)
	case "restore":
		return j.restore(args)
	case "switch":
		return j.switchJob(args)
	case "runs":
		return j.listRuns(args)
	case "run_info":
		return j.readRun(args)
	case "run":
		var run struct {
			Name    string `json:"name"`
			Request string `json:"request"`
		}
		if err := json.Unmarshal(args, &run); err != nil {
			return toolcall.Result("", toolcall.Problemf("invalid arguments: %v", err))
		}
		// The owner's messages of the task that asked stand behind the
		// request, which is the agent's wording.
		text, started := j.runNow(ctx, run.Name, "jobs.list", asked{request: run.Request, intent: guard.OriginFrom(ctx).Intent})
		if !started {
			return contract.ErrorResult(text), nil
		}
		return contract.TextResult(text), nil
	}
	return contract.ErrorResult(fmt.Sprintf("jobs has no tool %q: its tools are list, save, delete, notebook, restore, run, switch, runs and run_info", tool)), nil
}

// refuseProtected answers a change to a protected job.
func refuseProtected(name string) (contract.Result, error) {
	return toolcall.Result("", toolcall.Problemf("%v", protectedError(name)))
}

// refuseBroken answers a change to a job whose file cannot be read: it
// is left as it is, for the owner to look at, rather than written over.
func refuseBroken(name string, err error) (contract.Result, error) {
	return toolcall.Result("", toolcall.Problemf("job %s cannot be read, so it was left as it is: %v. The owner can repair or delete its file", name, err))
}

// saveArgs are save's arguments. Pointers tell "not given" from "empty",
// so that an empty until or mode can clear one.
type saveArgs struct {
	Name     string          `json:"name"`
	Schedule string          `json:"schedule"`
	Prompt   string          `json:"prompt"`
	Chat     string          `json:"chat"`
	Mode     *string         `json:"mode"`
	Role     string          `json:"role"`
	Until    *string         `json:"until"`
	Notify   *string         `json:"notify"`
	Check    []contract.Call `json:"check"`
}

func (j *Jobs) save(ctx context.Context, raw json.RawMessage) (contract.Result, error) {
	var args saveArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return toolcall.Result("", toolcall.Problemf("invalid arguments: %v", err))
	}
	if !isJobName(args.Name) {
		return toolcall.Result("", toolcall.Problemf("%v", Job{Name: args.Name}.Validate()))
	}
	if j.files.isProtected(args.Name) {
		return refuseProtected(args.Name)
	}
	origin := guard.OriginFrom(ctx)
	if origin.Module == Name && origin.Label == args.Name {
		// The check decides when a run starts at all, and the prompt what
		// a run may do (judgedOn): a run that could change either could
		// quiet its own job, or widen what its later runs may do.
		var own []string
		if args.Check != nil {
			own = append(own, "check")
		}
		if args.Prompt != "" {
			own = append(own, "prompt")
		}
		if len(own) > 0 {
			return toolcall.Result("", toolcall.Problemf("a run never changes its own job's %s, so nothing was saved; the owner, or a task outside this job's runs, changes it", strings.Join(own, " and ")))
		}
	}
	job, err := j.files.Get(args.Name)
	existed := err == nil
	if err != nil && !errors.Is(err, errNoJob) {
		return refuseBroken(args.Name, err)
	}
	previous := job
	if !existed {
		job = Job{Name: args.Name, Chat: origin.Chat}
	}
	// What is given replaces what was there; the rest is kept, but for the
	// words a job saved before was judged on, which are no longer read.
	job.Intent = nil
	job.Schedule = textutil.Or(args.Schedule, job.Schedule)
	job.Prompt = textutil.Or(args.Prompt, job.Prompt)
	job.Chat = textutil.Or(args.Chat, job.Chat)
	job.Role = textutil.Or(args.Role, job.Role)
	if args.Mode != nil {
		job.Mode = *args.Mode
	}
	if args.Until != nil {
		job.Until = *args.Until
	}
	if args.Notify != nil {
		job.Notify = *args.Notify
	}
	if args.Check != nil {
		job.Check = args.Check
	}
	if roles := j.host.Roles(); job.Role != "" && !slices.Contains(roles, job.Role) {
		return toolcall.Result("", toolcall.Problemf("role %q is not a configured role; use one of %s", job.Role, strings.Join(roles, ", ")))
	}
	if err := j.checkCalls(job.Check); err != nil {
		return toolcall.Result("", toolcall.Problemf("%v", err))
	}
	if schedule, err := parseSchedule(job.Schedule); err == nil && schedule.idle() && schedule.idleEvery < j.limits().IdleLeast {
		return toolcall.Result("", toolcall.Problemf("schedule %q: an idle job runs at most every %s; the quiet hours are for chores, not for watching", job.Schedule, j.limits().IdleLeast))
	}

	var reverse contract.Call
	if existed {
		backup, err := j.backup(previous)
		if err != nil {
			return contract.Result{}, err
		}
		reverse = toolcall.Call(Name, "restore", map[string]any{"backup": backup})
	} else {
		reverse = toolcall.Call(Name, "delete", map[string]any{"name": job.Name})
	}
	if err := j.files.Save(job); err != nil {
		return toolcall.Result("", toolcall.Problemf("%v", err))
	}
	if !existed {
		j.forget(job.Name)
	}
	verb := "Saved"
	if !existed && job.Watches() {
		verb = "Watching"
	}
	result := contract.TextResult(fmt.Sprintf("%s: %s", verb, j.describe(job)))
	result.Reverse = []contract.Call{reverse}
	return result, nil
}

// checkCalls refuses a check that could not run: a check runs without a
// model, so only tools that merely look qualify.
func (j *Jobs) checkCalls(calls []contract.Call) error {
	for i, call := range calls {
		if err := j.host.Looks(call); err != nil {
			return fmt.Errorf("check %d (%s) cannot run without a model: %v", i+1, call.Tool, err)
		}
	}
	return nil
}

func (j *Jobs) delete(raw json.RawMessage) (contract.Result, error) {
	var args struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return toolcall.Result("", toolcall.Problemf("invalid arguments: %v", err))
	}
	if j.files.isProtected(args.Name) {
		return refuseProtected(args.Name)
	}
	job, err := j.files.Get(args.Name)
	if errors.Is(err, errNoJob) {
		return toolcall.Result("", toolcall.Problemf("%v", err))
	}
	if err != nil {
		return refuseBroken(args.Name, err)
	}
	backup, err := j.backup(job)
	if err != nil {
		return contract.Result{}, err
	}
	if err := j.files.Delete(args.Name); err != nil {
		return toolcall.Result("", toolcall.Problemf("%v", err))
	}
	j.forget(args.Name)
	result := contract.TextResult("Deleted job " + args.Name + ".")
	result.Reverse = []contract.Call{toolcall.Call(Name, "restore", map[string]any{"backup": backup})}
	if job.off {
		// The backup is the job's file; being switched off is not in it.
		result.Reverse = append(result.Reverse, toolcall.Call(Name, "switch", map[string]any{"name": args.Name, "on": false}))
	}
	return result, nil
}

// switchJob switches a job off or on. Any job can be switched: the switch
// is kept with the job's state, never in its file, so a protected job is
// switched without being changed. An empty file of the owner's on the host
// always wins: such a job is not switched on from here.
func (j *Jobs) switchJob(raw json.RawMessage) (contract.Result, error) {
	var args struct {
		Name string `json:"name"`
		On   *bool  `json:"on"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return toolcall.Result("", toolcall.Problemf("invalid arguments: %v", err))
	}
	if args.On == nil {
		return toolcall.Result("", toolcall.Problemf("say on: false to switch %s off, or on: true to switch it on", args.Name))
	}
	on := *args.On
	job, err := j.files.Get(args.Name)
	switch {
	case errors.Is(err, errOff) && on:
		return toolcall.Result("", toolcall.Problemf("%s was switched off on the host, so it cannot be switched on from chat. "+
			"The owner switches it on there by putting its content back in /etc/claw/jobs/%s.yaml, "+
			"or for a job Claw ships with: sudo rm /etc/claw/jobs/%s.yaml, then sudo claw bootstrap", args.Name, args.Name, args.Name))
	case errors.Is(err, errOff):
		return contract.TextResult(args.Name + " is already switched off on the host: its file in /etc/claw/jobs is empty."), nil
	case errors.Is(err, errNoJob):
		return toolcall.Result("", toolcall.Problemf("%v; jobs.list lists them", err))
	case err != nil:
		return refuseBroken(args.Name, err)
	}
	if job.off != on {
		if on {
			return contract.TextResult(args.Name + " is already on."), nil
		}
		return contract.TextResult(args.Name + " is already switched off in chat."), nil
	}
	if on {
		err = os.Remove(j.files.statePath(args.Name, "off"))
	} else {
		err = j.files.writeState(args.Name, "off", j.host.Now().Format(time.RFC3339))
	}
	if err != nil {
		return contract.Result{}, err
	}
	job.off = !on
	text := "Switched on " + j.describe(job)
	if !on {
		kind := "job"
		if job.Watches() {
			kind = "watch"
		}
		text = fmt.Sprintf("Switched off %s %s: it does not run until it is switched on again.", kind, job.Name)
	}
	result := contract.TextResult(text)
	result.Reverse = []contract.Call{toolcall.Call(Name, "switch", map[string]any{"name": args.Name, "on": !on})}
	return result, nil
}

// notebook lets a job's run replace its own notebook, and nothing else:
// a run never changes its job's check, which the owner changes in the
// job's file, or another task with jobs.save for the agent's own jobs
// (save refuses one from the job's own run). It counts as
// read-class: it changes nothing but the job's notes, so a job limited to
// reading can still keep them.
func (j *Jobs) notebook(ctx context.Context, raw json.RawMessage) (contract.Result, error) {
	var args struct {
		Text string `json:"text"`
		// Check is never taken: it is read only to refuse a call that
		// sends one, rather than drop it unsaid.
		Check json.RawMessage `json:"check"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return toolcall.Result("", toolcall.Problemf("invalid arguments: %v", err))
	}
	if args.Check != nil {
		return toolcall.Result("", toolcall.Problemf("jobs.notebook takes only the notebook's text; a run never changes its job's check"))
	}
	origin := guard.OriginFrom(ctx)
	name := origin.Label
	if origin.Module != Name || name == "" {
		return toolcall.Result("", toolcall.Problemf("only a run of a scheduled job has a notebook"))
	}
	job, err := j.files.Get(name)
	if err != nil {
		return toolcall.Result("", toolcall.Problemf("%v", err))
	}
	text := strings.TrimSpace(args.Text)
	if !job.keepsNotebook() {
		return toolcall.Result("", toolcall.Problemf("%s keeps no notebook (keep_notebook: false); finish without one", name))
	}
	if job.protected {
		// The owner's file is root's, so the notebook is kept with the
		// job's other state.
		if err := j.files.writeState(name, "notebook", text); err != nil {
			return contract.Result{}, err
		}
		return contract.TextResult("The notebook of " + name + " is saved for the next run."), nil
	}
	job.Notebook = text
	if err := j.files.Save(job); err != nil {
		return toolcall.Result("", toolcall.Problemf("%v", err))
	}
	return contract.TextResult("The notebook of " + name + " is saved for the next run."), nil
}

func (j *Jobs) restore(raw json.RawMessage) (contract.Result, error) {
	var args struct {
		Backup string `json:"backup"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return toolcall.Result("", toolcall.Problemf("invalid arguments: %v", err))
	}
	if args.Backup == "" || strings.ContainsAny(args.Backup, "/\\.") {
		return toolcall.Result("", toolcall.Problemf("%q is not a backup id", args.Backup))
	}
	data, err := os.ReadFile(filepath.Join(j.undoDir(), args.Backup+".yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return toolcall.Result("", toolcall.Problemf("backup %s is gone", args.Backup))
	}
	if err != nil {
		return contract.Result{}, err
	}
	job, err := parseJob(data)
	if err != nil {
		return toolcall.Result("", toolcall.Problemf("backup %s cannot be read: %v", args.Backup, err))
	}
	if j.files.isProtected(job.Name) {
		return refuseProtected(job.Name)
	}
	// Restoring is itself undoable: what it replaces is backed up too.
	reverse := toolcall.Call(Name, "delete", map[string]any{"name": job.Name})
	current, err := j.files.Get(job.Name)
	switch {
	case err == nil:
		backup, err := j.backup(current)
		if err != nil {
			return contract.Result{}, err
		}
		reverse = toolcall.Call(Name, "restore", map[string]any{"backup": backup})
	case !errors.Is(err, errNoJob):
		return refuseBroken(job.Name, err)
	}
	if err := j.files.Save(job); err != nil {
		return contract.Result{}, err
	}
	if current.Name == "" {
		j.forget(job.Name)
	}
	result := contract.TextResult("Put back: " + j.describe(job))
	result.Reverse = []contract.Call{reverse}
	return result, nil
}

func (j *Jobs) undoDir() string { return filepath.Join(j.host.Dir(), ".undo") }

// backupID names a new backup of a job.
func backupID(name string) string {
	var random [6]byte
	rand.Read(random[:])
	return name + "-" + hex.EncodeToString(random[:])
}

// backup keeps a copy of a job so a change can be undone exactly.
func (j *Jobs) backup(job Job) (string, error) {
	data, err := yaml.Marshal(job)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(j.undoDir(), 0o700); err != nil {
		return "", err
	}
	id := backupID(job.Name)
	return id, os.WriteFile(filepath.Join(j.undoDir(), id+".yaml"), data, 0o600)
}

// describe writes one job on a line.
func (j *Jobs) describe(job Job) string {
	kind := "job"
	if job.Watches() {
		kind = "watch"
	}
	text := fmt.Sprintf("%s %s (%s", kind, job.Name, job.Schedule)
	if job.off {
		text += ", switched off in chat"
	} else if next, err := j.nextRun(job); err == nil && !next.IsZero() {
		text += ", next " + next.In(j.host.Now().Location()).Format("Mon 2 Jan 15:04")
	}
	if job.Role != "" {
		text += ", role " + job.Role
	}
	if job.Chat != "" {
		text += ", in " + job.Chat
	}
	if job.protected {
		text += ", protected: the owner's"
	}
	text += "): " + textutil.FirstLine(job.Prompt, 0)
	if job.Until != "" {
		text += " — until " + job.Until
	}
	return text
}

// overview lists the jobs: the answer to /jobs and to jobs.list.
func (j *Jobs) overview() string {
	jobs, problems := j.files.List()
	if len(jobs) == 0 && len(problems) == 0 {
		return "There are no scheduled jobs."
	}
	var watches, chores []string
	for _, job := range jobs {
		line := "- " + j.describe(job)
		if job.Notebook != "" {
			line += "\n  notes: " + textutil.FirstLine(job.Notebook, 0)
		}
		if job.Watches() {
			watches = append(watches, line)
		} else {
			chores = append(chores, line)
		}
	}
	var text strings.Builder
	if len(watches) > 0 {
		text.WriteString("**Watching**\n" + strings.Join(watches, "\n") + "\n")
	}
	if len(chores) > 0 {
		text.WriteString("**Scheduled**\n" + strings.Join(chores, "\n") + "\n")
	}
	for _, problem := range problems {
		text.WriteString("Broken job file: " + problem.Error() + "\n")
	}
	return strings.TrimSpace(text.String())
}
