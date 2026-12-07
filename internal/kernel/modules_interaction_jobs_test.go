package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/secrets"
	"blockclaw/internal/store"
)

// Interaction tests of the jobs, reminders and system modules inside a
// whole kernel: the owner writes and presses in chat, the scripted model
// plays Claw, and the module's tool, commands, thread and events do the
// rest. Each test checks what the owner sees and what the agent receives.

// ownerMessages returns the owner's words the classifier was shown with
// its last question about a tool.
func (w *world) ownerMessages(tool string) []string {
	w.t.Helper()
	question := w.question(tool)
	start := strings.Index(question, "\nThe owner's words are in ")
	if start < 0 {
		w.t.Fatalf("the classifier was never asked about %s", tool)
	}
	owner, _, ok := readClassifier(question[start+1:])
	if !ok {
		w.t.Fatalf("the classifier's question about %s is not its JSON", tool)
	}
	return owner.texts()
}

// feedAbility is an ability with one tool that only reads: what a
// watch's check calls.
type feedAbility struct {
	mu   sync.Mutex
	text string
}

func (f *feedAbility) Name() string        { return "feed" }
func (f *feedAbility) Description() string { return "Read the supplier's feed" }
func (f *feedAbility) Tools() []contract.Tool {
	return []contract.Tool{{Name: "latest", Description: "The newest entries of the feed", Effect: guard.Read,
		Schema: json.RawMessage(`{"type":"object","properties":{}}`)}}
}
func (f *feedAbility) Call(context.Context, string, json.RawMessage) (contract.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return contract.TextResult(f.text), nil
}

// The owner asks for a watch in their own words; Claw saves it, the owner
// sees it in /jobs and starts a run from chat. The run starts in the
// job's chat with the job's data under its headings, keeps its notebook,
// cannot change its own check, is judged against the owner's words that
// asked for the watch (never the job's prompt or the command), and its
// done ends the watch, which the owner is told in the job's chat.
func TestTheOwnerAsksForAWatchRunsItFromChatAndItsAnswerEndsIt(t *testing.T) {
	w := newWorld(t)
	const asked = "tell me when the supplier's offer arrives"
	var saved, kept, refused, opening string
	w.brain.agent = func(request provider.Request) provider.Response {
		switch {
		case strings.Contains(goal(request), asked):
			if turns(request) == 0 {
				return tool("jobs", `{"action":"save","arguments":{"name":"supplier-offer","schedule":"0 9 * * *","chat":"Supplier",
					"prompt":"Look for the supplier's offer.","until":"the offer has arrived"}}`)
			}
			saved = lastText(request)
			return text("I'll watch for it.")
		case strings.HasPrefix(goal(request), "# Started by jobs: supplier-offer"):
			switch turns(request) {
			case 0:
				opening = goal(request)
				return tool("jobs", `{"action":"notebook","arguments":{"text":"Offers come by mail from offers@example.com."}}`)
			case 2:
				kept = lastText(request)
				return tool("jobs", `{"action":"save","arguments":{"name":"supplier-offer","check":[{"tool":"feed.latest"}]}}`)
			case 4:
				refused = lastText(request)
				return tool("report", `{"kind":"result","text":"The supplier's offer arrived: 412 EUR.","done":true}`)
			}
		}
		return text("ok")
	}

	w.say("villa", "m1", asked)
	w.expect("I'll watch for it.")
	if !strings.HasPrefix(saved, "Watching: watch supplier-offer (0 9 * * *, next ") || !strings.Contains(saved, "in Supplier): Look for the supplier's offer. — until the offer has arrived") {
		t.Errorf("the agent was told %q", saved)
	}
	if words := w.ownerMessages("jobs.save"); len(words) != 1 || words[0] != asked {
		t.Errorf("the save was judged against %q", words)
	}
	w.finished(1)

	w.say("villa", "m2", "/jobs")
	listed, _ := w.expect("**Watching**")
	if !strings.Contains(listed.Text, "- watch supplier-offer (0 9 * * *, next ") || !strings.HasSuffix(listed.Text, "\n\n/jobs run <name> starts a job now.") {
		t.Errorf("/jobs = %q", listed.Text)
	}

	w.say("villa", "m3", "/jobs run supplier-offer")
	started, _ := w.expect("Started a run of supplier-offer now")
	if started.Text != "Started a run of supplier-offer now; it reports in the chat Supplier. Its schedule is unchanged." || started.Chat != "villa" {
		t.Errorf("/jobs run = %+v", started)
	}
	report, _ := w.expect("The supplier's offer arrived: 412 EUR.")
	if report.Chat != "chat-Supplier" || !strings.Contains(report.Text, "This watch has ended.") {
		t.Errorf("the run's report = %+v", report)
	}
	if want := "# Started by jobs: supplier-offer\nLook for the supplier's offer.\n\n# Watch ends when\nthe offer has arrived\n\n# Notebook\n(empty)"; opening != want {
		t.Errorf("the run started with\n%s\nwant\n%s", opening, want)
	}
	if kept != "The notebook of supplier-offer is saved for the next run." {
		t.Errorf("notebook answered %q", kept)
	}
	if !strings.Contains(refused, "a run never changes its own job's check, so nothing was saved") {
		t.Errorf("the run changing its own check was answered %q", refused)
	}
	if words := w.ownerMessages("jobs.save"); len(words) != 1 || words[0] != asked {
		t.Errorf("the run's action was judged against %q, want only the owner's words that asked for the watch", words)
	}

	w.say("villa", "m4", "/jobs")
	w.expect("There are no scheduled jobs.")
}

// A job limited to reading runs with read-class tools only, whoever
// asked: a change is refused by its mode, never by the classifier, while
// its notebook, which only the job's runs keep, is still written and
// reaches the next run. A run with nothing to report posts nothing.
func TestAReadOnlyJobsRunOnlyReadsAndItsNotebookReachesTheNextRun(t *testing.T) {
	w := newWorld(t)
	w.say("villa", "m1", "hello")
	w.expect("ok")
	w.finished(1)
	w.use("jobs.save", `{"name":"permit-reply","schedule":"0 9 * * *","chat":"Inbox","mode":"read",
		"prompt":"Look for the permit office's reply.","until":"the permit office replied"}`)

	var openings, results []string
	var mu sync.Mutex
	w.brain.agent = func(request provider.Request) provider.Response {
		if !strings.HasPrefix(goal(request), "# Started by jobs: permit-reply") {
			return text("ok")
		}
		mu.Lock()
		defer mu.Unlock()
		switch turns(request) {
		case 0:
			openings = append(openings, goal(request))
			return tool("reminders", `{"action":"add","arguments":{"text":"Call the permit office","why":"no reply yet","at":"2099-01-01 09:00"}}`)
		case 2:
			results = append(results, lastText(request))
			return tool("jobs", `{"action":"notebook","arguments":{"text":"The permit office writes from permits@example.org."}}`)
		case 4:
			results = append(results, lastText(request))
		}
		return tool("report", `{"kind":"nothing","text":""}`)
	}

	w.say("villa", "m2", "/jobs run permit-reply")
	w.expect("Started a run of permit-reply now; it reports in the chat Inbox.")
	w.finished(2)
	w.say("villa", "m3", "/jobs run permit-reply")
	eventually(t, "the second run", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(openings) == 2
	})
	w.finished(3)

	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(results[0], "this task may only read: it is limited to read-class tools") ||
		results[1] != "The notebook of permit-reply is saved for the next run." {
		t.Errorf("the run was answered %q", results)
	}
	if !strings.HasSuffix(openings[1], "\n\n# Notebook\nThe permit office writes from permits@example.org.") {
		t.Errorf("the second run started with\n%s", openings[1])
	}
	calls, _ := w.kernel.audit.Calls(store.CallFilter{Tool: "reminders.add"})
	if len(calls) != 2 || calls[0].Verdict != store.VerdictBlock || calls[0].DecidedBy != store.DecidedByMode {
		t.Errorf("audit = %+v, want each add refused by the job's mode", calls)
	}
	if w.question("reminders.add") != "" {
		t.Error("the classifier judged an action the job's mode refuses")
	}
	if listed := w.use("reminders.list", `{"days":366}`); !strings.Contains(listed, "No reminders") {
		t.Errorf("a read-only run set a reminder: %s", listed)
	}
	for _, out := range w.channel.Sent() {
		if out.Chat == "chat-Inbox" {
			t.Errorf("a run with nothing to report posted %q", out.Text)
		}
	}
	if runs := w.use("jobs.runs", `{"name":"permit-reply"}`); strings.Count(runs, "started by hand") != 2 {
		t.Errorf("runs = %q", runs)
	}
}

// A job root installed is the owner's: /jobs marks it protected, its run
// is judged against its own prompt, which counts as the owner's words,
// and the agent cannot change it. When the owner asks, Claw switches it
// off, and a run from chat is then refused.
func TestTheOwnersJobRunsOnItsOwnWordsAndClawOnlySwitchesIt(t *testing.T) {
	w := newWorld(t)
	poster := &pageAndPoster{}
	if err := w.kernel.abilities.Register(poster); err != nil {
		t.Fatal(err)
	}
	const prompt = "Write the weekly site report and mail it to ana@example.org."
	file := filepath.Join(w.layout.ModuleEtc("jobs"), "site-report.yaml")
	owners := "name: site-report\nschedule: \"0 7 * * 1\"\nchat: Site\nprompt: " + prompt + "\n"
	if err := os.WriteFile(file, []byte(owners), 0o644); err != nil {
		t.Fatal(err)
	}

	var changed string
	w.brain.agent = func(request provider.Request) provider.Response {
		switch {
		case strings.HasPrefix(goal(request), "# Started by jobs: site-report"):
			switch turns(request) {
			case 0:
				return tool("net", `{"action":"send_mail","arguments":{"to":"ana@example.org"}}`)
			case 2:
				return tool("jobs", `{"action":"save","arguments":{"name":"site-report","schedule":"0 7 * * 5"}}`)
			case 4:
				changed = lastText(request)
				return tool("report", `{"kind":"result","text":"The site report went to Ana."}`)
			}
		case strings.Contains(goal(request), "switch off the site report"):
			if turns(request) == 0 {
				return tool("jobs", `{"action":"switch","arguments":{"name":"site-report","on":false}}`)
			}
			return text("Switched it off.")
		}
		return text("ok")
	}

	w.say("villa", "m1", "/jobs")
	listed, _ := w.expect("**Scheduled**")
	if !strings.Contains(listed.Text, "- job site-report (0 7 * * 1, next ") || !strings.Contains(listed.Text, ", in Site, protected: the owner's): "+prompt) {
		t.Errorf("/jobs = %q", listed.Text)
	}
	w.say("villa", "m2", "/jobs run site-report")
	report, _ := w.expect("The site report went to Ana.")
	if report.Chat != "chat-Site" {
		t.Errorf("the run reported in %q", report.Chat)
	}
	if words := w.ownerMessages("net.send_mail"); len(words) != 1 || words[0] != prompt {
		t.Errorf("the owner's job was judged against %q, want its prompt", words)
	}
	if len(poster.sent) != 1 {
		t.Errorf("mails sent = %v", poster.sent)
	}
	if changed != "site-report is protected: only the owner can change or delete it, on the host; jobs.switch switches it off or on" {
		t.Errorf("the run changing the owner's job was answered %q", changed)
	}
	w.finished(1)

	w.say("villa", "m3", "switch off the site report job for now")
	w.expect("Switched it off.")
	w.finished(2)
	w.say("villa", "m4", "/jobs run site-report")
	// Switched off, it still runs once when the owner asks, and stays off.
	started, _ := w.expect("It stays switched off.")
	if started.Chat != "villa" || !strings.HasPrefix(started.Text, "Started a run of site-report now") {
		t.Errorf("the answer = %+v", started)
	}
	if data, _ := os.ReadFile(file); string(data) != owners {
		t.Errorf("the owner's file changed: %q", data)
	}
	if tasks, _ := w.kernel.core.TasksSince(time.Time{}, 10); len(tasks) != 3 {
		t.Errorf("%d tasks, want the run, the owner's request and the run by hand", len(tasks))
	}
}

// When Claw goes idle, the watches scheduled for a quiet hour run their
// checks through the kernel's guard, and the fast model judges each
// change: one whose answer is found is told in its chat, buzzing, with a
// reply to look into it, and ends; one the judgement cannot settle starts
// a full run that is shown what the check found, and is recorded so.
func TestWatchesCheckedWhenIdleAreToldOrHandedToARun(t *testing.T) {
	saved := idleCheckEvery
	idleCheckEvery = time.Millisecond
	t.Cleanup(func() { idleCheckEvery = saved })
	var now atomic.Int64
	now.Store(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC).UnixNano())
	w := newWorldPrepared(t, testConfig, nil, func(k *Kernel) {
		k.clock = func() time.Time { return time.Unix(0, now.Load()) }
	})
	feed := &feedAbility{text: "Offer 118 from the supplier: 412 EUR. Oak: 31 EUR per board."}
	if err := w.kernel.abilities.Register(feed); err != nil {
		t.Fatal(err)
	}
	w.say("villa", "m1", "hello")
	w.expect("ok")
	w.finished(1)
	for _, save := range []string{
		`{"name":"supplier-offer","schedule":"idle 1h","chat":"Supplier","prompt":"Look for the supplier's offer.","until":"the offer has arrived","check":[{"tool":"feed.latest"}]}`,
		`{"name":"oak-price","schedule":"idle 1h","chat":"Prices","prompt":"Look for the oak price.","check":[{"tool":"feed.latest"}]}`,
	} {
		if answer := w.use("jobs.save", save); !strings.HasPrefix(answer, "Watching: ") {
			t.Fatalf("save = %q", answer)
		}
	}

	var judged []map[string]any
	var mu sync.Mutex
	w.brain.watch = func(input string) string {
		var shown map[string]any
		json.Unmarshal([]byte(input), &shown)
		mu.Lock()
		judged = append(judged, shown)
		mu.Unlock()
		if strings.Contains(input, "supplier's offer") {
			return `{"relevant":true,"urgent":true,"done":true,"needs_run":false,"summary":"The supplier's offer arrived: 412 EUR.","reason":"the offer is in the feed"}`
		}
		return `{"relevant":false,"urgent":false,"done":false,"needs_run":true,"summary":"","reason":"the price needs a closer look"}`
	}
	var runOpening string
	w.brain.agent = func(request provider.Request) provider.Response {
		if strings.HasPrefix(goal(request), "# Started by jobs: oak-price") {
			mu.Lock()
			runOpening = goal(request)
			mu.Unlock()
			return tool("report", `{"kind":"nothing","text":""}`)
		}
		return text("ok")
	}

	now.Add(int64(46 * time.Minute))
	told, _ := w.expect("The supplier's offer arrived: 412 EUR.")
	if told.Chat != "chat-Supplier" || told.Silent || !strings.HasSuffix(told.Text, "\n\nThis watch has ended.") ||
		len(told.Replies) != 1 || told.Replies[0].Label != "Look into it" {
		t.Errorf("the owner was told %+v", told)
	}
	eventually(t, "the oak price's run", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return runOpening != ""
	})
	w.finished(2)

	mu.Lock()
	if want := "# Started by jobs: oak-price\nLook for the oak price.\n\n# Notebook\n(empty)\n\n# What the check found\n## feed.latest\n" + feed.text; runOpening != want {
		t.Errorf("the run started with\n%s\nwant\n%s", runOpening, want)
	}
	if len(judged) != 2 {
		t.Errorf("the judgement was asked %d times, want once per watch", len(judged))
	}
	for _, shown := range judged {
		if shown["previous_output"] != "" || shown["current_output"] != "## feed.latest\n"+feed.text {
			t.Errorf("the judgement was shown %v", shown)
		}
	}
	mu.Unlock()

	if listed := w.use("jobs.list", `{}`); strings.Contains(listed, "supplier-offer") || !strings.Contains(listed, "watch oak-price (idle 1h, in Prices)") {
		t.Errorf("list = %q", listed)
	}
	if runs := w.use("jobs.runs", `{"name":"oak-price"}`); !strings.Contains(runs, "started a task, task #2: the check's output changed, and the judge asked for a full run: the price needs a closer look") {
		t.Errorf("runs = %q", runs)
	}
	checks, _ := w.kernel.audit.Calls(store.CallFilter{Tool: "feed.latest"})
	if len(checks) != 2 {
		t.Errorf("%d check calls in the audit log, want 2", len(checks))
	}
	for _, call := range checks {
		if call.Verdict != store.VerdictAllow || call.DecidedBy != store.DecidedByClass {
			t.Errorf("a check call was %s by %s", call.Verdict, call.DecidedBy)
		}
	}
	for _, out := range w.channel.Sent() {
		if out.Chat == "chat-Prices" {
			t.Errorf("a run with nothing to report posted %q", out.Text)
		}
	}
}

// A reminder the agent sets without a chat is said in Reminders: every
// task meanwhile sees it coming, it buzzes when due with its replies, and
// pressing "Snooze 1 hour" is the owner's reply, which the quick pass
// acts on with one call.
func TestAReminderTheAgentSetsIsSaidInRemindersAndItsSnoozeReplyWorks(t *testing.T) {
	w := newWorld(t)
	at := time.Now().Add(48 * time.Hour).Format("2006-01-02 15:04")
	var set, context string
	w.brain.agent = func(request provider.Request) provider.Response {
		switch {
		case strings.Contains(goal(request), "remind me to call the bank"):
			if turns(request) == 0 {
				return tool("reminders", `{"action":"add","arguments":{"text":"Call the bank","why":"the transfer limit ends then","at":"`+at+`"}}`)
			}
			set = lastText(request)
			return text("I'll remind you.")
		case strings.Contains(goal(request), "what is coming up"):
			context = request.Messages[0].Text()
			return text("The bank call.")
		}
		return text("ok")
	}
	w.say("villa", "m1", "remind me to call the bank in two days")
	w.expect("I'll remind you.")
	if !strings.HasPrefix(set, "Reminder set: #1 ") || !strings.HasSuffix(set, ": Call the bank — the transfer limit ends then") {
		t.Errorf("the agent was told %q", set)
	}
	w.finished(1)
	w.say("office", "m2", "what is coming up?")
	w.expect("The bank call.")
	if !strings.Contains(context, "# Reminders (now ") || !strings.Contains(context, "- #1 ") || !strings.Contains(context, ": Call the bank — the transfer limit ends then") {
		t.Errorf("a task in another chat does not see the reminder coming:\n%s", context)
	}

	w.use("reminders.snooze", `{"id":1,"until":"2026-01-01 09:00"}`)
	w.kick("reminders")
	said, saidRef := w.expect("⏰ **Call the bank**")
	if said.Chat != "chat-Reminders" || said.Silent || !strings.HasPrefix(said.Text, "⏰ **Call the bank**\nthe transfer limit ends then\n") {
		t.Errorf("said = %+v", said)
	}
	if labels := []string{said.Replies[0].Label, said.Replies[1].Label, said.Replies[2].Label}; strings.Join(labels, " · ") != "Done · Snooze 1 hour · Tomorrow" {
		t.Errorf("replies = %v", labels)
	}

	w.brain.quick = func(request provider.Request) provider.Response {
		if len(request.Messages) == 1 {
			return toolUses("call", `{"tool":"reminders.snooze","args":{"id":1,"minutes":60}}`)
		}
		return toolUses("done", `{"answer":"Snoozed for an hour."}`)
	}
	w.press(said.Chat, saidRef, said, "Snooze 1 hour")
	answer, _ := w.expect("Snoozed for an hour.")
	if !strings.Contains(answer.Text, "Snoozed: #1 ") || answer.Chat != "chat-Reminders" {
		t.Errorf("the answer = %+v", answer)
	}
	// The quick pass went over the owner's two messages before the press.
	if input := w.quickInput(3); input["message"] != "Suggested replies: Done · Snooze 1 hour · Tomorrow\nThe owner wrote: Snooze 1 hour" ||
		!strings.HasPrefix(input["replying_to"].(string), "⏰ **Call the bank**") {
		t.Errorf("the quick pass was shown %v", input)
	}
	if listed := w.use("reminders.list", `{}`); !strings.Contains(listed, "Call the bank") || strings.Contains(listed, "said, not marked done") {
		t.Errorf("after the snooze, list = %q", listed)
	}
	if opened := w.channel.Opened(); len(opened) != 1 || opened[0] != "Reminders" {
		t.Errorf("chats opened = %v", opened)
	}
}

// /reminders shows the owner what is set, without a model; the owner's
// settings file changes the snooze a reminder offers.
func TestTheOwnerListsRemindersAndTheirSettingsChangeTheSnoozeOffered(t *testing.T) {
	w := newWorld(t)
	settings := w.layout.ModuleSettings("reminders")
	os.MkdirAll(filepath.Dir(settings), 0o755)
	if err := os.WriteFile(settings, []byte("later: 30m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	said, _ := w.sayReminder("Call the supplier")
	if labels := []string{said.Replies[0].Label, said.Replies[1].Label, said.Replies[2].Label}; strings.Join(labels, " · ") != "Done · Snooze 30 minutes · Tomorrow" {
		t.Errorf("replies = %v", labels)
	}
	at := time.Now().Add(72 * time.Hour).Format("2006-01-02 15:04")
	w.use("reminders.add", `{"text":"Pay the rent","why":"it is due on the 20th","at":"`+at+`"}`)

	w.say("villa", "m1", "/reminders")
	listed, _ := w.expect("**Reminders**, the next 30 days:")
	for _, want := range []string{"Call the supplier — the owner asked — said, not marked done", ": Pay the rent — it is due on the 20th"} {
		if !strings.Contains(listed.Text, want) {
			t.Errorf("/reminders lacks %q:\n%s", want, listed.Text)
		}
	}
	if w.brain.asks() != 0 {
		t.Error("/reminders reached the model")
	}
}

// The owner names an earlier task by its number; the agent reads it back
// whole with the system module, and lists the recent tasks, without the
// classifier, since both only read.
func TestTheAgentReadsBackATaskTheOwnerNames(t *testing.T) {
	w := newWorld(t)
	var read, listed string
	w.brain.agent = func(request provider.Request) provider.Response {
		if !strings.Contains(goal(request), "what did #1 do") {
			return text("Drew the ground floor; saved out/plan.pdf.")
		}
		switch turns(request) {
		case 0:
			return tool("system", `{"action":"task","arguments":{"task":1}}`)
		case 2:
			read = lastText(request)
			return tool("system", `{"action":"tasks","arguments":{}}`)
		}
		listed = lastText(request)
		return text("Task 1 drew the ground floor.")
	}
	w.say("villa", "m1", "draw the ground floor")
	w.expect("Drew the ground floor")
	w.finished(1)
	w.say("villa", "m2", "what did #1 do?")
	w.expect("Task 1 drew the ground floor.")

	for _, want := range []string{"# Task 1\ndone, in the chat villa", "# The owner's request\n- draw the ground floor\n",
		"# What it started with\ndraw the ground floor\n", "# The result\nDrew the ground floor; saved out/plan.pdf."} {
		if !strings.Contains(read, want) {
			t.Errorf("the task read back lacks %q:\n%s", want, read)
		}
	}
	if !strings.Contains(listed, "- #2 [running] chat in villa") || !strings.Contains(listed, "- #1 [done] chat in villa") ||
		!strings.Contains(listed, "draw the ground floor → ") || !strings.Contains(listed, "Drew the ground floor; saved out/plan.pdf.") {
		t.Errorf("tasks = %q", listed)
	}
	if w.question("system.task") != "" || w.question("system.tasks") != "" {
		t.Error("the classifier judged a read of the system module")
	}
}

// When a secret is missing, the agent asks for it through the system
// module: the request is filed for `claw secret setup`, the owner is told
// in their chat how to set it, and no value passes through the chat or
// the model. Asking is judged against the owner's words like any change.
func TestAMissingSecretIsRequestedAndTheOwnerToldHowToSetIt(t *testing.T) {
	w := newWorld(t)
	if err := os.MkdirAll(w.layout.SecretRequests(), 0o700); err != nil {
		t.Fatal(err)
	}
	const asked = "read the permit portal for me"
	var answered string
	w.brain.agent = func(request provider.Request) provider.Response {
		if turns(request) == 0 {
			return tool("system", `{"action":"request_secret","arguments":{"name":"login_portal","why":"to sign in to the permit portal",`+
				`"target":"tool:net.read_page at:portal.example.com","login":true}}`)
		}
		answered = lastText(request)
		return text("I asked you for the portal's login.")
	}
	w.say("villa", "m1", asked)
	notice, _ := w.expect("I need a secret named **login_portal**")
	if notice.Text != "I need a secret named **login_portal**: to sign in to the permit portal\nSet it on the host with `sudo claw secret setup`." ||
		notice.Chat != "villa" || notice.Silent {
		t.Errorf("the owner was told %+v", notice)
	}
	w.expect("I asked you for the portal's login.")
	if answered != "The owner was asked to set login_portal on the host with `sudo claw secret setup`. It becomes available after they do and the service restarts." {
		t.Errorf("the agent was told %q", answered)
	}
	if words := w.ownerMessages("system.request_secret"); len(words) != 1 || words[0] != asked {
		t.Errorf("the request was judged against %q", words)
	}
	pending, problems := secrets.Requests(w.layout.SecretRequests())
	if len(problems) != 0 || len(pending) != 1 || pending[0].Name != "login_portal" || pending[0].Kind != secrets.KindLogin ||
		pending[0].Targets[0].String() != "tool:net.read_page at:portal.example.com" {
		t.Errorf("requests filed = %+v, %v", pending, problems)
	}
}

// The agent opens a named chat when the owner asks, and a report naming
// it lands there; on a channel that cannot open chats, the agent is told
// so, and the report goes to the home chat under the chat's name.
func TestTheAgentOpensANamedChatAndItsReportLandsThere(t *testing.T) {
	for _, canOpen := range []bool{true, false} {
		name := map[bool]string{true: "a channel that opens chats", false: "a channel that cannot"}[canOpen]
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			if !canOpen {
				w.channel.FailOpen = errors.New("this channel has no topics")
			}
			var opened string
			w.brain.agent = func(request provider.Request) provider.Response {
				if turns(request) == 0 {
					return tool("system", `{"action":"open_chat","arguments":{"name":"Projects"}}`)
				}
				opened = lastText(request)
				return tool("report", `{"kind":"result","text":"The Projects chat is ready.","chat":"Projects"}`)
			}
			w.say("villa", "m1", "open a chat for my projects")
			result, _ := w.expect("The Projects chat is ready.")
			if canOpen {
				if opened != `The chat "Projects" is open. Posts that name it go there.` || result.Chat != "chat-Projects" {
					t.Errorf("the agent was told %q; the report went to %q", opened, result.Chat)
				}
				return
			}
			if !strings.HasPrefix(opened, `The owner's channel cannot open chats, so there is no chat "Projects".`) ||
				result.Chat != "villa" || !strings.HasPrefix(result.Text, "**Projects**\n") {
				t.Errorf("the agent was told %q; the report = %+v", opened, result)
			}
		})
	}
}

// The agent reads the spend, the health and the abilities through the
// system module as the owner's commands show them, and the owner's
// settings file sets how many tasks it lists.
func TestTheAgentReadsSpendHealthAndAbilitiesAndTheSettingsLimitTheList(t *testing.T) {
	w := newWorld(t)
	if err := w.kernel.abilities.Register(&feedAbility{}); err != nil {
		t.Fatal(err)
	}
	if spend := w.use("system.spend", `{}`); !strings.HasPrefix(spend, "**Budget for ") {
		t.Errorf("spend = %q", spend)
	}
	if health := w.use("system.health", `{}`); !strings.Contains(health, "the host looks fine") || !strings.Contains(health, "chat channel telegram is running") {
		t.Errorf("health = %q", health)
	}
	if abilities := w.use("system.abilities", `{}`); !strings.Contains(abilities, "feed") {
		t.Errorf("abilities = %q", abilities)
	}

	w.say("villa", "m1", "draw the ground floor")
	w.expect("ok")
	w.finished(1)
	w.say("villa", "m2", "draw the roof")
	eventually(t, "the second task", func() bool { return len(w.channel.Sent()) >= 4 })
	w.finished(2)
	settings := w.layout.ModuleSettings("system")
	os.MkdirAll(filepath.Dir(settings), 0o755)
	if err := os.WriteFile(settings, []byte("default: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if listed := w.use("system.tasks", `{}`); strings.Count(listed, "- #") != 1 || !strings.HasPrefix(listed, "- #2 ") {
		t.Errorf("tasks with default 1 = %q", listed)
	}
}

// With the system module switched off, no task is offered its tool.
func TestTheSystemModuleSwitchedOffIsNoTool(t *testing.T) {
	w := newWorldWith(t, testConfig+"features:\n  system: false\n")
	var offered []string
	w.brain.agent = func(request provider.Request) provider.Response {
		for _, tool := range request.Tools {
			offered = append(offered, tool.Name)
		}
		return text("Nothing to read.")
	}
	w.say("villa", "m1", "what did you do today?")
	w.expect("Nothing to read.")
	if strings.Contains(strings.Join(offered, ","), "system") || !strings.Contains(strings.Join(offered, ","), "jobs") {
		t.Errorf("tools offered = %v", offered)
	}
}
