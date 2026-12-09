package jobs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"blockclaw/internal/base/internal/hosttest"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
)

// Interaction tests: the whole flow of a job between the owner, Claw and
// the module, through the module's public entry points only (Module.Open,
// its tool, its command, its thread, the kernel's events), with the fake
// kernel. What the owner sees is what was posted; what the agent receives
// is the task the module asked for.

// fastModel is the fast model behind the watch judgement: it answers each
// question with what verdict says, and keeps every question it was put.
type fastModel struct {
	mu      sync.Mutex
	verdict func(input map[string]any) string
	asked   []provider.Request
}

func (m *fastModel) Complete(_ context.Context, _ string, request provider.Request) (provider.Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked = append(m.asked, request)
	var input map[string]any
	json.Unmarshal([]byte(request.Messages[0].Text()), &input)
	answer := m.verdict(input)
	return provider.Result{Response: provider.Response{Blocks: []provider.Block{provider.Text(answer)}, Stop: provider.StopEnd}}, nil
}

// questions returns what the judgement was shown, oldest first, with the
// instructions it was given.
func (m *fastModel) questions() (inputs []map[string]any, instructions []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, request := range m.asked {
		var input map[string]any
		json.Unmarshal([]byte(request.Messages[0].Text()), &input)
		inputs = append(inputs, input)
		instructions = append(instructions, request.System[0].Text)
	}
	return inputs, instructions
}

// verdictOf writes a judgement as the fast model answers it.
func verdictOf(relevant, urgent, done, needsRun bool, summary, reason string) string {
	data, _ := json.Marshal(map[string]any{"relevant": relevant, "urgent": urgent, "done": done, "needs_run": needsRun, "summary": summary, "reason": reason})
	return string(data)
}

// feed is a read-only ability a check calls: it answers what its text
// holds, and keeps the calls it was asked with their origin.
type feed struct {
	mu      sync.Mutex
	text    string
	calls   []contract.Call
	origins []guard.Origin
}

func (f *feed) set(text string) {
	f.mu.Lock()
	f.text = text
	f.mu.Unlock()
}

func (f *feed) called() ([]contract.Call, []guard.Origin) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]contract.Call(nil), f.calls...), append([]guard.Origin(nil), f.origins...)
}

// openWatching opens the module through its contract, on a fake kernel
// whose clock is 07:30 on Tuesday 1 December 2026, with the watch
// judgement's instructions installed and a feed for checks to read.
func openWatching(t *testing.T, model *fastModel) (*Jobs, *hosttest.Host, *feed) {
	t.Helper()
	host := hosttest.New(t)
	host.Clock = time.Date(2026, 12, 1, 7, 30, 0, 0, time.Local)
	host.Model = model
	if err := os.MkdirAll(filepath.Dir(host.Prompt("watch")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(host.Prompt("watch"), []byte("JUDGE the change."), 0o644); err != nil {
		t.Fatal(err)
	}
	source := &feed{text: "no offer yet"}
	host.OnCall = func(_ context.Context, origin guard.Origin, call contract.Call) (contract.Result, error) {
		source.mu.Lock()
		defer source.mu.Unlock()
		source.calls = append(source.calls, call)
		source.origins = append(source.origins, origin)
		return contract.TextResult(source.text), nil
	}
	builtin, err := Module.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	return builtin.(*Jobs), host, source
}

// use calls one of the module's actions for a task of the given origin.
func use(t *testing.T, j *Jobs, origin guard.Origin, action, args string) contract.Result {
	t.Helper()
	result, err := j.Call(guard.WithOrigin(context.Background(), origin), action, json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return result
}

// lookAt moves the clock to a time of Tuesday 1 December 2026 and lets
// the module's own thread (contract.Runner) look once, until happened
// says the look did what the test waits for.
func lookAt(t *testing.T, j *Jobs, host *hosttest.Host, at string, happened func() bool) {
	t.Helper()
	parsed, err := time.ParseInLocation("2006-01-02 15:04", "2026-12-01 "+at, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	host.Clock = parsed
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		j.Run(ctx)
		close(stopped)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !happened() {
		if time.Now().After(deadline) {
			cancel()
			<-stopped
			t.Fatalf("at %s the scheduler did not do what was expected", at)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-stopped
}

// runsSay reports whether the job's runs, as jobs.runs lists them, hold
// the line.
func runsSay(t *testing.T, j *Jobs, name, line string) func() bool {
	return func() bool {
		result, err := j.Call(context.Background(), "runs", json.RawMessage(`{"name":"`+name+`"}`))
		return err == nil && strings.Contains(result.Text(), line)
	}
}

var askedForTheOffer = guard.Origin{Chat: "villa", Intent: []string{"tell me when the supplier's offer arrives"}}

// The owner asks for a watch, and the module carries it from its first
// check to its end: each due check reads as a run of the job (reading
// only, judged against the owner's words), an unchanged output costs no
// model, a change the judgement finds not worth telling stays quiet with
// its reason recorded, one worth telling is posted in the job's chat with
// a reply to look into it, and the one that meets its end condition ends
// the watch, which says so.
func TestAWatchTheOwnerAskedForRunsFromItsFirstCheckToItsEnd(t *testing.T) {
	model := &fastModel{}
	j, host, source := openWatching(t, model)

	saved := use(t, j, askedForTheOffer, "save", `{"name":"supplier-offer","schedule":"*/15 * * * *","chat":"Supplier","mode":"read","role":"fast",
		"prompt":"Look for the supplier's offer in the feed.","until":"the final offer has arrived",
		"check":[{"tool":"feed.latest","args":{"count":5}}]}`)
	if saved.IsError || !strings.HasPrefix(saved.Text(), "Watching: watch supplier-offer (*/15 * * * *, next Tue 1 Dec 07:45, role fast, in Supplier): ") {
		t.Fatalf("save = %q", saved.Text())
	}

	// 07:45, the first check: new output, not worth telling.
	model.verdict = func(map[string]any) string {
		return verdictOf(false, false, false, false, "", "only the feed's visitor counter is there")
	}
	lookAt(t, j, host, "07:45", runsSay(t, j, "supplier-offer", "not worth telling"))
	calls, origins := source.called()
	if len(calls) != 1 || calls[0].Tool != "feed.latest" || string(calls[0].Args) != `{"count":5}` {
		t.Fatalf("check calls = %+v", calls)
	}
	if origin := origins[0]; !origin.ReadOnly || origin.Module != Name || origin.Label != "supplier-offer" || origin.Chat != "Supplier" ||
		strings.Join(origin.Intent, "|") != "Look for the supplier's offer in the feed." {
		t.Errorf("the check ran as %+v, want a read-only run of the job judged against its prompt", origin)
	}
	inputs, instructions := model.questions()
	if len(inputs) != 1 || instructions[0] != "JUDGE the change." {
		t.Fatalf("questions = %v, instructions %q", inputs, instructions)
	}
	if first := inputs[0]; first["question"] != "Look for the supplier's offer in the feed." || first["until"] != "the final offer has arrived" ||
		first["notebook"] != "" || first["previous_output"] != "" || first["current_output"] != "## feed.latest\nno offer yet" {
		t.Errorf("the judgement was shown %v", first)
	}
	if asked := host.Asked(); len(asked) != 1 || asked[0] != "watch" {
		t.Errorf("the question was booked as %v", asked)
	}

	// 08:00, the same output: no model at all.
	lookAt(t, j, host, "08:00", runsSay(t, j, "supplier-offer", "#2 Tue 1 Dec 08:00: unchanged"))
	if inputs, _ := model.questions(); len(inputs) != 1 {
		t.Errorf("an unchanged output was judged: %d questions", len(inputs))
	}

	// 08:15, a change worth telling: the owner is told in the job's chat.
	source.set("Offer 118 from the supplier: 412 EUR")
	model.verdict = func(map[string]any) string {
		return verdictOf(true, false, false, false, "A first offer arrived: 412 EUR.", "the supplier sent an offer")
	}
	lookAt(t, j, host, "08:15", func() bool { return len(host.Posts()) == 1 })
	posts := host.Posts()
	if post := posts[0]; post.Chat != "Supplier" || post.Text != "A first offer arrived: 412 EUR." || post.Level != contract.LevelNormal ||
		strings.Join(post.Replies, ",") != "Look into it" {
		t.Errorf("post = %+v", post)
	}
	if inputs, _ := model.questions(); inputs[1]["previous_output"] != "## feed.latest\nno offer yet" ||
		inputs[1]["current_output"] != "## feed.latest\nOffer 118 from the supplier: 412 EUR" {
		t.Errorf("the second judgement was shown %v", inputs[1])
	}
	if len(host.Tasks()) != 0 {
		t.Errorf("a report the check settled started a task: %+v", host.Tasks())
	}

	// 08:30, the end condition is met: told, urgently, and the watch ends.
	source.set("Offer 119 from the supplier, final: 398 EUR")
	model.verdict = func(map[string]any) string {
		return verdictOf(true, true, true, false, "The final offer arrived: 398 EUR, valid until Friday.", "the final offer is the end condition")
	}
	lookAt(t, j, host, "08:30", func() bool { return len(host.Posts()) == 2 })
	if post := host.Posts()[1]; post.Text != "The final offer arrived: 398 EUR, valid until Friday.\n\n"+watchEnded || post.Level != contract.LevelUrgent || post.Chat != "Supplier" {
		t.Errorf("the last post = %+v", post)
	}
	if listed := use(t, j, askedForTheOffer, "list", `{}`); listed.Text() != "There are no scheduled jobs." {
		t.Errorf("after the end, list = %q", listed.Text())
	}
	if runs := use(t, j, askedForTheOffer, "runs", `{"name":"supplier-offer"}`); !runs.IsError || !strings.Contains(runs.Text(), `there is no job named "supplier-offer"`) {
		t.Errorf("an ended watch's runs = %q", runs.Text())
	}
	if calls, _ := source.called(); len(calls) != 4 {
		t.Errorf("the check ran %d times, want 4", len(calls))
	}
}

// A notebook's links are the job's arguments: what a run keeps there as
// [last-check](…) is what the next check reads as "$last-check", a value
// with spaces in <>, an argument the notebook does not hold is empty, and
// a dollar amount is left as written.
func TestACheckReadsItsArgumentsFromTheNotebooksLinks(t *testing.T) {
	model := &fastModel{verdict: func(map[string]any) string { return verdictOf(false, false, false, false, "", "nothing new") }}
	j, host, source := openWatching(t, model)
	asked := guard.Origin{Chat: "Roads", Intent: []string{"every hour, tell me the new road project news"}}
	if saved := use(t, j, asked, "save", `{"name":"road-news","schedule":"5 * * * *","chat":"Road news","mode":"read","role":"fast",
		"prompt":"Report the new road stories that matter.",
		"check":[{"tool":"aggregator.check","args":{"since":"$last-check","topic":"$topic","only":["$missing"],"price":"$5","limit":3}}]}`); saved.IsError {
		t.Fatalf("save = %q", saved.Text())
	}
	run := guard.Origin{Module: Name, Label: "road-news"}
	if kept := use(t, j, run, "notebook", `{"text":"Skip opinion pieces.\n\n[last-check](2026-12-01T07:05:12+02:00)\n[topic](<Road projects>)"}`); kept.IsError {
		t.Fatalf("notebook = %q", kept.Text())
	}

	lookAt(t, j, host, "08:05", runsSay(t, j, "road-news", "not worth telling"))
	calls, _ := source.called()
	want := `{"limit":3,"only":[""],"price":"$5","since":"2026-12-01T07:05:12+02:00","topic":"Road projects"}`
	if len(calls) != 1 || string(calls[0].Args) != want {
		t.Fatalf("the check was called with %s, want %s", calls[0].Args, want)
	}
	if job, _ := j.files.Get("road-news"); !strings.Contains(string(job.Check[0].Args), `"$last-check"`) {
		t.Errorf("the job's check lost its argument: %s", job.Check[0].Args)
	}
}

// A run's notebook is what the next run starts with, and what the
// judgement of the next check is shown: kept in the job's file for
// Claw's own job, and with the job's state for the owner's, whose file
// stays as root wrote it. A change worth telling that the judgement does
// not put into words starts a full run with what the check found.
func TestARunsNotebookReachesTheNextRunAndTheJudgement(t *testing.T) {
	const owners = "name: offer\nschedule: \"*/15 * * * *\"\nchat: Supplier\nprompt: Look for the supplier's offer in the feed.\n" +
		"until: the offer has arrived\ncheck:\n  - tool: feed.latest\n"
	for _, protected := range []bool{false, true} {
		name := map[bool]string{false: "Claw's own job", true: "the owner's job"}[protected]
		t.Run(name, func(t *testing.T) {
			// Worth telling, but with nothing to tell: a full run works it out.
			model := &fastModel{verdict: func(map[string]any) string { return verdictOf(true, false, false, false, "  ", "something changed") }}
			j, host, source := openWatching(t, model)
			if protected {
				ownerWrites(t, host, "offer", owners)
				// The module first sees it now, as the owner lists the jobs:
				// it is never run for a slot that passed before.
				use(t, j, askedForTheOffer, "list", `{}`)
			} else {
				use(t, j, askedForTheOffer, "save", `{"name":"offer","schedule":"*/15 * * * *","chat":"Supplier",
					"prompt":"Look for the supplier's offer in the feed.","until":"the offer has arrived","check":[{"tool":"feed.latest"}]}`)
			}

			lookAt(t, j, host, "07:45", func() bool { return len(host.Tasks()) == 1 })
			first := host.Tasks()[0]
			want := "Look for the supplier's offer in the feed.\n\n# Watch ends when\nthe offer has arrived\n\n# Notebook\n(empty)\n\n# What the check found\n## feed.latest\nno offer yet"
			if first.Goal != want || first.Chat != "Supplier" || first.Label != "offer" {
				t.Errorf("the first run = %+v\nwant the goal\n%s", first, want)
			}
			// The owner's job and the agent's alike: judged on the prompt.
			wantIntent := "Look for the supplier's offer in the feed."
			if strings.Join(first.Intent, "|") != wantIntent {
				t.Errorf("the run is judged against %q, want %q", first.Intent, wantIntent)
			}
			if runs := use(t, j, askedForTheOffer, "runs", `{"name":"offer"}`).Text(); !strings.Contains(runs, "#1 Tue 1 Dec 07:45: started a task, task #1: "+
				"the check's output changed, and the judge asked for a full run") {
				t.Errorf("runs = %q", runs)
			}

			// The run keeps its notebook, and its end is heard.
			itsRun := guard.Origin{TaskID: 1, Module: Name, Label: "offer", Chat: "Supplier", Intent: first.Intent}
			if kept := use(t, j, itsRun, "notebook", `{"text":"Offers come from offers@example.com, numbered."}`); kept.IsError ||
				kept.Text() != "The notebook of offer is saved for the next run." {
				t.Fatalf("notebook = %q", kept.Text())
			}
			if line := j.TaskEnded(context.Background(), contract.TaskEnd{ID: 1, Module: Name, Label: "offer", Chat: "Supplier"}); line != "" {
				t.Errorf("a run that is not done = %q", line)
			}

			source.set("Offer 118 from the supplier")
			lookAt(t, j, host, "08:00", func() bool { return len(host.Tasks()) == 2 })
			if next := host.Tasks()[1].Goal; !strings.Contains(next, "\n\n# Notebook\nOffers come from offers@example.com, numbered.\n\n# What the check found\n## feed.latest\nOffer 118 from the supplier") {
				t.Errorf("the next run's goal =\n%s", next)
			}
			if inputs, _ := model.questions(); len(inputs) != 2 || inputs[1]["notebook"] != "Offers come from offers@example.com, numbered." {
				t.Errorf("the judgement was shown %v", inputs)
			}
			if protected {
				if data, _ := os.ReadFile(filepath.Join(host.EtcDir(), "offer.yaml")); string(data) != owners {
					t.Errorf("the owner's file changed: %q", data)
				}
			}
			if overview := use(t, j, askedForTheOffer, "list", `{}`).Text(); !strings.Contains(overview, "notes: Offers come from offers@example.com, numbered.") {
				t.Errorf("list does not show the notes:\n%s", overview)
			}
		})
	}
}

// The owner's watch, a file root installed, runs by the same rules as
// Claw's own: its check reads as a run of the job, judged against its
// prompt as its runs are, and what it finds is
// told the same way. Only who may change it differs: the agent cannot
// change or delete it, nor can a check's verdict or a run end it; the
// agent switches it off and on when the owner asks.
func TestTheOwnersWatchRunsByTheSameRulesButOnlyTheOwnerChangesIt(t *testing.T) {
	model := &fastModel{verdict: func(map[string]any) string {
		return verdictOf(true, false, true, false, "The offer arrived.", "the end condition is met")
	}}
	j, host, source := openWatching(t, model)
	owners := "name: offer\nschedule: \"*/15 * * * *\"\nchat: Supplier\nmode: read\nprompt: Look for the supplier's offer in the feed.\n" +
		"until: the offer has arrived\ncheck:\n  - tool: feed.latest\n"
	ownerWrites(t, host, "offer", owners)
	use(t, j, askedForTheOffer, "list", `{}`) // the module first sees it now

	lookAt(t, j, host, "07:45", func() bool { return len(host.Posts()) == 1 })
	// Its check is judged against its prompt, the owner's words, as its
	// runs are.
	_, origins := source.called()
	if origin := origins[0]; !origin.ReadOnly || origin.Module != Name || origin.Label != "offer" ||
		strings.Join(origin.Intent, "|") != "Look for the supplier's offer in the feed." {
		t.Errorf("the owner's check ran as %+v, want it judged against the job's prompt", origin)
	}
	if post := host.Posts()[0]; post.Text != "The offer arrived." || post.Chat != "Supplier" {
		t.Errorf("post = %+v, want it told without ending the owner's watch", post)
	}
	if line := j.TaskEnded(context.Background(), contract.TaskEnd{ID: 1, Module: Name, Label: "offer", Done: true}); line != "" {
		t.Errorf("a run that is done ended the owner's watch: %q", line)
	}
	if overview := use(t, j, askedForTheOffer, "list", `{}`).Text(); !strings.Contains(overview, "watch offer (*/15 * * * *, next Tue 1 Dec 08:00, in Supplier, protected: the owner's)") {
		t.Errorf("list =\n%s", overview)
	}

	agent := guard.Origin{Chat: "villa", Intent: []string{"the supplier watch is too noisy, change it"}}
	for _, attempt := range []struct{ action, args string }{
		{"save", `{"name":"offer","schedule":"0 9 * * *"}`},
		{"save", `{"name":"offer","check":[{"tool":"feed.other"}]}`},
		{"delete", `{"name":"offer"}`},
	} {
		if result := use(t, j, agent, attempt.action, attempt.args); !result.IsError ||
			result.Text() != "offer is protected: only the owner can change or delete it, on the host; jobs.switch switches it off or on" {
			t.Errorf("%s %s = %q", attempt.action, attempt.args, result.Text())
		}
	}

	off := use(t, j, guard.Origin{Intent: []string{"stop the supplier watch for now"}}, "switch", `{"name":"offer","on":false}`)
	if off.IsError || off.Text() != "Switched off watch offer: it does not run until it is switched on again." {
		t.Fatalf("switch off = %q", off.Text())
	}
	// A chore due at the same time, looked at after the watch, shows the
	// scheduler went by it.
	use(t, j, askedForTheOffer, "save", `{"name":"witness","schedule":"0 8 * * *","prompt":"Say the time."}`)
	lookAt(t, j, host, "08:00", func() bool { return len(host.Tasks()) == 1 })
	if calls, _ := source.called(); len(calls) != 1 {
		t.Errorf("a switched-off watch was checked: %d calls", len(calls))
	}
	if started := use(t, j, agent, "run", `{"name":"offer"}`); started.IsError || !strings.Contains(started.Text(), "It stays switched off.") {
		t.Errorf("run of a switched-off watch = %q", started.Text())
	}
	if data, _ := os.ReadFile(filepath.Join(host.EtcDir(), "offer.yaml")); string(data) != owners {
		t.Errorf("the owner's file changed: %q", data)
	}
}

// claw doctor hears how many jobs run, and every job file that cannot be
// read, which is never run.
func TestDoctorCountsTheJobsThatRunAndNamesABrokenFile(t *testing.T) {
	j, host, _ := openWatching(t, &fastModel{})
	use(t, j, askedForTheOffer, "save", `{"name":"digest","schedule":"30 20 * * *","prompt":"Summarise the day."}`)
	use(t, j, askedForTheOffer, "save", `{"name":"backup-check","schedule":"0 6 * * *","prompt":"Look at the backups."}`)
	use(t, j, guard.Origin{Intent: []string{"pause the backup check"}}, "switch", `{"name":"backup-check","on":false}`)
	ownerWrites(t, host, "inbox", "name: inbox\nschedule: [\n")

	health := j.Health(context.Background())
	if len(health) < 2 || health[0] != "ok    jobs: 1 scheduled" {
		t.Errorf("health = %q", health)
	}
	joined := strings.Join(health, "\n")
	if !strings.Contains(joined, "FAIL  job file "+filepath.Join(host.EtcDir(), "inbox.yaml")) {
		t.Errorf("health does not name the broken file:\n%s", joined)
	}
	if overview := use(t, j, askedForTheOffer, "list", `{}`).Text(); !strings.Contains(overview, "Broken job file: "+filepath.Join(host.EtcDir(), "inbox.yaml")) {
		t.Errorf("list does not name the broken file:\n%s", overview)
	}
}

// The owner starts a job from chat; while that run goes, another is
// refused, and once its end is heard, the job runs again. Each run is
// recorded as started by hand, with the task it started.
func TestTheOwnerStartsAJobFromChatAgainOnceItsRunEnded(t *testing.T) {
	j, host, _ := openWatching(t, &fastModel{})
	use(t, j, askedForTheOffer, "save", `{"name":"digest","schedule":"30 20 * * *","chat":"Digest","prompt":"Summarise the day."}`)
	command := j.Commands()[0]
	request := contract.CommandRequest{Argument: "run digest", CommandText: func(name string) string { return "/" + name }}

	if answer, err := command.Run(context.Background(), request); err != nil || answer != "Started a run of digest now; it reports in the chat Digest. Its schedule is unchanged." {
		t.Fatalf("/jobs run digest = %q, %v", answer, err)
	}
	if answer, _ := command.Run(context.Background(), request); answer != "digest is already running: its run started at Tue 1 Dec 07:30 and has not finished" {
		t.Errorf("a second /jobs run digest = %q", answer)
	}
	j.TaskEnded(context.Background(), contract.TaskEnd{ID: 1, Module: Name, Label: "digest", Chat: "Digest", PostedIn: "Digest"})
	host.Clock = host.Clock.Add(time.Minute)
	if answer, _ := command.Run(context.Background(), request); !strings.HasPrefix(answer, "Started a run of digest now") {
		t.Errorf("after its end, /jobs run digest = %q", answer)
	}
	tasks := host.Tasks()
	if len(tasks) != 2 || tasks[0].Goal != "Summarise the day.\n\n# Notebook\n(empty)" || tasks[1].Chat != "Digest" ||
		strings.Join(tasks[1].Intent, "|") != "Summarise the day." {
		t.Errorf("tasks = %+v", tasks)
	}
	runs := use(t, j, askedForTheOffer, "runs", `{"name":"digest"}`).Text()
	for _, line := range []string{"#2 Tue 1 Dec 07:31: started a task, task #2: started by hand", "#1 Tue 1 Dec 07:30: started a task, task #1: started by hand"} {
		if !strings.Contains(runs, line) {
			t.Errorf("runs lacks %q:\n%s", line, runs)
		}
	}
}
