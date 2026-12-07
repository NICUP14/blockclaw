package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func openCore(t *testing.T) *Core {
	t.Helper()
	core, err := OpenCore(filepath.Join(t.TempDir(), "db", "core.db"))
	if err != nil {
		t.Fatalf("OpenCore: %v", err)
	}
	t.Cleanup(func() { core.Close() })
	return core
}

func TestOpenAppliesEachMigrationOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	first := []string{"CREATE TABLE a (v INTEGER); INSERT INTO a VALUES (1);"}

	db, err := Open(path, first)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	// Reopening with one more migration must run only the new one.
	second := append(first, "CREATE TABLE b (v INTEGER); INSERT INTO a VALUES (2);")
	db, err = Open(path, second)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var rows int
	if err := db.QueryRow("SELECT COUNT(*) FROM a").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Errorf("table a has %d rows, want 2: the first migration must not run twice", rows)
	}

	// An older binary must refuse a newer database rather than corrupt it.
	db.Close()
	if _, err := Open(path, first); err == nil || !strings.Contains(err.Error(), "newer than this binary") {
		t.Errorf("opening a newer schema: err = %v, want a version error", err)
	}
}

func TestReadOnlyHandleCannotWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	db, err := Open(path, []string{"CREATE TABLE a (v INTEGER);"})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.Exec("INSERT INTO a VALUES (1)"); err == nil {
		t.Error("a read-only handle accepted an INSERT")
	}
	if err := CheckIntegrity(path); err != nil {
		t.Errorf("CheckIntegrity on a healthy file: %v", err)
	}
}

func TestChats(t *testing.T) {
	core := openCore(t)

	chat, err := core.EnsureChat("telegram", "chat:7", "villa")
	if err != nil {
		t.Fatal(err)
	}
	again, err := core.EnsureChat("telegram", "chat:7", "villa renovation")
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != chat.ID || again.Name != "villa renovation" {
		t.Errorf("second EnsureChat = %+v, want the same id with the new name", again)
	}
	// An empty name must not erase the known one.
	kept, _ := core.EnsureChat("telegram", "chat:7", "")
	if kept.Name != "villa renovation" {
		t.Errorf("name after an empty rename = %q", kept.Name)
	}

	now := time.Unix(1_800_000_000, 0)
	if err := core.AppendChatSummary(chat.ID, "first summary"); err != nil {
		t.Fatal(err)
	}
	if done, err := core.CompactChatSummary(chat.ID, "first summary", "compacted", now); err != nil || !done {
		t.Fatalf("CompactChatSummary = %v, %v", done, err)
	}
	if err := core.TouchChat(chat.ID, now); err != nil {
		t.Fatal(err)
	}
	got, err := core.Chat(chat.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Summary != "compacted" || !got.CompactedAt.Equal(now) || !got.LastActive.Equal(now) {
		t.Errorf("chat = %+v", got)
	}
	if byName, err := core.ChatByName("telegram", "villa renovation"); err != nil || byName.ID != chat.ID {
		t.Errorf("ChatByName = %+v, %v", byName, err)
	}
	if _, err := core.Chat(999); !errors.Is(err, ErrNotFound) {
		t.Errorf("Chat(999) err = %v, want ErrNotFound", err)
	}
}

func TestTaskLifecycle(t *testing.T) {
	core := openCore(t)
	chat, _ := core.EnsureChat("telegram", "s", "s")

	task, err := core.CreateTask(Task{ChatID: chat.ID, Kind: KindChat, Goal: "draw a plan", Role: "default"})
	if err != nil {
		t.Fatal(err)
	}
	if task.ID == 0 || task.Status != TaskQueued {
		t.Fatalf("new task = %+v, want an id and status queued", task)
	}

	task.Status, task.Tokens, task.Steps = TaskRunning, 1234, 2
	task.Started = time.Unix(1_800_000_000, 0)
	if err := core.SaveTask(task); err != nil {
		t.Fatal(err)
	}
	got, err := core.Task(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != TaskRunning || got.Tokens != 1234 || got.Steps != 2 || !got.Started.Equal(task.Started) {
		t.Errorf("saved task = %+v", got)
	}

	running, err := core.TasksWithStatus(TaskRunning, TaskQueued)
	if err != nil || len(running) != 1 {
		t.Errorf("TasksWithStatus = %v, %v; want one task", running, err)
	}
	if done, _ := core.TasksWithStatus(TaskDone); len(done) != 0 {
		t.Errorf("TasksWithStatus(done) = %v, want none", done)
	}

	task.Status, task.Finished = TaskDone, time.Unix(1_800_000_100, 0)
	if err := core.SaveTask(task); err != nil {
		t.Fatal(err)
	}
	last, err := core.LastFinishedTask(chat.ID)
	if err != nil || last.ID != task.ID {
		t.Errorf("LastFinishedTask = %+v, %v", last, err)
	}
	if !TaskDone.Finished() || TaskWaiting.Finished() {
		t.Error("Finished() must be true for done and false for waiting")
	}
}

func TestMessagesAreAppendedInOrderAndReplaceable(t *testing.T) {
	core := openCore(t)
	chat, _ := core.EnsureChat("c", "s", "s")
	task, _ := core.CreateTask(Task{ChatID: chat.ID, Kind: KindChat, Goal: "g", Role: "default"})

	msg := func(s string) json.RawMessage { return json.RawMessage(`{"m":"` + s + `"}`) }
	if err := core.AppendMessages(task.ID, []json.RawMessage{msg("a"), msg("b")}); err != nil {
		t.Fatal(err)
	}
	if err := core.AppendMessages(task.ID, []json.RawMessage{msg("c")}); err != nil {
		t.Fatal(err)
	}
	if got := joinMessages(t, core, task.ID); got != `{"m":"a"}{"m":"b"}{"m":"c"}` {
		t.Errorf("messages = %s", got)
	}

	if err := core.ReplaceMessages(task.ID, []json.RawMessage{msg("x")}); err != nil {
		t.Fatal(err)
	}
	if err := core.AppendMessages(task.ID, []json.RawMessage{msg("y")}); err != nil {
		t.Fatal(err)
	}
	if got := joinMessages(t, core, task.ID); got != `{"m":"x"}{"m":"y"}` {
		t.Errorf("messages after replace = %s", got)
	}
}

func joinMessages(t *testing.T, core *Core, taskID int64) string {
	t.Helper()
	messages, err := core.Messages(taskID)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, m := range messages {
		b.Write(m)
	}
	return b.String()
}

func TestIntentWorkersAndRefs(t *testing.T) {
	core := openCore(t)
	chat, _ := core.EnsureChat("c", "s", "s")
	task, _ := core.CreateTask(Task{ChatID: chat.ID, Kind: KindChat, Goal: "g", Role: "default"})

	core.AddIntent(task.ID, IntentLine{Text: "email the offer to Ana", Kind: IntentMessage})
	core.AddIntent(task.ID, IntentLine{Text: "and copy me", Kind: IntentMessage})
	intent, err := core.Intent(task.ID)
	if err != nil || len(intent) != 2 || intent[1] != "and copy me" {
		t.Errorf("Intent = %v, %v", intent, err)
	}

	worker, err := core.CreateWorker(task.ID, "find prices")
	if err != nil {
		t.Fatal(err)
	}
	worker.State, worker.Finding = WorkerDone, "prices are in out/prices.md"
	if err := core.SaveWorker(worker); err != nil {
		t.Fatal(err)
	}
	workers, _ := core.Workers(task.ID)
	if len(workers) != 1 || workers[0].State != WorkerDone || workers[0].Finding == "" {
		t.Errorf("Workers = %+v", workers)
	}

	if err := core.PutRef("telegram", "1:99", task.ID, RefResult); err != nil {
		t.Fatal(err)
	}
	if id, err := core.TaskForRef("telegram", "1:99"); err != nil || id != task.ID {
		t.Errorf("TaskForRef = %d, %v", id, err)
	}
	var kind string
	if err := core.db.QueryRow("SELECT kind FROM message_refs WHERE channel = 'telegram' AND ref = '1:99'").Scan(&kind); err != nil || kind != RefResult {
		t.Errorf("the ref's kind = %q, %v", kind, err)
	}
	if _, err := core.TaskForRef("telegram", "unknown"); !errors.Is(err, ErrNotFound) {
		t.Errorf("TaskForRef(unknown) err = %v, want ErrNotFound", err)
	}
}

// An approval takes the place of the reply that gave it: the reply
// leaves the owner's messages, and each approval keeps its time and when
// it was asked. Claw's sentence records from before are no message.
func TestAnApprovalTakesThePlaceOfTheReplyAndOldRecordsAreNoMessages(t *testing.T) {
	core := openCore(t)
	chat, _ := core.EnsureChat("c", "s", "s")
	task, _ := core.CreateTask(Task{ChatID: chat.ID, Kind: KindChat, Goal: "g", Role: "default"})
	asked, at := time.Unix(1_800_000_000, 0), time.Unix(1_800_000_300, 0)
	core.AddIntent(task.ID, IntentLine{Text: "tidy the old builds", Kind: IntentMessage, At: asked})
	core.AddIntent(task.ID, IntentLine{Text: "The owner approved: shell rm -r old. Their reply: yes", Kind: "record", At: asked})
	core.AddIntent(task.ID, IntentLine{Text: "yes", Kind: IntentMessage, At: at})
	core.MarkAnswer(task.ID, "yes", "Claw wants to: shell rm -r old", asked)

	err := core.Approve(task.ID, "yes", []IntentLine{
		{Text: "yes", Kind: IntentApproval, Answers: "The call: shell rm -r old", Covers: `{"call":"shell rm -r old"}`},
		{Text: "yes", Kind: IntentApproval, Answers: "The plan: Remove old.", Covers: `{"tools":["shell"]}`}})
	if err != nil {
		t.Fatal(err)
	}
	if intent, err := core.Intent(task.ID); err != nil || strings.Join(intent, "|") != "tidy the old builds" {
		t.Errorf("Intent = %q, %v; want the request alone", intent, err)
	}
	lines, _ := core.IntentLines(task.ID)
	var approvals []IntentLine
	for _, line := range lines {
		if line.Kind == IntentApproval {
			approvals = append(approvals, line)
		}
	}
	if len(approvals) != 2 || approvals[0].Answers != "The call: shell rm -r old" || approvals[1].Covers != `{"tools":["shell"]}` ||
		!approvals[0].At.Equal(at) || !approvals[1].Asked.Equal(asked) {
		t.Errorf("approvals = %+v", approvals)
	}
}

func TestATaskIsStoredWithItsIntentAndKeysOrNotAtAll(t *testing.T) {
	core := openCore(t)
	chat, _ := core.EnsureChat("c", "s", "s")
	keys := func(id int64) map[string]string {
		return map[string]string{fmt.Sprintf("task:%d:words", id): "tidy up", fmt.Sprintf("task:%d:refused", id): "1"}
	}
	// A key fails, after the task and its intent are in.
	if _, err := core.db.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON kv WHEN NEW.key LIKE '%:refused'
		BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	intent := []IntentLine{{Text: "tidy up the old build", Kind: IntentMessage}, {Text: "and the logs", Kind: IntentMessage}}
	if _, err := core.CreateTaskWith(Task{ChatID: chat.ID, Kind: KindChat, Goal: "g", Role: "default"}, intent, keys); err == nil {
		t.Fatal("CreateTaskWith succeeded although a key could not be written")
	}
	if queued, _ := core.TasksWithStatus(TaskQueued); len(queued) != 0 {
		t.Errorf("a failed write left tasks %+v", queued)
	}
	var lines, values int
	core.db.QueryRow("SELECT COUNT(*) FROM task_intent").Scan(&lines)
	core.db.QueryRow("SELECT COUNT(*) FROM kv").Scan(&values)
	if lines != 0 || values != 0 {
		t.Errorf("a failed write left %d intent lines and %d keys", lines, values)
	}

	core.db.Exec("DROP TRIGGER refuse")
	task, err := core.CreateTaskWith(Task{ChatID: chat.ID, Kind: KindChat, Goal: "g", Role: "default"}, intent, keys)
	if err != nil || task.ID == 0 || task.Status != TaskQueued {
		t.Fatalf("CreateTaskWith = %+v, %v; want a queued task", task, err)
	}
	got, err := core.Intent(task.ID)
	if err != nil || !slices.Equal(got, []string{"tidy up the old build", "and the logs"}) {
		t.Errorf("Intent = %q, %v", got, err)
	}
	if words, _ := core.Get(fmt.Sprintf("task:%d:words", task.ID)); words != "tidy up" {
		t.Errorf("words = %q, want the key named from the task's id", words)
	}
}

func TestOffersAreFoundByTheirMessageAndTheOpenOnesNewestFirst(t *testing.T) {
	core := openCore(t)
	chat, _ := core.EnsureChat("c", "s", "s")
	other, _ := core.EnsureChat("c", "t", "t")
	reminder := Offer{ID: "o1", ChatID: chat.ID, Ref: "m1", Text: "Call Ana",
		Replies: []Reply{{Label: "Done", Text: "Done"}, {Label: "Undo", Text: "/undo"}},
		Reverse: []ToolCall{{Tool: "reminders.cancel", Args: []byte(`{"id":1}`)}}, Request: "remind me"}
	if err := core.PutOffer(reminder); err != nil {
		t.Fatal(err)
	}
	core.PutOffer(Offer{ID: "x", ChatID: other.ID, Ref: "m9", Text: "elsewhere", Replies: []Reply{{Label: "Yes", Text: "Yes"}}})

	got, err := core.OfferAt(chat.ID, "m1")
	if err != nil || got.ID != "o1" || len(got.Replies) != 2 || got.Replies[1].Text != "/undo" || got.Request != "remind me" || len(got.Reverse) != 1 || got.Question {
		t.Fatalf("OfferAt = %+v, %v", got, err)
	}

	core.PutOffer(Offer{ID: "o2", ChatID: chat.ID, Ref: "m2", Text: "Send it?", Question: true, Replies: []Reply{{Label: "Yes", Text: "Yes"}}})
	open, err := core.OpenOffers(chat.ID)
	if err != nil || len(open) != 2 || open[0].ID != "o2" || !open[0].Question || open[1].ID != "o1" {
		t.Errorf("OpenOffers = %+v, %v", open, err)
	}

	// Closed, an offer is no longer open, but still found by its message.
	core.CloseOffer("o2")
	if open, _ := core.OpenOffers(chat.ID); len(open) != 1 || open[0].ID != "o1" {
		t.Errorf("OpenOffers after closing one = %+v", open)
	}
	if closed, err := core.OfferAt(chat.ID, "m2"); err != nil || closed.ID != "o2" {
		t.Errorf("OfferAt a closed offer = %+v, %v", closed, err)
	}

	// The calls that undo are taken once, and taking them closes the offer.
	if calls, err := core.TakeReverse("o1"); err != nil || len(calls) != 1 {
		t.Errorf("TakeReverse = %v, %v", calls, err)
	}
	if calls, err := core.TakeReverse("o1"); err != nil || len(calls) != 0 {
		t.Errorf("TakeReverse again = %v, %v", calls, err)
	}
	if open, _ := core.OpenOffers(chat.ID); len(open) != 0 {
		t.Errorf("OpenOffers after the undo = %+v", open)
	}
}

func TestKV(t *testing.T) {
	core := openCore(t)

	if v, err := core.Get("missing"); err != nil || v != "" {
		t.Errorf("Get(missing) = %q, %v", v, err)
	}
	core.Set("home", "a")
	core.Set("home", "b")
	if v, _ := core.Get("home"); v != "b" {
		t.Errorf("Get(home) = %q, want b", v)
	}
}

func TestSpendAndBudgetWarnings(t *testing.T) {
	core := openCore(t)
	villa, _ := core.EnsureChat("c", "1", "villa")
	inbox, _ := core.EnsureChat("c", "2", "inbox")
	november := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

	core.AddUsage(Usage{Time: november, ChatID: villa.ID, Purpose: PurposeTask, Role: "default", Model: "m1", Input: 1000, Output: 100, USD: 3})
	core.AddUsage(Usage{Time: november, ChatID: inbox.ID, Purpose: PurposeTask, Role: "default", Model: "m1", Input: 10, USD: 1})
	core.AddUsage(Usage{Time: november, Purpose: PurposeClassifier, Role: "fast", Model: "m2", USD: 0.5})
	core.AddUsage(Usage{Time: november.AddDate(0, 1, 0), Purpose: PurposeTask, Role: "default", Model: "m1", USD: 100})

	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, 0)
	total, err := core.Spend(from, to)
	if err != nil || total != 4.5 {
		t.Errorf("Spend = %v, %v; want 4.5 (December must be excluded)", total, err)
	}

	byRole, err := core.SpendBy(ByRole, from, to)
	if err != nil || len(byRole) != 2 || byRole[0].Key != "default" || byRole[0].USD != 4 || byRole[0].Calls != 2 {
		t.Errorf("SpendBy(role) = %+v, %v", byRole, err)
	}
	byChat, _ := core.SpendBy(ByChat, from, to)
	if len(byChat) != 3 || byChat[0].Key != "villa" || byChat[2].Key != "(none)" {
		t.Errorf("SpendBy(chat) = %+v", byChat)
	}
	if _, err := core.SpendBy("usd; DROP TABLE usage", from, to); err == nil {
		t.Error("SpendBy accepted an unknown dimension")
	}

	first, _ := core.MarkBudgetWarning("2026-11", 75)
	second, _ := core.MarkBudgetWarning("2026-11", 75)
	other, _ := core.MarkBudgetWarning("2026-12", 75)
	if !first || second || !other {
		t.Errorf("MarkBudgetWarning = %v, %v, %v; want true, false, true", first, second, other)
	}
}

func TestRegistry(t *testing.T) {
	core := openCore(t)

	put := func(c Ability) {
		t.Helper()
		if err := core.PutAbility(c); err != nil {
			t.Fatal(err)
		}
	}
	put(Ability{Name: "joinery", Kind: CapPlugin, InstalledBy: InstalledByAgent, Enabled: true})
	put(Ability{Name: "joinery-mcp", Kind: CapMCP, Parent: "joinery", Box: "cad", InstalledBy: InstalledByAgent, Enabled: true})
	put(Ability{Name: "joinery-skill", Kind: CapSkill, Parent: "joinery", InstalledBy: InstalledByAgent, Enabled: true})
	put(Ability{Name: "ocr", Kind: CapMCP, Box: "doc", InstalledBy: InstalledByOwner, Enabled: true})

	parts, _ := core.AbilityParts("joinery")
	if len(parts) != 2 {
		t.Fatalf("AbilityParts = %+v, want the two parts", parts)
	}

	// Uses are counted; a built-in, which has no row, is silently skipped.
	for range 4 {
		if err := core.RecordUse("joinery-mcp"); err != nil {
			t.Fatal(err)
		}
	}
	if c, _ := core.Ability("joinery-mcp"); c.Uses != 4 {
		t.Errorf("after four uses: %+v", c)
	}
	if err := core.RecordUse("memory"); err != nil {
		t.Errorf("RecordUse of an unregistered built-in = %v; want a silent no-op", err)
	}

	// Disabling and pinning survive an upsert.
	c, _ := core.Ability("ocr")
	c.Enabled, c.Pinned = false, true
	put(c)
	if c, _ := core.Ability("ocr"); c.Enabled || !c.Pinned {
		t.Errorf("ocr = %+v, want disabled and pinned", c)
	}

	// Removing the plugin removes every part it installed, and nothing else.
	if err := core.DeleteAbility("joinery"); err != nil {
		t.Fatal(err)
	}
	left, _ := core.Abilities()
	if len(left) != 1 || left[0].Name != "ocr" {
		t.Errorf("after removing the plugin: %+v, want only ocr", left)
	}
}

func TestAuditIsAppendOnlyAndQueryable(t *testing.T) {
	audit, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Close()

	base := time.Unix(1_800_000_000, 0)
	calls := []Call{
		{Time: base, TaskID: 1, Tool: "browser.open", Effect: "read", Verdict: VerdictAllow, DecidedBy: DecidedByClass, OK: true, ResultTokens: 900, Duration: 1500 * time.Millisecond},
		{Time: base.Add(time.Minute), TaskID: 1, Tool: "mail.imap_save_draft", Effect: "local", Verdict: VerdictAllow, DecidedBy: DecidedByClass, OK: false, Error: "timeout"},
		{Time: base.Add(2 * time.Minute), TaskID: 2, WorkerID: 5, Tool: "browser.submit", Effect: "external", Verdict: VerdictBlock, DecidedBy: DecidedByClassifier, Reason: "not asked for", CostUSD: 0.002},
		{Time: base.Add(3 * time.Minute), TaskID: 2, Tool: "shell", Effect: "local", Verdict: VerdictAllow, DecidedBy: DecidedByClass, OK: true},
	}
	for _, c := range calls {
		if err := audit.Append(c); err != nil {
			t.Fatal(err)
		}
	}

	all, err := audit.Calls(CallFilter{})
	if err != nil || len(all) != 4 || all[0].Tool != "shell" {
		t.Fatalf("Calls() = %d rows, %v; want 4, newest first", len(all), err)
	}
	if all[3].Duration != 1500*time.Millisecond || !all[3].OK || all[3].ResultTokens != 900 {
		t.Errorf("round trip lost fields: %+v", all[3])
	}

	blocked, _ := audit.Calls(CallFilter{Verdict: VerdictBlock})
	if len(blocked) != 1 || blocked[0].WorkerID != 5 || blocked[0].Reason != "not asked for" {
		t.Errorf("blocked = %+v", blocked)
	}
	if browser, _ := audit.Calls(CallFilter{Tool: "browser.*"}); len(browser) != 2 {
		t.Errorf("Tool browser.* matched %d rows, want 2", len(browser))
	}
	if exact, _ := audit.Calls(CallFilter{Tool: "shell", TaskID: 2}); len(exact) != 1 {
		t.Errorf("Tool shell in task 2 matched %d rows, want 1", len(exact))
	}
	if window, _ := audit.Calls(CallFilter{Since: base.Add(time.Minute), Until: base.Add(3 * time.Minute), Limit: 1}); len(window) != 1 || window[0].Tool != "browser.submit" {
		t.Errorf("time window with limit = %+v", window)
	}

	stats, err := audit.StatsByAbility(base, base.Add(time.Hour))
	if err != nil || len(stats) != 3 {
		t.Fatalf("StatsByAbility = %+v, %v", stats, err)
	}
	if s := stats[0]; s.Ability != "browser" || s.Calls != 2 || s.Blocked != 1 || s.ResultTokens != 900 {
		t.Errorf("browser stats = %+v", s)
	}
	if s := stats[1]; s.Ability != "mail" {
		t.Errorf("mail stats = %+v", s)
	}

	// The database itself must refuse to rewrite history.
	if _, err := audit.db.Exec("UPDATE calls SET verdict = 'allow'"); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Errorf("UPDATE err = %v, want the append-only refusal", err)
	}
	if _, err := audit.db.Exec("DELETE FROM calls"); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Errorf("DELETE err = %v, want the append-only refusal", err)
	}
}

func TestTaskKeepsWhichModuleStartedIt(t *testing.T) {
	core := openCore(t)
	chat, _ := core.EnsureChat("telegram", "1", "chat")
	created, err := core.CreateTask(Task{ChatID: chat.ID, Kind: KindModule, Module: "jobs", Label: "mail",
		ReadOnly: true, Level: "urgent", Goal: "look at the mail", Role: "fast"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := core.Task(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Module != "jobs" || task.Label != "mail" || !task.ReadOnly || task.Level != "urgent" {
		t.Errorf("task = module %q, label %q, read-only %v, level %q; want jobs, mail, true, urgent",
			task.Module, task.Label, task.ReadOnly, task.Level)
	}
}

// A task a module started before levels existed keeps how it notified:
// its digest mark becomes the urgent level, any other report the normal
// one. Nothing stored is dropped.
func TestTasksStoredBeforeLevelsKeepHowTheyNotified(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	// The database as it was before the migration that added levels.
	levels := slices.IndexFunc(coreMigrations, func(script string) bool { return strings.Contains(script, "ADD COLUMN level") })
	db, err := Open(path, coreMigrations[:levels])
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []string{
		`INSERT INTO spaces (id, channel, ref, name) VALUES (1, 'telegram', '1', 'chat')`,
		`INSERT INTO tasks (space_id, kind, module, job, read_only, digest, goal, status, role, created) VALUES (1, 'job', 'jobs', 'daily-digest', 0, 1, 'g', 'queued', 'default', 1)`,
		`INSERT INTO tasks (space_id, kind, module, job, read_only, digest, goal, status, role, created) VALUES (1, 'job', 'jobs', 'mail', 1, 0, 'g', 'queued', 'default', 1)`,
		`INSERT INTO tasks (space_id, kind, module, job, read_only, digest, goal, status, role, created) VALUES (1, 'chat', '', '', 0, 0, 'g', 'queued', 'default', 1)`,
	} {
		if _, err := db.Exec(row); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	core, err := OpenCore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	for id, want := range map[int64]string{1: "urgent", 2: "normal", 3: ""} {
		task, err := core.Task(id)
		if err != nil {
			t.Fatal(err)
		}
		if task.Level != want {
			t.Errorf("task %d (%s %s): level %q, want %q", id, task.Kind, task.Label, task.Level, want)
		}
	}
}

func TestSummaryLinesAreAppendedAndACompactionNeverLosesOne(t *testing.T) {
	core := openCore(t)
	chat, _ := core.EnsureChat("telegram", "chat:7", "villa")

	core.AppendChatSummary(chat.ID, "- one")
	core.AppendChatSummary(chat.ID, "- two")
	read, _ := core.Chat(chat.ID)
	if read.Summary != "- one\n- two" {
		t.Fatalf("summary = %q", read.Summary)
	}

	// A line arrives while the compaction works on what it read.
	core.AppendChatSummary(chat.ID, "- three")
	now := time.Unix(1_800_000_000, 0)
	if ok, err := core.CompactChatSummary(chat.ID, read.Summary, "- one and two", now); err != nil || ok {
		t.Errorf("a compaction of a stale summary = %v, %v; want it refused", ok, err)
	}
	if got, _ := core.Chat(chat.ID); got.Summary != "- one\n- two\n- three" {
		t.Errorf("summary after the refused compaction = %q", got.Summary)
	}

	current, _ := core.Chat(chat.ID)
	if ok, err := core.CompactChatSummary(chat.ID, current.Summary, "- one to three", now); err != nil || !ok {
		t.Errorf("compaction = %v, %v", ok, err)
	}
	if got, _ := core.Chat(chat.ID); got.Summary != "- one to three" || !got.CompactedAt.Equal(now) {
		t.Errorf("chat = %+v", got)
	}
}

func TestOnlyAFinishedTaskIsReopened(t *testing.T) {
	core := openCore(t)
	chat, _ := core.EnsureChat("c", "s", "s")
	task, _ := core.CreateTask(Task{ChatID: chat.ID, Kind: KindChat, Goal: "g", Role: "default"})

	if ok, _ := core.ReopenTask(task.ID); ok {
		t.Error("a queued task was reopened")
	}
	task.Status, task.Finished, task.Steps = TaskDone, time.Unix(1_800_000_000, 0), 3
	core.SaveTask(task)
	if ok, err := core.ReopenTask(task.ID); err != nil || !ok {
		t.Fatalf("ReopenTask = %v, %v", ok, err)
	}
	got, _ := core.Task(task.ID)
	if got.Status != TaskQueued || !got.Finished.IsZero() || got.Steps != 3 {
		t.Errorf("reopened task = %+v, want queued with its counters kept", got)
	}
	if ok, _ := core.ReopenTask(task.ID); ok {
		t.Error("a task was reopened twice")
	}
}

func TestTheInboxKeepsMessagesUntilTheyAreTaken(t *testing.T) {
	core := openCore(t)
	chat, _ := core.EnsureChat("c", "s", "s")
	task, _ := core.CreateTask(Task{ChatID: chat.ID, Kind: KindChat, Goal: "g", Role: "default"})

	first, _ := core.AddInbox(task.ID, "make it bigger", false)
	core.AddInbox(task.ID, "a forwarded note", true)
	inbox, err := core.Inbox(task.ID)
	if err != nil || len(inbox) != 2 || inbox[0].Text != "make it bigger" || inbox[0].Untrusted || !inbox[1].Untrusted {
		t.Fatalf("inbox = %+v, %v", inbox, err)
	}
	if ids, _ := core.TasksWithInbox(); len(ids) != 1 || ids[0] != task.ID {
		t.Errorf("TasksWithInbox = %v", ids)
	}
	core.RemoveInbox(first)
	if inbox, _ := core.Inbox(task.ID); len(inbox) != 1 || inbox[0].Text != "a forwarded note" {
		t.Errorf("inbox after removing the first = %+v", inbox)
	}
}
