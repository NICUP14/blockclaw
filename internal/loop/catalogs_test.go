package loop

import (
	"strings"
	"testing"

	"blockclaw/internal/contract"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// hasTool reports whether a request offered a tool of that name.
func hasTool(call modelCall, name string) bool {
	for _, tool := range call.request.Tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

// A task that read a box's catalog hears once, appended after its
// tool results, that the box changed; it hears nothing of a box
// whose catalog it never read.
func TestOnlyATaskThatReadACatalogHearsThatItsBoxChanged(t *testing.T) {
	f := newFixture(t)
	const line = "The cad box changed."
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch call.turns() {
		case 0:
			return use("cad", `{"action":"catalog"}`)
		case 2:
			if strings.Contains(call.last(), "changed") {
				t.Errorf("a change was told before there was one: %q", call.last())
			}
			f.abilities.change("cad")
			f.abilities.change("mail") // never read: nothing to tell
			return use(toolShell, `{"cmd":"ls"}`)
		case 4:
			if !strings.Contains(call.last(), line) || strings.Contains(call.last(), "mail box") {
				t.Errorf("after the change: %q, want the line for cad alone", call.last())
			}
			return use(toolShell, `{"cmd":"ls"}`)
		case 6:
			if strings.Contains(call.last(), "changed") {
				t.Errorf("the change was told twice: %q", call.last())
			}
		}
		return say("Done.")
	}
	f.start()
	if task := f.run("draw it"); task.Status != store.TaskDone {
		t.Fatalf("task = %+v", task)
	}
	// The conversation before the line stays as it was: the line is part
	// of a later turn.
	calls := f.model.calls()
	last := calls[len(calls)-1].request.Messages
	if !strings.Contains(provider.Message{Blocks: last[4].Blocks}.Text(), line) {
		t.Errorf("the line is not in the turn after the change: %+v", last[4])
	}
}

// The tools a task began with stay its tools: a box created while it
// runs is not among them, and calling it is refused; a worker it spawns
// afterwards starts with the box's tool, and without the modules'
// skills, which are the lead's.
func TestANewBoxReachesAWorkerSpawnedAfterItNotTheRunningTask(t *testing.T) {
	f := newFixture(t)
	f.engine.Builder.Guidance = func() string { return "# notes\nSKILL OF THE NOTES MODULE" }
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.isWorker() {
			if !hasTool(call, "gis") {
				t.Error("the worker was not given the new box's tool")
			}
			if strings.Contains(call.request.System[0].Text, "SKILL OF THE NOTES MODULE") {
				t.Error("the worker's start holds the modules' skills")
			}
			return say("Plotted with gis.")
		}
		switch call.turns() {
		case 0:
			if !strings.Contains(call.request.System[0].Text, "SKILL OF THE NOTES MODULE") {
				t.Error("the task's start lacks the modules' skills")
			}
			f.mu.Lock()
			f.added = append(f.added, contract.Box{Name: "gis", Description: "Maps"})
			f.mu.Unlock()
			return use("gis", `{"action":"catalog"}`)
		case 2:
			if hasTool(call, "gis") {
				t.Error("the running task was given the new box's tool")
			}
			if !strings.Contains(call.last(), `there is no tool named "gis"`) {
				t.Errorf("calling the new box: %q", call.last())
			}
			return use(toolSpawn, `{"brief":"plot the parcels with gis"}`)
		}
		return say("Done.")
	}
	f.start()
	if task := f.run("plot the parcels"); task.Status != store.TaskDone {
		t.Fatalf("task = %+v", task)
	}
}

// The last message a task posted to the owner is kept: what a message the
// owner sends it without replying most likely answers.
func TestATasksLastMessageToTheOwnerIsKept(t *testing.T) {
	f := newFixture(t)
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.turns() == 0 {
			return use(toolReport, `{"text":"Ana works at Northwind."}`)
		}
		return say("The contact is saved.")
	}
	f.start()
	task := f.run("save Ana's contact")
	if got := f.engine.LastToOwner(task.ID); !strings.HasPrefix(got, "The contact is saved.") {
		t.Errorf("last message = %q", got)
	}
	if got := f.engine.LastToOwner(task.ID + 1); got != "" {
		t.Errorf("a task that posted nothing has %q", got)
	}
}
