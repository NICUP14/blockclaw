package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blockclaw/internal/base/internal/hosttest"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
)

// judgeModel answers the watch judgement with a fixed verdict.
type judgeModel struct {
	verdict string
	err     error
	asked   int
}

func (m *judgeModel) Complete(context.Context, string, provider.Request) (provider.Result, error) {
	m.asked++
	if m.err != nil {
		return provider.Result{}, m.err
	}
	return provider.Result{Response: provider.Response{Blocks: []provider.Block{provider.Text(m.verdict)}, Stop: provider.StopEnd}}, nil
}

// watching is a jobs module whose checks return whatever output says. The
// origins its checks ran as are recorded.
func watching(t *testing.T, model *judgeModel) (*Jobs, *string, *hosttest.Host, *[]guard.Origin) {
	t.Helper()
	j, _ := newJobs(t)
	host := j.host.(*hosttest.Host)
	os.MkdirAll(filepath.Dir(host.Prompt("watch")), 0o755)
	os.WriteFile(host.Prompt("watch"), []byte("JUDGE"), 0o644)
	output := `{"messages":[]}`
	var origins []guard.Origin
	host.OnCall = func(_ context.Context, origin guard.Origin, _ contract.Call) (contract.Result, error) {
		origins = append(origins, origin)
		if output == "fail" {
			return contract.ErrorResult("IMAP login failed"), nil
		}
		return contract.TextResult(output), nil
	}
	host.Model = model
	return j, &output, host, &origins
}

var offerWatch = Job{Name: "offer", Schedule: "*/15 * * * *", Prompt: "Look for the supplier's offer.", Until: "the offer arrived",
	Check: []contract.Call{{Tool: "mail.imap_get_latest_emails", Args: json.RawMessage(`{"count":15}`)}}}

func TestAJobWithoutACheckRunsInFull(t *testing.T) {
	j, _ := newJobs(t)
	decided := j.decide(context.Background(), Job{Name: "digest", Prompt: "Summarise the day."})
	if decided.goal != "Summarise the day.\n\n# Notebook\n(empty)" || decided.report != nil {
		t.Errorf("outcome = %+v", decided)
	}
}

// A run's goal is the job's data under plain headings and nothing else:
// what to do with each section is the using-jobs skill's, never text in
// code. A section with nothing in it is left out, but a job that keeps a
// notebook always shows one; a job that keeps none never does.
func TestARunsGoalHoldsOnlyTheJobsData(t *testing.T) {
	no := false
	watch := Job{Name: "offer", Prompt: "Look for the supplier's offer.", Until: "the offer arrived", Notebook: "Offers come from offers@supplier.example."}
	chore := Job{Name: "tidy", Prompt: "Tidy up.", KeepNotebook: &no, Notebook: "stale notes"}
	for _, tc := range []struct {
		name, checked, request, want string
		job                          Job
	}{
		{"every section", "## mail.imap_get_latest_emails\nOffer 118", "say what it costs", "Look for the supplier's offer." +
			"\n\n# Watch ends when\nthe offer arrived" +
			"\n\n# The owner asks this run also\nsay what it costs" +
			"\n\n# Notebook\nOffers come from offers@supplier.example." +
			"\n\n# What the check found\n## mail.imap_get_latest_emails\nOffer 118", watch},
		{"a notebook not written yet", "", "  ", "Summarise the day.\n\n# Notebook\n(empty)", Job{Name: "digest", Prompt: "Summarise the day."}},
		{"a job that keeps no notebook", "", "", "Tidy up.", chore},
		{"a job that keeps no notebook, asked more", "", "say what was freed", "Tidy up.\n\n# The owner asks this run also\nsay what was freed", chore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := goal(tc.job, tc.checked, tc.request); got != tc.want {
				t.Errorf("goal =\n%s\n\nwant\n%s", got, tc.want)
			}
		})
	}
}

func TestACheckSettlesARunFromTheCheapestStepUp(t *testing.T) {
	model := &judgeModel{verdict: `{"relevant":false,"urgent":false,"done":false,"needs_run":false,"summary":""}`}
	j, output, host, origins := watching(t, model)
	j.files.Save(offerWatch)
	ctx := context.Background()

	// New output, judged irrelevant: nothing happens.
	if err := j.start(ctx, offerWatch); err != nil || len(host.Posts())+len(host.Tasks()) != 0 || model.asked != 1 {
		t.Errorf("first look: err %v, posts %v, tasks %v, asked %d", err, host.Posts(), host.Tasks(), model.asked)
	}
	// The check ran as a run of the job: reading only, judged by its request.
	if origin := (*origins)[0]; !origin.ReadOnly || origin.Label != "offer" {
		t.Errorf("origin = %+v", origin)
	}
	if asked := host.Asked(); len(asked) != 1 || asked[0] != "watch" {
		t.Errorf("asked = %v", asked)
	}
	// The same output: not even the model is asked.
	j.start(ctx, offerWatch)
	if len(host.Posts())+len(host.Tasks()) != 0 || model.asked != 1 {
		t.Errorf("unchanged: posts %v, tasks %v, asked %d", host.Posts(), host.Tasks(), model.asked)
	}
	// A change that matters is reported, and ends the watch.
	*output = `{"messages":[{"from":"offers@supplier.example","subject":"Offer 118"}]}`
	model.verdict = `{"relevant":true,"urgent":true,"done":true,"needs_run":false,"summary":"The offer arrived: 412 EUR."}`
	j.start(ctx, offerWatch)
	posts := host.Posts()
	if len(posts) != 1 || posts[0].Text != "The offer arrived: 412 EUR.\n\nThis watch has ended." || posts[0].Level != contract.LevelUrgent ||
		len(posts[0].Replies) != 1 || posts[0].Replies[0] != "Look into it" {
		t.Fatalf("posts = %+v", posts)
	}
	if _, err := j.files.Get("offer"); err == nil {
		t.Error("the watch is still scheduled")
	}
}

// A check's output over the input guard is saved whole where a run can
// read it, and its beginning given, as a task's tool result is; the same
// output gives the same file and note, so it still reads as unchanged and
// no model is asked again; a new one replaces the job's earlier file.
func TestACheckOutputOverTheInputGuardIsSavedAndStillReadsAsUnchanged(t *testing.T) {
	model := &judgeModel{verdict: `{"relevant":false,"urgent":false,"done":false,"needs_run":false,"summary":""}`}
	j, output, host, _ := watching(t, model)
	host.Input = 2000
	*output = strings.Repeat("From: supplier@example.com, Subject: offer\n", 500)
	ctx := context.Background()

	checked, err := j.runCheck(ctx, offerWatch)
	if err != nil {
		t.Fatal(err)
	}
	if len(checked) > host.Input || !strings.Contains(checked, "too big to read at once") || !strings.HasPrefix(checked, "## mail.imap_get_latest_emails\nFrom: ") {
		t.Fatalf("the check gave %d bytes: …%s", len(checked), checked[max(0, len(checked)-200):])
	}
	files, _ := filepath.Glob(filepath.Join(host.Workspace(), "checks", "offer", "result-*.txt"))
	if saved, _ := os.ReadFile(files[0]); len(files) != 1 || !strings.HasSuffix(string(saved), *output) {
		t.Errorf("%d files saved, want the whole output in one", len(files))
	}

	if err := j.start(ctx, offerWatch); err != nil || model.asked != 1 {
		t.Fatalf("first look: err %v, asked %d", err, model.asked)
	}
	if err := j.start(ctx, offerWatch); err != nil || model.asked != 1 {
		t.Errorf("the same output was judged again: asked %d", model.asked)
	}

	// A new output replaces the job's earlier one: only the latest is kept.
	*output = strings.Repeat("From: other@example.com, Subject: a second offer\n", 500)
	if _, err := j.runCheck(ctx, offerWatch); err != nil {
		t.Fatal(err)
	}
	if files, _ := filepath.Glob(filepath.Join(host.Workspace(), "checks", "offer", "result-*.txt")); len(files) != 1 {
		t.Errorf("%d check outputs kept, want only the latest", len(files))
	}
}

func TestAChangeThatNeedsLookingIntoStartsAFullRunWithWhatWasFound(t *testing.T) {
	model := &judgeModel{verdict: `{"relevant":true,"urgent":false,"done":false,"needs_run":true,"summary":""}`}
	j, _, host, _ := watching(t, model)
	j.start(context.Background(), offerWatch)
	tasks := host.Tasks()
	if len(tasks) != 1 || tasks[0].Label != "offer" {
		t.Fatalf("tasks = %+v", tasks)
	}
	for _, want := range []string{"# Watch ends when\nthe offer arrived", "# What the check found\n## mail.imap_get_latest_emails"} {
		if !strings.Contains(tasks[0].Goal, want) {
			t.Errorf("goal lacks %q:\n%s", want, tasks[0].Goal)
		}
	}
	if strings.Join(tasks[0].Intent, "|") != offerWatch.Prompt {
		t.Errorf("a run whose goal holds what the check read is judged on %q, want its prompt alone", tasks[0].Intent)
	}
	// The check's calls count as what the run ran.
	if ran := tasks[0].Ran; len(ran) != len(offerWatch.Check) || ran[0].Tool != offerWatch.Check[0].Tool {
		t.Errorf("the run's calls before it started = %+v, want the check %+v", ran, offerWatch.Check)
	}
	// Without a judgement, a full run decides too.
	j2, output, _, _ := watching(t, &judgeModel{err: errors.New("down")})
	*output = "something new"
	if decided := j2.decide(context.Background(), offerWatch); decided.goal == "" {
		t.Error("a failed judgement settled the run")
	}
}

func TestABrokenCheckIsFiledAndRunsInFullAtMostEverySixHours(t *testing.T) {
	model := &judgeModel{}
	j, output, host, _ := watching(t, model)
	*output = "fail"
	ctx := context.Background()
	if decided := j.decide(ctx, offerWatch); decided.goal == "" || len(host.Problems()) != 1 || !strings.Contains(host.Problems()[0].Evidence, "IMAP login failed") {
		t.Errorf("first failure: %+v, problems %+v", decided, host.Problems())
	} else if len(decided.checked) != 0 {
		t.Errorf("a run without the check's output counts the failed check as ran: %+v", decided.checked)
	}
	if decided := j.decide(ctx, offerWatch); decided.goal != "" || len(host.Problems()) != 1 {
		t.Errorf("a broken check ran in full again at once: %+v", decided)
	}
	if model.asked != 0 {
		t.Error("a failed check was judged")
	}
	// Six hours later a full run starts again, without the check.
	host.Clock = host.Clock.Add(Defaults().Check.BrokenRetry)
	if decided := j.decide(ctx, offerWatch); decided.goal == "" {
		t.Error("a broken check was never retried")
	}
	// A check that a tool refuses to run never even starts.
	host.OnLooks = func(contract.Call) error { return errors.New("does more than look") }
	j.forget("offer")
	problems := host.Problems()
	if decided := j.decide(ctx, offerWatch); decided.goal == "" || !strings.Contains(host.Problems()[len(problems)].Evidence, "does more than look") {
		t.Errorf("an unusable check: %+v", decided)
	}
}

// A run is judged against its job's prompt alone, the owner's own or one
// the classifier let the agent save on the owner's words; never its goal,
// which holds its notebook and what its check read, nor words a job
// saved before kept.
func TestARunIsJudgedOnItsPromptNeverItsGoal(t *testing.T) {
	owners := Job{Name: "tidy", Schedule: "0 3 * * *", Prompt: "Tidy the task folders.", protected: true}
	withNotes := owners
	withNotes.Notebook = "Last time: freed 2 GB."
	agents := Job{Name: "prices", Schedule: "0 9 * * *", Prompt: "Look up the oak price."}
	savedBefore := agents
	savedBefore.Intent = []string{"tell me when oak gets cheaper"}
	for _, tc := range []struct {
		name   string
		job    Job
		intent []string
	}{
		{"the owner's job", owners, []string{"Tidy the task folders."}},
		{"the owner's job with a notebook", withNotes, []string{"Tidy the task folders."}},
		{"the agent's job", agents, []string{"Look up the oak price."}},
		{"the agent's job saved before", savedBefore, []string{"Look up the oak price."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j, _, host, _ := watching(t, &judgeModel{})
			if err := j.start(context.Background(), tc.job); err != nil {
				t.Fatal(err)
			}
			tasks := host.Tasks()
			if len(tasks) != 1 {
				t.Fatalf("tasks = %+v", tasks)
			}
			if strings.Join(tasks[0].Intent, "|") != strings.Join(tc.intent, "|") {
				t.Errorf("intent = %q, want %q", tasks[0].Intent, tc.intent)
			}
		})
	}
}

func TestAJobsOwnReportFollowsTheChatItsLastFullRunReportedIn(t *testing.T) {
	model := &judgeModel{verdict: `{"relevant":true,"urgent":false,"done":false,"needs_run":false,"summary":"A reply came."}`}
	j, output, host, _ := watching(t, model)
	ctx := context.Background()
	watch := offerWatch
	watch.Until = ""
	j.files.Save(watch)
	reportedIn := func(change string) string {
		t.Helper()
		*output = change
		before := len(host.Posts())
		if err := j.start(ctx, watch); err != nil {
			t.Fatal(err)
		}
		posts := host.Posts()
		if len(posts) != before+1 {
			t.Fatalf("posts = %+v, want one more", posts)
		}
		return posts[len(posts)-1].Chat
	}

	// Before any full run has reported: the job's chat, or the module's
	// own chat, never the chat the owner happened to write in last.
	if chat := reportedIn("one"); chat != Chat {
		t.Errorf("before any run, a job without a chat reported in %q, want %q", chat, Chat)
	}
	watch.Chat = "Projects"
	if chat := reportedIn("two"); chat != "Projects" {
		t.Errorf("before any run, reported in %q, want the job's chat", chat)
	}

	// A full run reported in another chat: the job's own reports follow.
	j.TaskEnded(ctx, contract.TaskEnd{Module: Name, Label: watch.Name, Chat: "Projects", PostedIn: "Mail"})
	if chat := reportedIn("three"); chat != "Mail" {
		t.Errorf("after a run reported in Mail, reported in %q", chat)
	}
	// A run that posted nothing changes nothing.
	j.TaskEnded(ctx, contract.TaskEnd{Module: Name, Label: watch.Name, Chat: "Projects"})
	if chat := reportedIn("four"); chat != "Mail" {
		t.Errorf("after a run that posted nothing, reported in %q", chat)
	}
	// A run that reported in its own chat brings them back to the job's.
	j.TaskEnded(ctx, contract.TaskEnd{Module: Name, Label: watch.Name, Chat: "Projects", PostedIn: "Projects"})
	if chat := reportedIn("five"); chat != "Projects" {
		t.Errorf("after a run reported in its own chat, reported in %q", chat)
	}
	// Another module's task is not a run of the job.
	j.TaskEnded(ctx, contract.TaskEnd{Module: "reminders", Label: watch.Name, Chat: "Projects", PostedIn: "Elsewhere"})
	if chat := reportedIn("six"); chat != "Projects" {
		t.Errorf("another module's task moved the job's reports to %q", chat)
	}
}

// A run started by hand is the run its schedule would start, in full: the
// check is not consulted, since it could settle the run without doing what
// the owner asked for, and the schedule goes on as before.
func TestARunByHandStartsTheJobNowAndLeavesItsSchedule(t *testing.T) {
	j, _ := newJobs(t)
	host := j.host.(*hosttest.Host)
	run(t, j, owner, "save", `{"name":"supplier-offer","schedule":"0 9 * * *","role":"fast","mode":"read","chat":"Jobs",
		"prompt":"Look for the supplier's offer.","until":"it arrived","check":[{"tool":"mail.imap_get_latest_emails"}]}`)
	host.OnCall = func(context.Context, guard.Origin, contract.Call) (contract.Result, error) {
		t.Error("a run by hand ran the job's check")
		return contract.TextResult(""), nil
	}
	job, _ := j.files.Get("supplier-offer")
	before, _ := j.nextRun(job)

	started := run(t, j, guard.Origin{Intent: []string{"run the supplier-offer job now"}}, "run", `{"name":"supplier-offer"}`)
	if started.IsError || started.Text() != "Started a run of supplier-offer now; it reports in the chat Jobs. Its schedule is unchanged." {
		t.Fatalf("run = %q", started.Text())
	}
	tasks := host.Tasks()
	want := contract.TaskRequest{Chat: "Jobs", Goal: goal(job, "", ""), Role: "fast", ReadOnly: true, Label: "supplier-offer"}
	if len(tasks) != 1 || tasks[0].Goal != want.Goal || tasks[0].Chat != want.Chat || tasks[0].Role != want.Role ||
		tasks[0].ReadOnly != want.ReadOnly || tasks[0].Label != want.Label {
		t.Fatalf("tasks = %+v", tasks)
	}
	// Judged against the job's prompt, as a scheduled run is, and the
	// owner's words that asked for this run.
	if intent := tasks[0].Intent; len(intent) != 2 || intent[0] != job.Prompt || intent[1] != "run the supplier-offer job now" {
		t.Errorf("intent = %q", intent)
	}
	if after, _ := j.nextRun(job); !after.Equal(before) || j.files.readState("supplier-offer", "last-run") != "" {
		t.Errorf("the schedule moved: next %v, then %v", before, after)
	}
}

func TestARunByHandIsRefusedForAJobThatCannotRunNow(t *testing.T) {
	j, _ := newJobs(t)
	host := j.host.(*hosttest.Host)
	run(t, j, owner, "save", `{"name":"digest","schedule":"30 20 * * *","prompt":"Summarise the day."}`)
	switchOff(t, host, "retention")

	for _, refused := range []struct{ name, says string }{
		{"nothing-here", `there is no job named "nothing-here"`},
		{"retention", "the owner switched off the job retention"},
	} {
		if result := run(t, j, owner, "run", `{"name":"`+refused.name+`"}`); !result.IsError || !strings.Contains(result.Text(), refused.says) {
			t.Errorf("run %s = %q", refused.name, result.Text())
		}
	}
	if first := run(t, j, owner, "run", `{"name":"digest"}`); first.IsError {
		t.Fatalf("first run = %q", first.Text())
	}
	again := run(t, j, owner, "run", `{"name":"digest"}`)
	if !again.IsError || again.Text() != "digest is already running: its run started at Tue 1 Dec 07:30 and has not finished" {
		t.Errorf("second run = %q", again.Text())
	}
	// Once its end is heard, it can run again.
	j.TaskEnded(context.Background(), contract.TaskEnd{Module: Name, Label: "digest"})
	if third := run(t, j, owner, "run", `{"name":"digest"}`); third.IsError || len(host.Tasks()) != 2 {
		t.Errorf("after the end: %q, tasks %d", third.Text(), len(host.Tasks()))
	}
}

// "/jobs run <name>" is the owner's own decision: it starts the run with
// no question to anyone, and answers as the tool does.
func TestTheOwnerStartsAJobFromChat(t *testing.T) {
	j, _ := newJobs(t)
	host := j.host.(*hosttest.Host)
	run(t, j, owner, "save", `{"name":"digest","schedule":"30 20 * * *","prompt":"Summarise the day."}`)
	command := j.Commands()[0]
	answer, err := command.Run(context.Background(), contract.CommandRequest{Argument: " run  digest "})
	if err != nil || answer != "Started a run of digest now; it reports in the chat villa. Its schedule is unchanged." {
		t.Fatalf("/jobs run digest = %q, %v", answer, err)
	}
	if tasks := host.Tasks(); len(tasks) != 1 || tasks[0].Label != "digest" || len(host.Asked()) != 0 {
		t.Errorf("tasks %+v, asked %v", tasks, host.Asked())
	}
	// What the owner is told to send is written by the channel they used,
	// never in a syntax of the module's own.
	written := func(command string) string { return "<" + command + ">" }
	if answer, _ := command.Run(context.Background(), contract.CommandRequest{Argument: "run nothing-here", CommandText: written}); !strings.Contains(answer, "there is no job named") || !strings.Contains(answer, "<jobs> lists them") {
		t.Errorf("/jobs run nothing-here = %q", answer)
	}
	if answer, _ := command.Run(context.Background(), contract.CommandRequest{Argument: "dance", CommandText: written}); !strings.Contains(answer, "Say <jobs> for the list, or <jobs run <name>> starts") {
		t.Errorf("/jobs dance = %q", answer)
	}
}

// The owner's notify settings decide how loud a job's report is, through
// the level the module gives the kernel: a check's report and a run's
// result alike, a digest by its own setting.
func TestTheNotifySettingsDecideHowLoudAJobsReportIs(t *testing.T) {
	mail := Job{Name: "mail", Schedule: "0 * * * *", Prompt: "Triage mail."}
	digest := Job{Name: "evening", Schedule: "0 19 * * *", Prompt: "Summarise the day.", Notify: NotifyDigest}
	tests := []struct {
		settings           string
		job                Job
		wantCheck, wantRun contract.Level
	}{
		// The defaults: a report when it is worth it, a digest always.
		{"", mail, contract.LevelNormal, contract.LevelNormal},
		{"", digest, contract.LevelNormal, contract.LevelUrgent},
		{"notify:\n  job_report: true\n", mail, contract.LevelNormal, contract.LevelUrgent},
		{"notify:\n  job_report: false\n", mail, contract.LevelQuiet, contract.LevelQuiet},
		{"notify:\n  digest: false\n", digest, contract.LevelQuiet, contract.LevelQuiet},
		// job_report is not the digest's setting, nor digest a job's.
		{"notify:\n  job_report: false\n", digest, contract.LevelNormal, contract.LevelUrgent},
		{"notify:\n  job_report: true\n  digest: false\n", digest, contract.LevelQuiet, contract.LevelQuiet},
		{"notify:\n  digest: false\n", mail, contract.LevelNormal, contract.LevelNormal},
	}
	for _, tt := range tests {
		j, host := openJobs(t)
		if tt.settings != "" {
			host.WriteSettings(t, tt.settings)
		}
		check, run := j.level(tt.job, false), j.level(tt.job, true)
		if check != tt.wantCheck || run != tt.wantRun {
			t.Errorf("%q, %s: check %q, run %q; want %q, %q", tt.settings, tt.job.Name, check, run, tt.wantCheck, tt.wantRun)
		}
	}

	// A run goes to the kernel with its level.
	j, host := openJobs(t)
	host.WriteSettings(t, "notify:\n  job_report: false\n")
	if _, err := j.launch(context.Background(), mail, "Triage mail.", nil); err != nil {
		t.Fatal(err)
	}
	if tasks := host.Tasks(); len(tasks) != 1 || tasks[0].Level != contract.LevelQuiet {
		t.Errorf("tasks = %+v, want one at the quiet level", tasks)
	}
}

// A job whose file names no chat runs in the module's own, never in the
// chat the owner happened to write in last; one that names a chat runs
// there. Its posts land there without the model naming the chat.
func TestAJobRunsInTheChatItsFileNamesElseJobs(t *testing.T) {
	j, _ := newJobs(t)
	host := j.host.(*hosttest.Host)
	ctx := context.Background()
	for _, job := range []Job{{Name: "retention", Prompt: "Tidy."}, {Name: "daily-digest", Chat: "Digest", Prompt: "Sum up."}} {
		if _, err := j.launch(ctx, job, goal(job, "", ""), nil); err != nil {
			t.Fatal(err)
		}
	}
	if tasks := host.Tasks(); len(tasks) != 2 || tasks[0].Chat != Chat || tasks[1].Chat != "Digest" {
		t.Errorf("tasks = %+v, want retention in %s and daily-digest in Digest", tasks, Chat)
	}
}

// A run started by hand can be asked to do something more, for every job,
// the owner's too: the request, in the agent's words, is in the run's
// goal after the job's prompt, and the run is judged against the job's
// own words and the owner's messages that asked, never the request.
func TestARunByHandCarriesTheOwnersRequest(t *testing.T) {
	j, _ := newJobs(t)
	host := j.host.(*hosttest.Host)
	installShipped(t, host)
	ownerWrites(t, host, "tidy", "name: tidy\nschedule: \"0 3 * * *\"\nprompt: Tidy the task folders.\n")
	asking := guard.Origin{Intent: []string{"run tidy now and fix its notes, they are wrong"}}

	started := run(t, j, asking, "run", `{"name":"tidy","request":"check the notebook and correct it"}`)
	if started.IsError {
		t.Fatalf("run = %q", started.Text())
	}
	tasks := host.Tasks()
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v", tasks)
	}
	if !strings.HasPrefix(tasks[0].Goal, "Tidy the task folders.\n\n# The owner asks this run also\ncheck the notebook and correct it") {
		t.Errorf("goal = %q", tasks[0].Goal)
	}
	if intent := tasks[0].Intent; len(intent) != 2 || intent[0] != "Tidy the task folders." || intent[1] != asking.Intent[0] {
		t.Errorf("intent = %q, want the job's own words and the owner's that asked", intent)
	}
}
