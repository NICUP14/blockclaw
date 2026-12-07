package system

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// Interaction tests: what the agent reads back through the system
// module when the owner asks about Claw's own work, through its public
// entry points (New and its tool), over the kernel's real stores.

// A job's run and a failed task read back whole: whose words started
// them (none, for a run), what each started with, its result or why
// there is none yet, its conversation with what its tools read marked,
// and where its work folder is.
func TestARunAndAFailedTaskReadBackWithWhatTheOwnerNeedsToKnow(t *testing.T) {
	f := newFixture(t)
	digest, _ := f.core.EnsureChat("telegram", "2", "Digest")
	villa, _ := f.core.EnsureChat("telegram", "1", "villa")

	run, _ := f.core.CreateTask(store.Task{ChatID: digest.ID, Kind: store.KindModule, Module: "jobs", Label: "daily-digest",
		Goal: "Summarise the day.", Role: "default", Created: f.now.Add(-time.Hour)})
	run.Status = store.TaskRunning
	f.core.SaveTask(run)
	os.MkdirAll(f.layout.TaskDir(run.ID), 0o755)

	failed, _ := f.core.CreateTask(store.Task{ChatID: villa.ID, Kind: store.KindChat, Goal: "read the permit portal", Role: "default", Created: f.now})
	failed.Status, failed.Error = store.TaskFailed, "the model could not be reached"
	f.core.SaveTask(failed)
	f.core.AddIntent(failed.ID, store.IntentLine{Text: "read the permit portal", Kind: store.IntentMessage, At: f.now})
	var stored []json.RawMessage
	for _, message := range []provider.Message{
		provider.UserText("the opening"),
		{Role: provider.RoleAssistant, Blocks: []provider.Block{
			{Type: provider.BlockToolUse, ToolID: "t1", ToolName: "browser", Input: json.RawMessage(`{"action":"browser.open","arguments":{"url":"https://portal.example.com"}}`)}}},
		{Role: provider.RoleUser, Blocks: []provider.Block{provider.ToolResult("t1", true, provider.Text("the page timed out"))}},
	} {
		encoded, _ := json.Marshal(message)
		stored = append(stored, encoded)
	}
	f.core.AppendMessages(failed.ID, stored)

	whole := f.call(t, "task", `{"task":1}`).Text()
	for _, want := range []string{
		"# Task 1\nrunning, in the chat Digest, created ", " A run of jobs daily-digest.\nIts work folder is " + f.layout.TaskDir(1) + ".",
		"# The owner's request\nNo words of the owner's.\n",
		"# What it started with\nSummarise the day.\n",
		"# The result\nNone yet: the task is running.\n",
		"# The conversation\nNothing beyond what it started with.",
	} {
		if !strings.Contains(whole, want) {
			t.Errorf("the run lacks %q:\n%s", want, whole)
		}
	}

	read := f.call(t, "task", `{"task":2}`).Text()
	for _, want := range []string{
		"# Task 2\nfailed, in the chat villa", "Its work folder is no longer kept.",
		"# The owner's request\n- read the permit portal\n",
		"# The result\nthe model could not be reached\n",
		`Call browser {"action":"browser.open","arguments":{"url":"https://portal.example.com"}}`,
		"Error of browser (Content read from outside)\nthe page timed out",
	} {
		if !strings.Contains(read, want) {
			t.Errorf("the failed task lacks %q:\n%s", want, read)
		}
	}
	if strings.Contains(read, "A run of") || strings.Contains(read, "the opening") {
		t.Errorf("the owner's task reads as a run, or shows its opening:\n%s", read)
	}

	lines := strings.Count(read, "\n")
	for args, want := range map[string]string{
		`{}`:                     "task needs the task's number, such as 41; tasks lists them",
		`{"task":7}`:             "there is no task 7; tasks lists them",
		`{"task":2,"offset":99}`: "task 2 reads as only " + strconv.Itoa(lines) + " lines",
	} {
		if result := f.call(t, "task", args); !result.IsError || result.Text() != want {
			t.Errorf("task %s = %q, want %q", args, result.Text(), want)
		}
	}
}

// The lists the agent reads to answer "what did you do today" keep to
// their window and their limit, newest first, and say plainly when
// nothing matches; a call that failed says why.
func TestTheTasksAndTheAuditListsKeepToTheirWindowAndLimit(t *testing.T) {
	f := newFixture(t)
	if got := f.call(t, "tasks", `{}`).Text(); got != "No tasks in that period." {
		t.Errorf("no tasks = %q", got)
	}
	if got := f.call(t, "audit", `{}`).Text(); got != "No calls match." {
		t.Errorf("no calls = %q", got)
	}

	villa, _ := f.core.EnsureChat("telegram", "1", "villa")
	for i, goal := range []string{"draw the ground floor", "draw the roof", "price the windows"} {
		task, _ := f.core.CreateTask(store.Task{ChatID: villa.ID, Kind: store.KindChat, Goal: goal, Role: "default", Created: f.now.Add(time.Duration(i-3) * time.Hour)})
		task.Status, task.Result = store.TaskDone, "Finished: "+goal+"."
		f.core.SaveTask(task)
	}
	newest := f.call(t, "tasks", `{"limit":2}`).Text()
	if strings.Count(newest, "- #") != 2 || !strings.HasPrefix(newest, "- #3 [done] chat in villa") || !strings.Contains(newest, "price the windows → Finished: price the windows.") ||
		strings.Contains(newest, "#1 ") {
		t.Errorf("tasks with limit 2 = %q", newest)
	}
	if recent := f.call(t, "tasks", `{"since_hours":1.5}`).Text(); strings.Count(recent, "- #") != 1 || !strings.Contains(recent, "#3 ") {
		t.Errorf("tasks of the last hour and a half = %q", recent)
	}

	f.audit.Append(store.Call{Time: f.now.Add(-time.Hour), TaskID: 2, Tool: "cad.export", Effect: "local", Verdict: store.VerdictAllow, DecidedBy: store.DecidedByClass,
		Error: "the plotter is offline"})
	f.audit.Append(store.Call{Time: f.now.Add(-time.Hour), TaskID: 3, Tool: "reminders.add", Effect: "local", Verdict: store.VerdictAllow, DecidedBy: store.DecidedByClassifier, OK: true})
	if failed := f.call(t, "audit", `{"task":2}`).Text(); !strings.Contains(failed, "task 2 cad.export (local) failed: the plotter is offline") || strings.Contains(failed, "reminders.add") {
		t.Errorf("the audit of task 2 = %q", failed)
	}
	if one := f.call(t, "audit", `{"verdict":"allow","limit":1}`).Text(); strings.Count(one, "\n") != 0 || !strings.HasPrefix(one, "- ") {
		t.Errorf("the audit with limit 1 = %q", one)
	}
	if none := f.call(t, "audit", `{"verdict":"block"}`).Text(); none != "No calls match." {
		t.Errorf("the blocks, with none = %q", none)
	}
}

// What the module cannot do it says, so the agent can tell the owner:
// arguments it cannot read, a spend it cannot report, a chat it cannot
// open, a request for a secret it cannot file (and then the owner is not
// asked).
func TestWhatTheModuleCannotDoItSaysAndNothingIsHalfDone(t *testing.T) {
	f := newFixture(t)
	if result := f.call(t, "tasks", `{"limit":"many"}`); !result.IsError || !strings.HasPrefix(result.Text(), "the arguments could not be read: ") {
		t.Errorf("unreadable arguments = %q", result.Text())
	}
	if result := f.call(t, "request_secret", `{"name":"portal_token","why":"to read the permit portal","target":"tool:web.fetch at:portal.example.com"}`); !result.IsError ||
		!strings.HasPrefix(result.Text(), "the request could not be filed: ") || len(f.asked) != 0 {
		t.Errorf("a request with nowhere to be filed = %q, the owner asked %v", result.Text(), f.asked)
	}

	failing := New(Options{
		Core: f.core, Audit: f.audit, Layout: f.layout,
		Budget:   func() (string, error) { return "", errors.New("the budget file is unreadable") },
		OpenChat: func(context.Context, string) (bool, error) { return false, errors.New("the channel is offline") },
		Now:      func() time.Time { return f.now },
	})
	if _, err := failing.Call(context.Background(), "spend", json.RawMessage(`{}`)); err == nil || err.Error() != "the budget file is unreadable" {
		t.Errorf("a spend that cannot be reported: %v", err)
	}
	if result, _ := failing.Call(context.Background(), "open_chat", json.RawMessage(`{"name":"Projects"}`)); !result.IsError ||
		result.Text() != "the chat could not be opened: the channel is offline" {
		t.Errorf("a chat that cannot be opened = %q", result.Text())
	}
	if entries, _ := os.ReadDir(f.layout.SecretRequests()); len(entries) != 0 {
		t.Errorf("a request was filed after all: %v", entries)
	}
}
