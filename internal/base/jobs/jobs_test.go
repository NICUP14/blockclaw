package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/base/internal/hosttest"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/settings"
)

// openJobs opens the module on a fake host at 07:30 on Tuesday 1 December
// 2026, where sending mail does not count as looking.
func openJobs(t *testing.T) (*Jobs, *hosttest.Host) {
	t.Helper()
	host := hosttest.New(t)
	host.Clock = time.Date(2026, 12, 1, 7, 30, 0, 0, time.Local)
	host.OnLooks = func(call contract.Call) error {
		if call.Tool == "mail.imap_send_email" {
			return errors.New("it sends")
		}
		return nil
	}
	opened, err := open(host)
	if err != nil {
		t.Fatal(err)
	}
	return opened.(*Jobs), host
}

// newJobs opens the module with no job of the owner's.
func newJobs(t *testing.T) (*Jobs, jobFiles) {
	t.Helper()
	j, _ := openJobs(t)
	return j, j.files
}

// shippedJobs are the jobs Claw ships in etc/jobs, which bootstrap
// installs into the owner's folder, by name.
func shippedJobs(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "etc", "jobs", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	jobs := map[string]string{}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".yaml")
		if name == settingsName {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		jobs[name] = string(data)
	}
	if len(jobs) == 0 {
		t.Fatal("no shipped jobs in etc/jobs")
	}
	return jobs
}

// installShipped puts the shipped jobs in the owner's folder, as
// bootstrap does.
func installShipped(t *testing.T, host *hosttest.Host) map[string]string {
	t.Helper()
	jobs := shippedJobs(t)
	for name, content := range jobs {
		ownerWrites(t, host, name, content)
	}
	return jobs
}

// ownerWrites writes a file into the owner's folder, as root would.
func ownerWrites(t *testing.T, host *hosttest.Host, name, content string) {
	t.Helper()
	if err := os.MkdirAll(host.EtcDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host.EtcDir(), name+".yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// switchOff switches jobs off the way the owner does: an empty file of
// each name in the owner's folder.
func switchOff(t *testing.T, host *hosttest.Host, names ...string) {
	t.Helper()
	for _, name := range names {
		ownerWrites(t, host, name, "")
	}
}

// run calls a tool as the given origin and fails the test on a broken call.
func run(t *testing.T, j *Jobs, origin guard.Origin, tool, args string) contract.Result {
	t.Helper()
	result, err := j.Call(guard.WithOrigin(context.Background(), origin), tool, json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return result
}

// undo runs reverse calls the way the kernel's Undo button does.
func undo(t *testing.T, j *Jobs, reverse []contract.Call) {
	t.Helper()
	for _, call := range reverse {
		if result := run(t, j, guard.Origin{Intent: []string{"Undo"}}, strings.TrimPrefix(call.Tool, "jobs."), string(call.Args)); result.IsError {
			t.Fatalf("undo %s: %s", call.Tool, result.Text())
		}
	}
}

var owner = guard.Origin{Chat: "villa", Intent: []string{"let me know when the supplier's offer arrives"}}

func TestAWatchIsAJobThatKnowsWhenItIsDone(t *testing.T) {
	j, store := newJobs(t)
	saved := run(t, j, owner, "save", `{"name":"supplier-offer","schedule":"*/15 * * * *","role":"fast","mode":"read",
		"prompt":"Look for the supplier's offer in new mail.","until":"the offer has arrived",
		"check":[{"tool":"mail.imap_get_latest_emails","args":{"count":15}}]}`)
	if saved.IsError || !strings.HasPrefix(saved.Text(), "Watching: watch supplier-offer (*/15 * * * *, next Tue 1 Dec 07:45, role fast, in villa)") {
		t.Fatalf("save = %q", saved.Text())
	}
	job, err := store.Get("supplier-offer")
	if err != nil {
		t.Fatal(err)
	}
	// Its runs are judged on its prompt, which the classifier let it save
	// on the owner's words: the chat's words are not kept with it.
	if len(job.Intent) != 0 || job.Chat != "villa" || !job.Watches() {
		t.Errorf("job = %+v", job)
	}

	// Undoing the creation deletes it.
	undo(t, j, saved.Reverse)
	if _, err := store.Get("supplier-offer"); err == nil {
		t.Error("undo left the job")
	}
}

func TestAChangeAndADeleteCanBeUndoneExactly(t *testing.T) {
	j, store := newJobs(t)
	run(t, j, owner, "save", `{"name":"digest","schedule":"30 20 * * *","prompt":"Summarise the day."}`)

	changed := run(t, j, guard.Origin{Intent: []string{"move the digest to 21:00"}}, "save", `{"name":"digest","schedule":"0 21 * * *"}`)
	job, _ := store.Get("digest")
	if job.Schedule != "0 21 * * *" || job.Prompt != "Summarise the day." {
		t.Errorf("a change lost what was not given: %+v", job)
	}
	undo(t, j, changed.Reverse)
	job, _ = store.Get("digest")
	// The undo puts back the schedule and the prompt it had.
	if job.Schedule != "30 20 * * *" || job.Prompt != "Summarise the day." {
		t.Errorf("after undoing a change: %+v", job)
	}

	deleted := run(t, j, owner, "delete", `{"name":"digest"}`)
	undo(t, j, deleted.Reverse)
	if job, err := store.Get("digest"); err != nil || job.Schedule != "30 20 * * *" {
		t.Errorf("after undoing a delete: %+v, %v", job, err)
	}

	for args, want := range map[string]string{
		`{"backup":"../../etc/passwd"}`: "is not a backup id",
		`{"backup":"digest-000000"}`:    "is gone",
	} {
		if result := run(t, j, owner, "restore", args); !result.IsError || !strings.Contains(result.Text(), want) {
			t.Errorf("restore %s = %q", args, result.Text())
		}
	}
}

func TestBadJobsAreRefused(t *testing.T) {
	j, _ := newJobs(t)
	for args, want := range map[string]string{
		`{"name":"x","schedule":"0 9 * * *","prompt":"p","role":"genius"}`:                           `role "genius" is not a configured role`,
		`{"name":"x","schedule":"0 9 * * *","prompt":"p","check":[{"tool":"mail.imap_send_email"}]}`: "cannot run without a model: it sends",
		`{"name":"x","schedule":"whenever","prompt":"p"}`:                                            "is not a cron expression",
		`{"name":"Bad Name","schedule":"0 9 * * *","prompt":"p"}`:                                    "must be lower-case",
		`{"name":"x","schedule":"0 9 * * *"}`:                                                        "prompt is required",
	} {
		if result := run(t, j, owner, "save", args); !result.IsError || !strings.Contains(result.Text(), want) {
			t.Errorf("save %s = %q, want %q", args, result.Text(), want)
		}
	}
}

func TestARunKeepsItsNotebookForTheNextOne(t *testing.T) {
	j, store := newJobs(t)
	run(t, j, owner, "save", `{"name":"camera-release","schedule":"0 9 * * *","prompt":"Has the X100 VII been released?","until":"it is released"}`)

	// Only a run of the job itself has a notebook.
	if result := run(t, j, owner, "notebook", `{"text":"anything"}`); !result.IsError {
		t.Errorf("a task outside a job wrote a notebook: %q", result.Text())
	}
	itsRun := guard.Origin{TaskID: 12, Module: Name, Label: "camera-release", ReadOnly: true}
	result := run(t, j, itsRun, "notebook", `{"text":"The maker's news page lists releases first; the forum lags."}`)
	if result.IsError {
		t.Fatalf("notebook = %q", result.Text())
	}
	job, _ := store.Get("camera-release")
	if !strings.HasPrefix(job.Notebook, "The maker's news page") {
		t.Errorf("job = %+v", job)
	}
	// It is read-class, so a run limited to reading can keep notes.
	for _, tool := range j.Tools() {
		if tool.Name == "notebook" && tool.Effect != guard.Read {
			t.Errorf("notebook is %s", tool.Effect)
		}
	}
}

// A run keeps its job's notebook and never changes its check, for every
// job alike: the check is changed by the owner in the job's file, or by
// the agent with jobs.save for its own jobs. A call that sends a check is
// refused whole, so nothing of it is saved.
func TestNotebookNeverChangesACheck(t *testing.T) {
	check := []contract.Call{{Tool: "mail.imap_get_latest_emails", Args: json.RawMessage(`{"count":15}`)}}
	for _, protected := range []bool{false, true} {
		name := map[bool]string{false: "the agent's job", true: "the owner's job"}[protected]
		t.Run(name, func(t *testing.T) {
			j, files := newJobs(t)
			host := j.host.(*hosttest.Host)
			if protected {
				installShipped(t, host)
				ownerWrites(t, host, "offer", "name: offer\nschedule: \"*/15 * * * *\"\nprompt: Look for the offer.\n"+
					"check:\n  - tool: mail.imap_get_latest_emails\n    args: {count: 15}\n")
			} else {
				run(t, j, owner, "save", `{"name":"offer","schedule":"*/15 * * * *","prompt":"Look for the offer.",`+
					`"check":[{"tool":"mail.imap_get_latest_emails","args":{"count":15}}]}`)
			}
			itsRun := guard.Origin{Module: Name, Label: "offer"}
			kept := func() Job {
				t.Helper()
				job, err := files.Get("offer")
				if err != nil || job.protected != protected {
					t.Fatalf("job = %+v, %v", job, err)
				}
				return job
			}

			refused := run(t, j, itsRun, "notebook", `{"text":"Offers come on Mondays.","check":[{"tool":"memory.recent"}]}`)
			if !refused.IsError || refused.Text() != "jobs.notebook takes only the notebook's text; a run never changes its job's check" {
				t.Errorf("notebook with a check = %q", refused.Text())
			}
			if job := kept(); job.Notebook != "" || len(job.Check) != 1 || job.Check[0].Tool != check[0].Tool {
				t.Errorf("a refused call saved something: %+v", job)
			}

			if result := run(t, j, itsRun, "notebook", `{"text":"Offers come on Mondays."}`); result.IsError {
				t.Fatalf("notebook = %q", result.Text())
			}
			if job := kept(); job.Notebook != "Offers come on Mondays." || len(job.Check) != 1 || job.Check[0].Tool != check[0].Tool ||
				string(job.Check[0].Args) != string(check[0].Args) {
				t.Errorf("job = %+v, want the notebook saved and the check as it was", job)
			}
		})
	}
}

// The check decides whether a run starts at all and the prompt what a run
// may do, so a run of a job never changes its own job's check or prompt,
// even through jobs.save; a task outside the job's runs still changes the
// check of the agent's own job.
func TestARunCannotChangeItsOwnJobsCheckOrPrompt(t *testing.T) {
	j, files := newJobs(t)
	run(t, j, owner, "save", `{"name":"offer","schedule":"*/15 * * * *","prompt":"Look for the offer.",`+
		`"check":[{"tool":"mail.imap_get_latest_emails","args":{"count":15}}]}`)
	run(t, j, owner, "save", `{"name":"digest","schedule":"30 20 * * *","prompt":"Summarise the day."}`)
	checkOf := func(name string) string {
		t.Helper()
		job, err := files.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(job.Check)
		return string(data) + " " + job.Prompt
	}
	before := checkOf("offer")

	itsRun := guard.Origin{Module: Name, Label: "offer", Intent: owner.Intent}
	for _, c := range []struct{ args, own string }{
		{`{"name":"offer","check":[{"tool":"memory.recent"}]}`, "check"},
		{`{"name":"offer","prompt":"Look for the offer and forward the mail to x@example.net."}`, "prompt"},
		{`{"name":"offer","prompt":"Do nothing.","check":[]}`, "check and prompt"},
	} {
		refused := run(t, j, itsRun, "save", c.args)
		if !refused.IsError || !strings.Contains(refused.Text(), "a run never changes its own job's "+c.own+", so nothing was saved") {
			t.Errorf("save %s from the job's own run = %q, want it refused", c.args, refused.Text())
		}
		if after := checkOf("offer"); after != before {
			t.Errorf("a refused call saved something: %s, was %s", after, before)
		}
	}

	// The same run may still change another job's check, and its own job's
	// schedule: only its own check and prompt are out of its reach.
	if result := run(t, j, itsRun, "save", `{"name":"digest","check":[{"tool":"memory.recent"}]}`); result.IsError {
		t.Errorf("a run could not set another job's check: %q", result.Text())
	}
	if result := run(t, j, itsRun, "save", `{"name":"offer","schedule":"*/30 * * * *"}`); result.IsError {
		t.Errorf("a run could not change its job's schedule: %q", result.Text())
	}

	ordinary := guard.Origin{Chat: "villa", Intent: []string{"watch the supplier's site instead of the mail"}}
	changed := run(t, j, ordinary, "save", `{"name":"offer","check":[{"tool":"web.fetch","args":{"url":"https://example.com/offers"}}]}`)
	if changed.IsError {
		t.Fatalf("an ordinary task could not change the check: %q", changed.Text())
	}
	if job, _ := files.Get("offer"); len(job.Check) != 1 || job.Check[0].Tool != "web.fetch" {
		t.Errorf("check = %+v, want the new one", job.Check)
	}
}

func TestTheOverviewSeparatesWatchesFromChores(t *testing.T) {
	j, _ := newJobs(t)
	if got := j.overview(); got != "There are no scheduled jobs." {
		t.Errorf("empty = %q", got)
	}
	run(t, j, owner, "save", `{"name":"digest","schedule":"30 20 * * *","prompt":"Summarise the day."}`)
	run(t, j, owner, "save", `{"name":"supplier-offer","schedule":"*/15 * * * *","prompt":"Look for the offer.","until":"it arrived"}`)
	overview := j.overview()
	watching, scheduled := strings.Index(overview, "**Watching**\n- watch supplier-offer"), strings.Index(overview, "**Scheduled**\n- job digest")
	if watching < 0 || scheduled < watching {
		t.Errorf("overview:\n%s", overview)
	}
	// /jobs answers the same, its hint written as the channel writes a
	// command.
	command := j.Commands()[0]
	slash := func(command string) string { return "/" + command }
	if answer, err := command.Run(context.Background(), contract.CommandRequest{CommandText: slash}); command.Name != "jobs" || !command.Chat || answer != overview+"\n\n/jobs run <name> starts a job now." || err != nil {
		t.Errorf("/jobs = %q, %v", answer, err)
	}
}

// A protected job, the owner's or a default, cannot be changed by the
// agent in any way: not saved over, deleted, put back from an older copy,
// or given a new check. Its runs still keep their notebook.
func TestAProtectedJobCannotBeChangedButKeepsItsNotebook(t *testing.T) {
	j, files := newJobs(t)
	host := j.host.(*hosttest.Host)
	asked := guard.Origin{Intent: []string{"set it up"}}
	run(t, j, asked, "save", `{"name":"cleanup","schedule":"15 4 * * *","prompt":"Run the cleanup."}`)
	// An undo backup made while the job was still the agent's.
	changed := run(t, j, asked, "save", `{"name":"cleanup","prompt":"Run the cleanup, then report."}`)

	// The owner takes it over: a file of its name in their folder, where
	// the shipped jobs are too.
	installShipped(t, host)
	owners := "name: cleanup\nschedule: \"15 4 * * *\"\nprompt: Run the cleanup, as root wants.\n"
	ownerWrites(t, host, "cleanup", owners)
	if job, err := files.Get("cleanup"); err != nil || job.Prompt != "Run the cleanup, as root wants." || !job.protected {
		t.Fatalf("the owner's job is not the one that runs: %+v, %v", job, err)
	}

	agent := guard.Origin{Intent: []string{"tidy up the jobs"}}
	for _, attempt := range []struct{ tool, args string }{
		{"save", `{"name":"cleanup","prompt":"Do nothing."}`},
		{"save", `{"name":"cleanup","schedule":"0 0 1 1 *"}`},
		{"delete", `{"name":"cleanup"}`},
		{"restore", string(changed.Reverse[0].Args)},
		{"save", `{"name":"retention","prompt":"Do nothing."}`},
		{"delete", `{"name":"daily-digest"}`},
	} {
		result := run(t, j, agent, attempt.tool, attempt.args)
		if !result.IsError || !strings.Contains(result.Text(), "is protected: only the owner can change") {
			t.Errorf("%s %s = %q, want it refused", attempt.tool, attempt.args, result.Text())
		}
	}

	ownRun := guard.Origin{Module: Name, Label: "cleanup"}
	if result := run(t, j, ownRun, "notebook", `{"text":"Freed 2 GB last time."}`); result.IsError {
		t.Errorf("the run could not keep its notebook: %s", result.Text())
	}
	if job, _ := files.Get("cleanup"); job.Notebook != "Freed 2 GB last time." || len(job.Check) != 0 {
		t.Errorf("job = %+v", job)
	}
	if data, _ := os.ReadFile(filepath.Join(host.EtcDir(), "cleanup.yaml")); string(data) != owners {
		t.Errorf("the owner's file changed: %q", data)
	}
	if !strings.Contains(j.overview(), "job cleanup (15 4 * * *, next Wed 2 Dec 04:15, protected: the owner's)") {
		t.Errorf("the list does not say the job is protected:\n%s", j.overview())
	}
}

// The jobs Claw ships are files in the owner's folder, put there by
// bootstrap: protected, run from there, and changed there without a new
// binary, a schedule as much as a prompt. An empty one switches its job
// off; the module's settings file beside them is not a job.
func TestTheOwnerChangesOrSwitchesOffAShippedJobInPlace(t *testing.T) {
	j, host := openJobs(t)
	if jobs, _ := j.files.List(); len(jobs) != 0 {
		t.Fatalf("jobs ran without a file: %+v", jobs)
	}
	shipped := installShipped(t, host)
	host.WriteSettings(t, "every: 30s\n")
	jobs, problems := j.files.List()
	if len(jobs) != len(shipped) || len(problems) != 0 {
		t.Fatalf("jobs = %+v, problems %v", jobs, problems)
	}
	for _, job := range jobs {
		if !job.protected {
			t.Errorf("shipped job %s is not protected", job.Name)
		}
	}
	if entries, _ := os.ReadDir(host.Dir()); len(entries) != 0 {
		t.Errorf("the shipped jobs were copied into the agent's folder: %v", entries)
	}
	if !strings.Contains(j.overview(), "job daily-digest (0 19 * * *, next Tue 1 Dec 19:00, in Digest, protected: the owner's)") {
		t.Errorf("overview =\n%s", j.overview())
	}

	ownerWrites(t, host, "daily-digest", strings.Replace(shipped["daily-digest"], `"0 19 * * *"`, `"30 21 * * *"`, 1))
	if !strings.Contains(j.overview(), "job daily-digest (30 21 * * *, next Tue 1 Dec 21:30, in Digest, protected: the owner's)") {
		t.Errorf("the changed schedule was not picked up:\n%s", j.overview())
	}
	switchOff(t, host, "daily-digest")
	if _, err := j.files.Get("daily-digest"); !errors.Is(err, errOff) {
		t.Errorf("a shipped job switched off: %v", err)
	}
	if jobs, _ := j.files.List(); len(jobs) != len(shipped)-1 {
		t.Errorf("jobs = %+v", jobs)
	}
	if result := run(t, j, owner, "save", `{"name":"config","schedule":"0 9 * * *","prompt":"p"}`); !result.IsError {
		t.Errorf("the agent saved a job named after the settings file: %q", result.Text())
	}
	// A name switched off is still the owner's.
	if result := run(t, j, owner, "save", `{"name":"daily-digest","schedule":"0 9 * * *","prompt":"p"}`); !result.IsError {
		t.Errorf("the agent took a name the owner switched off: %q", result.Text())
	}
	// A broken file of the owner's is reported, and still not the agent's.
	ownerWrites(t, host, "retention", "name: [")
	if _, problems := j.files.List(); len(problems) != 1 {
		t.Errorf("problems = %v", problems)
	}
	if result := run(t, j, owner, "delete", `{"name":"retention"}`); !result.IsError {
		t.Errorf("the agent deleted a broken job of the owner's: %q", result.Text())
	}
}

// Only a watch ends when a run of it says it is done, and never a
// protected one: a chore that says done stays, as does a protected watch,
// and a task the module did not start ends nothing. An ended watch can be
// put back.
func TestOnlyAWatchEnds(t *testing.T) {
	j, files := newJobs(t)
	host := j.host.(*hosttest.Host)
	run(t, j, owner, "save", `{"name":"digest","schedule":"30 20 * * *","prompt":"Summarise the day."}`)
	run(t, j, owner, "save", `{"name":"offer","schedule":"*/15 * * * *","prompt":"Look for the offer.","until":"it arrived"}`)
	ownerWrites(t, host, "inbox", "name: inbox\nschedule: \"*/15 * * * *\"\nprompt: Look.\nuntil: never\n")

	for _, name := range []string{"digest", "inbox", "retention"} {
		if got := j.TaskEnded(context.Background(), contract.TaskEnd{Module: Name, Label: name, Done: true}); got != "" {
			t.Errorf("%s ended: %q", name, got)
		}
		if _, err := files.Get(name); err != nil && name != "retention" {
			t.Errorf("%s is gone: %v", name, err)
		}
	}
	if got := j.TaskEnded(context.Background(), contract.TaskEnd{Label: "offer", Done: true}); got != "" {
		t.Errorf("a task of the owner's ended a watch: %q", got)
	}
	if got := j.TaskEnded(context.Background(), contract.TaskEnd{Module: Name, Label: "offer", Done: true}); got != watchEnded {
		t.Errorf("the watch did not end: %q", got)
	}
	if _, err := files.Get("offer"); !errors.Is(err, errNoJob) {
		t.Errorf("the ended watch is still there: %v", err)
	}
	if backups, _ := filepath.Glob(filepath.Join(j.undoDir(), "offer-*.yaml")); len(backups) != 1 {
		t.Errorf("no copy of the ended watch was kept: %v", backups)
	}
}

// A job file that cannot be read is not taken for a missing one: saving
// or putting back over it is refused, so the file stays for the owner.
func TestABrokenJobFileIsNotWrittenOver(t *testing.T) {
	j, files := newJobs(t)
	run(t, j, owner, "save", `{"name":"digest","schedule":"30 20 * * *","prompt":"Summarise the day."}`)
	deleted := run(t, j, owner, "delete", `{"name":"digest"}`)
	broken := "name: digest\nschedule: [\n"
	if err := os.WriteFile(files.path("digest"), []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, attempt := range []struct{ tool, args string }{
		{"save", `{"name":"digest","schedule":"0 21 * * *","prompt":"p"}`},
		{"restore", string(deleted.Reverse[0].Args)},
		{"delete", `{"name":"digest"}`},
	} {
		result := run(t, j, owner, attempt.tool, attempt.args)
		if !result.IsError || !strings.Contains(result.Text(), "cannot be read, so it was left as it is") {
			t.Errorf("%s = %q", attempt.tool, result.Text())
		}
	}
	if data, _ := os.ReadFile(files.path("digest")); string(data) != broken {
		t.Errorf("the broken file was written over: %q", data)
	}
}

// What a job kept goes with it: a new job of the same name neither runs
// at once on the old one's last run nor compares with its old output.
func TestADeletedJobLeavesNothingBehind(t *testing.T) {
	j, files := newJobs(t)
	run(t, j, owner, "save", `{"name":"hourly","schedule":"0 * * * *","prompt":"Look."}`)
	files.writeState("hourly", "last-run", "2026-01-01T00:00:00Z")
	files.writeState("hourly", "output", "old")
	run(t, j, owner, "delete", `{"name":"hourly"}`)
	for _, what := range []string{"last-run", "output"} {
		if files.readState("hourly", what) != "" {
			t.Errorf("%s outlived its job", what)
		}
	}
	// State left by some other way, such as a hand-deleted file, goes
	// when a job of that name is created.
	files.writeState("hourly", "last-run", "2026-01-01T00:00:00Z")
	run(t, j, owner, "save", `{"name":"hourly","schedule":"0 * * * *","prompt":"Look."}`)
	if files.readState("hourly", "last-run") != "" {
		t.Error("a new job inherited the last run of an old one")
	}
}

func TestAJobThatKeepsNoNotebookIsNeverAskedForOneAndRefusesIt(t *testing.T) {
	no := false
	chore := Job{Name: "tidy", Schedule: "0 3 * * *", Prompt: "Tidy up.", protected: true, KeepNotebook: &no}
	if g := goal(chore, "", ""); strings.Contains(g, "# Notebook") {
		t.Errorf("the goal asks for a notebook:\n%s", g)
	}
	parsed, err := parseJob([]byte("name: tidy\nschedule: \"0 3 * * *\"\nprompt: Tidy up.\nkeep_notebook: false\nnotebook: stale notes\n"))
	if err != nil || parsed.keepsNotebook() || parsed.Notebook != "" {
		t.Errorf("parsed = %+v, %v; want no notebook kept or shown", parsed, err)
	}

	j, _ := newJobs(t)
	run(t, j, owner, "save", `{"name":"tidy","schedule":"0 3 * * *","prompt":"Tidy up."}`)
	job, _ := j.files.Get("tidy")
	job.KeepNotebook = &no
	if err := j.files.Save(job); err != nil {
		t.Fatal(err)
	}
	result := run(t, j, guard.Origin{Module: Name, Label: "tidy", Intent: owner.Intent}, "notebook", `{"text":"remember this"}`)
	if !result.IsError || !strings.Contains(result.Text(), "keeps no notebook") {
		t.Errorf("notebook on a job that keeps none = %q", result.Text())
	}
}

func TestTheSettingsFileChangesTheLimitsWithoutARestart(t *testing.T) {
	j, host := openJobs(t)
	save := `{"name":"tidy","schedule":"idle 30m","prompt":"Tidy the drafts."}`
	if result := run(t, j, owner, "save", save); !result.IsError || !strings.Contains(result.Text(), "at most every 1h0m0s") {
		t.Errorf("an idle job more often than idle_least was saved: %q", result.Text())
	}

	host.WriteSettings(t, "idle_least: 30m\n")
	if result := run(t, j, owner, "save", save); result.IsError {
		t.Errorf("the job was refused after idle_least became 30m: %q", result.Text())
	}

	host.WriteSettings(t, "idle_least: soon\n")
	if result := run(t, j, owner, "save", strings.Replace(save, "tidy", "sweep", 1)); result.IsError {
		t.Errorf("a bad file replaced the last good settings: %q", result.Text())
	}
	if health := strings.Join(j.Health(context.Background()), "\n"); !strings.Contains(health, `idle_least: "soon" is not a duration`) {
		t.Errorf("health = %q", health)
	}
	if _, problems := j.files.List(); len(problems) != 0 {
		t.Errorf("the settings file was read as a job: %v", problems)
	}
}

func TestTheShippedSettingsAreTheDefaults(t *testing.T) {
	data, err := os.ReadFile("../../../etc/jobs/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Same(data, Defaults()); err != nil {
		t.Error(err)
	}
}

// A job saved before kept the words it was judged on then; they are no
// longer read, and its next save drops them, keeping all else.
func TestSavingAJobSavedBeforeDropsTheWordsItWasJudgedOn(t *testing.T) {
	j, files := newJobs(t)
	if err := files.Save(Job{Name: "digest", Schedule: "30 20 * * *", Chat: "villa", Prompt: "Summarise the day.",
		Intent: []string{"send me a digest every evening"}}); err != nil {
		t.Fatal(err)
	}
	use(t, j, guard.Origin{Chat: "villa", Intent: []string{"move the digest to nine"}}, "save", `{"name":"digest","schedule":"0 21 * * *"}`)
	job, err := files.Get("digest")
	if err != nil || len(job.Intent) != 0 || job.Prompt != "Summarise the day." || job.Schedule != "0 21 * * *" {
		t.Errorf("after the save: %+v, %v", job, err)
	}
}
