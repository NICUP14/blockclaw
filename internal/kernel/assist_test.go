package kernel

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// press plays the owner pressing a suggested reply under a message.
func (w *world) press(name string, ref chat.Ref, out chat.Out, label string) {
	w.t.Helper()
	for _, reply := range out.Replies {
		if reply.Label == label {
			w.channel.Emit(chat.Event{Kind: chat.EventAction, Chat: name, ChatName: name, Ref: ref, ActionID: reply.ID, Time: time.Now()})
			return
		}
	}
	w.t.Fatalf("no reply %q under %q", label, out.Text)
}

// toolUses is a model turn calling several tools.
func toolUses(pairs ...string) provider.Response {
	var blocks []provider.Block
	for i := 0; i+1 < len(pairs); i += 2 {
		blocks = append(blocks, provider.Block{Type: provider.BlockToolUse, ToolID: pairs[i] + "-" + string(rune('a'+i)), ToolName: pairs[i], Input: json.RawMessage(pairs[i+1])})
	}
	return provider.Response{Blocks: blocks, Stop: provider.StopToolUse}
}

func TestAMessageThatNeedsNoTaskIsAnsweredByTheFastModelWithUndo(t *testing.T) {
	w := newWorld(t)
	w.brain.quick = func(request provider.Request) provider.Response {
		if len(request.Messages) == 1 {
			return toolUses(
				"call", `{"tool":"memory.save","args":{"text":"Ana is the site engineer at the villa","kind":"person"}}`,
				"call", `{"tool":"reminders.add","args":{"text":"Call Ana","why":"the owner asked","at":"2099-12-04 09:00"}}`)
		}
		return toolUses("done", `{"answer":"I'll remind you to call Ana."}`)
	}
	w.say("villa", "m1", "remind me on Friday to call Ana, she's the site engineer")

	answer, answerRef := w.expect("I'll remind you to call Ana.")
	for _, want := range []string{"Remembered in unsorted (person): Ana is the site engineer at the villa", "Reminder set: #1"} {
		if !strings.Contains(answer.Text, want) {
			t.Errorf("the answer lacks %q:\n%s", want, answer.Text)
		}
	}
	if w.brain.asks() != 0 {
		t.Errorf("a full task ran for a message the fast model handled")
	}
	if found := w.use("memory.search", `{"query":"site engineer"}`); !strings.Contains(found, "Ana is the site engineer at the villa (person,") ||
		!strings.Contains(found, "the owner said") {
		t.Errorf("memory = %q, want the owner's own words", found)
	}

	// Undo takes both back, through the same allowlist and audit log.
	w.press("villa", answerRef, answer, "Undo")
	w.expect("Cancelled: #1")
	if found := w.use("memory.search", `{"query":"site engineer"}`); !strings.Contains(found, "nothing remembered matches") {
		t.Errorf("undo left memory: %q", found)
	}
	calls, _ := w.kernel.audit.Calls(store.CallFilter{Tool: "reminders.cancel"})
	if len(calls) != 1 || calls[0].Verdict != store.VerdictAllow {
		t.Errorf("the undo is not in the audit log: %+v", calls)
	}

	// It works once: typed again as a reply, there is nothing left to undo.
	w.reply("villa", string(answerRef), "/undo")
	w.expect("There is nothing to undo here")
}

func TestHandleAsTaskUndoesTheQuickAnswerAndStartsATask(t *testing.T) {
	w := newWorld(t)
	w.brain.quick = func(request provider.Request) provider.Response {
		if len(request.Messages) == 1 {
			return toolUses("call", `{"tool":"reminders.add","args":{"text":"Check the permit portal","why":"the owner asked","at":"2099-12-04 09:00"}}`)
		}
		return toolUses("done", `{"answer":"Reminder set for Friday."}`)
	}
	w.brain.agent = func(request provider.Request) provider.Response {
		return text("I looked at the portal: still pending.")
	}
	w.say("villa", "m1", "check the permit portal on friday")
	answer, answerRef := w.expect("Reminder set for Friday.")

	w.press("villa", answerRef, answer, "Handle as task")
	w.expect("I looked at the portal: still pending.")
	if listed := w.use("reminders.list", `{"days":366}`); strings.Contains(listed, "permit portal") {
		t.Errorf("the quick change was not undone: %s", listed)
	}
}

// The pass decides the role of the task it hands over: a simple request
// runs on the fast role, anything else on the default role.
func TestTheQuickPassStartsASimpleRequestOnTheFastRole(t *testing.T) {
	w := newWorld(t)
	w.brain.quick = func(request provider.Request) provider.Response {
		if strings.Contains(request.Messages[0].Text(), "rename") {
			return toolUses("done", `{"role":"fast"}`)
		}
		return toolUses("done", `{}`)
	}
	w.brain.agent = func(request provider.Request) provider.Response {
		if strings.Contains(request.Messages[0].Text(), "write a proposal") {
			return text("Written.")
		}
		return text("Renamed.")
	}
	w.say("villa", "m1", "rename offer.pdf to offer-ana.pdf")
	w.expect("Renamed.")
	w.finished(1)
	w.say("villa", "m2", "write a proposal for the villa's roof")
	w.expect("Written.")

	tasks, err := w.kernel.core.TasksSince(time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{}
	for _, task := range tasks {
		roles[task.Goal] = task.Role
	}
	if roles["rename offer.pdf to offer-ana.pdf"] != "fast" || roles["write a proposal for the villa's roof"] != "default" {
		t.Errorf("roles = %v", roles)
	}
}

func TestAMessageForATaskStartsWithWhatThePassPicked(t *testing.T) {
	w := newWorld(t)
	w.use("memory.save", `{"text":"The plot is 600 square metres","topic":"villa"}`)
	w.use("memory.save", `{"text":"Drawings are printed on A3 sheets","topic":"office"}`)
	w.brain.quick = func(request provider.Request) provider.Response {
		// The pass is shown the topics that match the message, numbered,
		// and picks the one that matters.
		var input struct {
			Recalled []contract.Recalled `json:"recalled"`
		}
		json.Unmarshal([]byte(request.Messages[0].Text()), &input)
		for _, group := range input.Recalled {
			for _, item := range group.Items {
				if number, topic, _ := strings.Cut(item, ": "); strings.HasPrefix(topic, "[villa]") {
					return toolUses("done", `{"recall":[`+number+`]}`)
				}
			}
		}
		t.Errorf("the pass was not shown the villa's topic: %s", request.Messages[0].Text())
		return toolUses("done", `{"recall":[]}`)
	}
	var opening string
	w.brain.agent = func(request provider.Request) provider.Response {
		opening = request.Messages[0].Text()
		return text("Drawn.")
	}
	w.say("villa", "m1", "draw the villa's site layout for the office")
	w.expect("Drawn.")
	if !strings.Contains(opening, "\n# From memory\n- [villa]") {
		t.Errorf("the picked topic is not under memory's own heading:\n%s", opening)
	}
	recalled := strings.Contains(opening, "The plot is 600 square metres")
	other := strings.Contains(opening, "Drawings are printed on A3 sheets")
	if recalled == other {
		t.Errorf("the task did not start with exactly the picked line:\n%s", opening)
	}
}

func TestAReplyToATaskIsStillNoted(t *testing.T) {
	w := newWorld(t)
	release := make(chan struct{})
	w.brain.agent = func(request provider.Request) provider.Response {
		<-release
		return text("Working on the offer.")
	}
	w.brain.quick = func(request provider.Request) provider.Response {
		if strings.Contains(request.Messages[0].Text(), `"can_answer": false`) && len(request.Messages) == 1 {
			return toolUses("call", `{"tool":"reminders.add","args":{"text":"Send the offer to Ana","why":"the owner asked","at":"2099-12-03 09:00"}}`)
		}
		return toolUses("done", `{}`)
	}
	w.say("villa", "m1", "prepare the offer")
	_, status := w.expect("**On it (#1):** prepare the offer")
	w.reply("villa", string(status), "and remind me to send it to Ana on Thursday")
	noted, _ := w.expect("Noted: Reminder set:")
	if len(noted.Replies) != 1 || noted.Replies[0].Label != "Undo" || !noted.Silent {
		t.Errorf("noted = %+v", noted)
	}
	close(release)
	w.expect("Working on the offer.")
}

// A message that continues a task without replying to anything is gone
// over with the task's last message to the owner as what it answers, as a
// reply's would be; the owner's words alone stay theirs.
func TestAFollowUpIsNotedWithTheTasksLastMessage(t *testing.T) {
	w := newWorld(t)
	release := make(chan struct{})
	w.brain.agent = func(request provider.Request) provider.Response {
		if turns(request) == 0 {
			return tool("report", `{"text":"Ana Reyes is the site engineer at the villa."}`)
		}
		<-release
		return text("Noted everything.")
	}
	w.brain.quick = func(provider.Request) provider.Response { return toolUses("done", `{}`) }
	w.say("villa", "m1", "who runs the site?")
	w.expect("Ana Reyes is the site engineer at the villa.")
	w.say("villa", "m2", "she also does invoicing")
	eventually(t, "the pass over the follow-up", func() bool {
		w.brain.mu.Lock()
		defer w.brain.mu.Unlock()
		return len(w.brain.quicks) >= 2
	})
	input := w.quickInput(2)
	if !strings.HasPrefix(fmt.Sprint(input["replying_to"]), "Ana Reyes is the site engineer at the villa.") || input["can_answer"] != false ||
		!strings.Contains(fmt.Sprint(input["message"]), "she also does invoicing") {
		t.Errorf("the pass over the follow-up was given %v", input)
	}
	close(release)
	w.expect("Noted everything.")
}

func TestADueReminderIsSaidAndItsDoneReplyWorks(t *testing.T) {
	w := newWorld(t)
	w.use("reminders.add", `{"text":"Call the supplier","why":"the owner asked","at":"2099-01-01 09:00","chat":"villa"}`)
	// Move it into the past, and let the module's thread look at once
	// rather than at its next half minute.
	w.use("reminders.snooze", `{"id":1,"until":"2026-01-01 09:00"}`)
	w.kick("reminders")

	said, saidRef := w.expect("⏰ **Call the supplier**")
	if said.Silent || !strings.HasSuffix(said.Chat, "villa") {
		t.Errorf("a reminder must buzz, in its chat: %+v", said)
	}
	// The press is the owner replying "Done" to the reminder; the quick
	// pass acts on it as on a reply they typed.
	w.brain.quick = func(request provider.Request) provider.Response {
		if len(request.Messages) == 1 {
			return toolUses("call", `{"tool":"reminders.done","args":{"id":1}}`)
		}
		return toolUses("done", `{"answer":"Done."}`)
	}
	w.press(said.Chat, saidRef, said, "Done")
	w.expect("Marked done: #1")
	if open := w.use("reminders.list", `{}`); strings.Contains(open, "Call the supplier") {
		t.Errorf("still open after Done: %s", open)
	}
}

func TestModulesAnswerTheirOwnCommands(t *testing.T) {
	w := newWorld(t)
	w.say("villa", "m1", "/reminders")
	w.expect("No reminders are set.")
	w.say("villa", "m2", "/memory")
	w.expect("Nothing is remembered yet.")
	w.say("villa", "m3", "/jobs")
	w.expect("There are no scheduled jobs.")
	if w.brain.asks() != 0 {
		t.Error("a command reached the model")
	}

}

func TestAModuleSwitchedOffTakesNoPart(t *testing.T) {
	w := newWorldWith(t, testConfig+"features:\n  reminders: false\n")
	if _, open := w.kernel.moduleNamed("reminders"); open {
		t.Error("a switched-off module was opened")
	}
	// Its command is answered so, without a model; a name nobody has is
	// an ordinary message.
	w.say("villa", "m1", "/reminders")
	w.expect("/reminders belongs to reminders, which is switched off in ")
	w.say("villa", "m2", "/nosuchcommand please")
	w.expect("ok")
}

func TestAFeatureClawDoesNotHaveIsRefused(t *testing.T) {
	root := t.TempDir()
	layout := paths.Under(root)
	layout.Creds = ""
	os.MkdirAll(layout.Etc, 0o755)
	os.WriteFile(layout.ConfigFile(), []byte("features:\n  remindrs: false\n"+testPrices), 0o644)
	_, err := New(Options{Layout: layout, Instances: noMachines{}, Channels: []chat.Channel{}})
	if err == nil || !strings.Contains(err.Error(), "no feature is named remindrs") {
		t.Errorf("err = %v", err)
	}
}

func TestAModulesReportBuzzesWithTheRepliesItSuggests(t *testing.T) {
	w := newWorld(t)
	jobsModule, _ := w.kernel.moduleNamed("jobs")
	err := jobsModule.host.Post(context.Background(), contract.Message{
		Chat: "villa", Text: "The supplier's offer arrived.", Level: contract.LevelUrgent, Replies: []string{"Look into it"},
	})
	if err != nil {
		t.Fatal(err)
	}
	report, _ := w.expect("The supplier's offer arrived.")
	if report.Silent || len(report.Replies) != 1 || report.Replies[0].Label != "Look into it" {
		t.Errorf("report = %+v", report)
	}
}

func TestAWatchRunThatFindsItsAnswerEndsTheWatch(t *testing.T) {
	w := newWorld(t)
	w.use("jobs.save", `{"name":"supplier","schedule":"*/15 * * * *","chat":"villa","mode":"read",
		"prompt":"Tell me when the supplier's call is on my list.","until":"the supplier replied"}`)
	var origin string
	w.brain.agent = func(request provider.Request) provider.Response {
		origin = goal(request)
		return tool("report", `{"kind":"result","text":"The supplier replied.","done":true}`)
	}
	jobsModule, _ := w.kernel.moduleNamed("jobs")
	_, err := jobsModule.host.StartTask(context.Background(), contract.TaskRequest{
		Chat: "villa", Goal: "Tell me when the supplier's call is on my list.", Label: "supplier", ReadOnly: true,
		Intent: []string{"tell me when the supplier calls back"},
	})
	if err != nil {
		t.Fatal(err)
	}
	report, _ := w.expect("The supplier replied.")
	if !strings.Contains(report.Text, "This watch has ended.") || !strings.HasPrefix(origin, "# Started by jobs: supplier") {
		t.Errorf("report = %q, opening %q", report.Text, origin)
	}
	if listed := w.use("jobs.list", `{}`); strings.Contains(listed, "supplier") {
		t.Errorf("a watch whose until was met is still scheduled: %s", listed)
	}
}

// Pressing Undo is the owner's decision: its reverse calls, which the
// kernel took from the tools, run without the classifier, and the audit
// log says the owner decided them.
func TestAnUndoRunsAsTheOwnerDecidedWithoutTheClassifier(t *testing.T) {
	w := newWorld(t)
	w.brain.classify = func(question string) string {
		if strings.Contains(question, "memory.forget") {
			return `{"verdict":"block","reason":"the owner never asked to forget anything"}`
		}
		return `{"verdict":"allow","reason":"asked for"}`
	}
	w.brain.quick = func(request provider.Request) provider.Response {
		if len(request.Messages) == 1 {
			return toolUses("call", `{"tool":"memory.save","args":{"text":"Ana is the site engineer at the villa","kind":"person"}}`)
		}
		return toolUses("done", `{"answer":"Noted Ana."}`)
	}
	w.say("villa", "m1", "Ana is the site engineer at the villa")
	answer, answerRef := w.expect("Noted Ana.")

	w.press("villa", answerRef, answer, "Undo")
	w.expect("Forgot")
	if found := w.use("memory.search", `{"query":"site engineer"}`); !strings.Contains(found, "nothing remembered matches") {
		t.Errorf("the Undo left memory: %q", found)
	}
	calls, _ := w.kernel.audit.Calls(store.CallFilter{Tool: "memory.forget"})
	if len(calls) != 1 || calls[0].Verdict != store.VerdictAllow || calls[0].DecidedBy != store.DecidedByOwner {
		t.Errorf("audit = %+v, want one forget decided by the owner", calls)
	}
	for _, question := range w.brain.asked {
		if strings.Contains(question, "memory.forget") {
			t.Errorf("the classifier judged the Undo: %s", question)
		}
	}
}

// The channel's command menu holds the chat commands of Claw and of the
// modules in use, with their help, and follows a module going out of use.
func TestTheCommandMenuHoldsTheChatCommandsOfTheModulesInUse(t *testing.T) {
	w := newWorldWith(t, testConfig+"features:\n  reminders: false\n")
	menu := func() map[string]string {
		menus := w.channel.Menus()
		if len(menus) == 0 {
			return nil
		}
		names := map[string]string{}
		for _, command := range menus[len(menus)-1] {
			names[command.Name] = command.Help
		}
		return names
	}
	eventually(t, "the menu at start", func() bool { return menu() != nil })
	shown := menu()
	for _, name := range []string{"stop", "status", "undo", "task", "memory", "jobs", "issues"} {
		if shown[name] == "" {
			t.Errorf("the menu lacks /%s or its help: %v", name, shown)
		}
	}
	for _, name := range []string{"reminders", "issues.export"} {
		if _, ok := shown[name]; ok {
			t.Errorf("the menu shows /%s, which is no chat command in use", name)
		}
	}

	// A server of the module's name takes its place, and its commands go.
	replacement := filepath.Join(w.layout.ProtectedAbilities(), "memory.yaml")
	os.MkdirAll(filepath.Dir(replacement), 0o755)
	os.WriteFile(replacement, []byte("name: memory\ndescription: Remembers elsewhere\ntransport: {kind: http, url: \"https://example.net/memory\"}\neffects: {default: read}\n"), 0o644)
	w.kernel.abilities.Refresh(false)
	eventually(t, "the menu without memory", func() bool {
		_, shown := menu()["memory"]
		return !shown && len(w.channel.Menus()) == 2
	})
}

// A module teaches the rest of Claw only while it is in use: a main
// task starts with its skills, in the module table's order, each followed
// by the module's actions as its tools define them; a worker starts
// without them; the quick pass may call its tools. Switched off, all of it
// goes, its tool included.
func TestAModuleTeachesOnlyWhileItIsInUse(t *testing.T) {
	w := newWorld(t)
	prefix, err := w.kernel.builder.Prefix(false)
	if err != nil {
		t.Fatal(err)
	}
	system := prefix.System[0].Text
	last := -1
	for _, heading := range []string{"# issues\n", "## Skill using-issues: ", "# memory\n", "## Skill using-memory: ", "# library\n", "# reminders\n",
		"## The reminders tool's actions\n", "- add {", "# jobs\n", "# system\n", "# abilities\n", "- install {"} {
		at := strings.Index(system[last+1:], heading)
		if at < 0 {
			t.Errorf("%q is missing or out of the table's order in the system prompt", heading)
			continue
		}
		last += 1 + at
	}
	if !strings.Contains(system, "kind `missing-ability`") {
		t.Error("the issues module's skill does not say when to record a missing ability")
	}
	if worker, _ := w.kernel.builder.Prefix(true); strings.Contains(worker.System[0].Text, "## Skill using-memory") {
		t.Error("a worker starts with the modules' skills")
	}
	// A module's skill is in the start of a main task, so not among the
	// general skills; it stays loadable.
	if overview := w.kernel.abilities.Overview(); strings.Contains(overview, "using-") {
		t.Errorf("the overview lists a module's skill:\n%s", overview)
	}
	if _, err := w.kernel.abilities.LoadSkill("using-reminders"); err != nil {
		t.Errorf("the skill of a module in use cannot be loaded: %v", err)
	}
	var tools []string
	for _, tool := range prefix.Tools {
		tools = append(tools, tool.Name)
	}
	if got := "," + strings.Join(tools, ",") + ","; !strings.Contains(got, ",issues,") || !strings.Contains(got, ",reminders,") {
		t.Errorf("tools = %s, want one per module", got)
	}
	if !strings.Contains(w.kernel.quickGuidance(), "reminders.add") {
		t.Errorf("quick guidance %q: want reminders' own", w.kernel.quickGuidance())
	}
	if guide := w.kernel.resultGuidance(); !strings.Contains(guide, "# Reminders") || !strings.Contains(guide, "# Memory") {
		t.Errorf("result check guidance %q: want each module's own", guide)
	}
	reminder := contract.Call{Tool: "reminders.add", Args: json.RawMessage(`{"text":"Call Ana","at":"2026-12-04 09:00"}`)}
	if err := w.kernel.abilities.Allowed(reminder); err != nil && strings.Contains(err.Error(), "not on the list") {
		t.Errorf("reminders' own tools may not run without a task: %v", err)
	}

	off := newWorldWith(t, testConfig+"features:\n  reminders: false\n  issues: false\n")
	prefix, err = off.kernel.builder.Prefix(false)
	if err != nil {
		t.Fatal(err)
	}
	if system := prefix.System[0].Text; strings.Contains(system, "# reminders") || strings.Contains(system, "report_issue") ||
		!strings.Contains(system, "action `forget`") {
		t.Errorf("with reminders and issues off, the system prompt still teaches them, or lost memory:\n%s", system)
	}
	for _, tool := range prefix.Tools {
		if tool.Name == "reminders" || tool.Name == "issues" {
			t.Errorf("a switched-off module still has its tool: %s", tool.Name)
		}
	}
	if guide := off.kernel.quickGuidance(); strings.Contains(guide, "reminders.add") || !strings.Contains(guide, "memory.save") {
		t.Errorf("quick guidance with reminders off = %q", guide)
	}
	if guide := off.kernel.resultGuidance(); strings.Contains(guide, "# Reminders") || !strings.Contains(guide, "# Memory") {
		t.Errorf("result check guidance with reminders off = %q", guide)
	}
	if _, err := off.kernel.abilities.LoadSkill("using-reminders"); err == nil || strings.Contains(off.kernel.abilities.Overview(), "using-reminders") {
		t.Error("the skill of a switched-off module is listed or loadable")
	}
	if err := off.kernel.abilities.Allowed(reminder); err == nil {
		t.Error("a switched-off module's tool may run without a task")
	}
}

// A module's skill that is not installed is left out of a main task's
// start and filed as a problem that says the fix, once per run however
// many tasks start without it.
func TestAMissingModuleSkillIsFiledOnce(t *testing.T) {
	w := newWorld(t)
	if err := os.RemoveAll(filepath.Join(w.layout.EtcSkills(), "using-reminders")); err != nil {
		t.Fatal(err)
	}
	w.kernel.abilities.Refresh(true)
	for range 3 {
		prefix, err := w.kernel.builder.Prefix(false)
		if err != nil {
			t.Fatal(err)
		}
		if system := prefix.System[0].Text; strings.Contains(system, "## Skill using-reminders") || !strings.Contains(system, "## The reminders tool's actions") {
			t.Fatalf("a missing skill is in the start, or its module's actions are not:\n%s", system)
		}
	}
	exported, err := w.kernel.control(context.Background(), ControlRequest{Command: "issues", Words: []string{"export"}})
	if err != nil {
		t.Fatal(err)
	}
	_, issue, found := strings.Cut(exported, " the reminders module's skill using-reminders is missing; run sudo claw bootstrap --update\n")
	issue, _, _ = strings.Cut(issue, "\n## ")
	if !found || !strings.Contains(issue, "- Kind: tool-failure\n- Where: reminders\n") || !strings.Contains(issue, "- Count: 1\n") {
		t.Errorf("the missing skill is not filed once:\n%s", exported)
	}
}

// The quick pass knows what is installed by the names and descriptions
// the tasks' tools carry, so what it notes names a thing as they do.
func TestTheFastPassKnowsWhatIsInstalledAsTheTasksDo(t *testing.T) {
	w := newWorld(t)
	w.brain.quick = func(provider.Request) provider.Response {
		return toolUses("done", `{"answer":"Hello."}`)
	}
	w.say("villa", "m1", "hello")
	w.expect("Hello.")
	w.brain.mu.Lock()
	request := w.brain.quicks[0]
	w.brain.mu.Unlock()
	var system strings.Builder
	for _, block := range request.System {
		system.WriteString(block.Text + "\n")
	}
	for _, want := range []string{"# What is installed", "- memory: ", "- reminders: "} {
		if !strings.Contains(system.String(), want) {
			t.Errorf("the quick pass's prompt lacks %q:\n%s", want, system.String())
		}
	}
}
