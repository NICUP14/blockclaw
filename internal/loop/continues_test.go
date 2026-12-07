package loop

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// A task that continues an earlier one starts knowing which task that is,
// named as the owner knows it, counts the owner's words of that task
// beside the reply, says so under its result, and offers Undo for its own
// changes only.
func TestATaskThatContinuesAnEarlierOneCarriesItsOwnersWords(t *testing.T) {
	f := newFixture(t)
	var mu sync.Mutex
	var intents [][]string
	f.abilities.call = func(ctx context.Context, tool string, args json.RawMessage) contract.Result {
		mu.Lock()
		intents = append(intents, guard.OriginFrom(ctx).Intent)
		mu.Unlock()
		return reversible(ctx, tool, args)
	}
	var opening string
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch {
		case strings.Contains(call.first(), "and remember she closes at 17:00") && call.turns() == 0:
			mu.Lock()
			opening = call.first()
			mu.Unlock()
			return use("memory", `{"action":"memory.save","arguments":{"text":"the supplier closes at 17:00"}}`)
		case strings.Contains(call.first(), "remind me to call Ana") && call.turns() == 0:
			return use("reminders", `{"action":"reminders.add","arguments":{"text":"Call Ana","why":"the owner asked","at":"2026-12-04 09:00"}}`)
		}
		return say("Done.")
	}
	f.start()
	earlier := f.run("remind me to call Ana on Friday")
	later, err := f.engine.Submit(context.Background(), Submission{Chat: f.chat, Text: "and remember she closes at 17:00",
		ReplyingTo: "Done.", Continues: earlier.ID})
	if err != nil {
		t.Fatal(err)
	}
	f.await(later.ID, store.TaskDone)

	if stored, _ := f.core.Task(later.ID); stored.Continues != earlier.ID || stored.ChatID != earlier.ChatID {
		t.Errorf("the later task = %+v, want it linked to task %d in the same chat", stored, earlier.ID)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(opening, "The owner replies to a message of an earlier task, 'remind me to call Ana on Friday' (#1).") ||
		!strings.Contains(opening, "What they wrote in that task counts as their words here too.") {
		t.Errorf("the later task's start = %q", opening)
	}
	if len(intents) != 2 || strings.Join(intents[1], "|") != "remind me to call Ana on Friday|and remember she closes at 17:00" {
		t.Errorf("intents = %q, want the earlier task's words before the reply", intents)
	}
	// The earlier task's intent is its own.
	if own, _ := f.core.Intent(earlier.ID); len(own) != 1 {
		t.Errorf("the earlier task's intent = %q", own)
	}

	result := f.lastPost()
	if !strings.Contains(result.Text, "\n\n_Continues 'remind me to call Ana on Friday' (#1)._\n_") {
		t.Errorf("result = %q", result.Text)
	}
	if len(result.Replies) != 1 || result.Replies[0].Label != "Undo" {
		t.Fatalf("replies = %+v", result.Replies)
	}
	offer, err := f.core.Offer(strings.Split(result.Replies[0].ID, ".")[0])
	if err != nil || len(offer.Reverse) != 1 || offer.Reverse[0].Tool != "memory.forget" {
		t.Errorf("the later result's Undo = %+v, %v; want only its own change", offer.Reverse, err)
	}
}

// A task's status message shows its number, and owner-facing text names a
// task by its request's first words, quoted, and that number.
func TestATaskIsNamedByItsRequestAndNumber(t *testing.T) {
	f := newFixture(t)
	task := f.submit("check the invoices of November\nand file them")
	f.eventually("the status is posted", func() bool { return len(f.channel.Sent()) > 0 })
	if first := f.channel.Sent()[0]; !strings.HasPrefix(first.Text, "**On it (#1):** check the invoices of November") {
		t.Errorf("status = %q", first.Text)
	}
	if name := f.engine.TaskName(task); name != "'check the invoices of November' (#1)" {
		t.Errorf("name = %q", name)
	}
	if status := f.engine.StatusText(); status != "- 'check the invoices of November' (#1) queued" {
		t.Errorf("status = %q", status)
	}

	// A task a module started is named by what it is a run of, its label;
	// one without a label by the first line of its intent.
	run, err := f.engine.Submit(context.Background(), Submission{Chat: f.chat, Text: "Look for the supplier's offer.",
		Module: "jobs", Label: "supplier-offer", Intent: []string{"let me know when the offer arrives"}})
	if err != nil {
		t.Fatal(err)
	}
	if name := f.engine.TaskName(run); name != "'supplier-offer' (#2)" {
		t.Errorf("name = %q", name)
	}
	unlabelled, err := f.engine.Submit(context.Background(), Submission{Chat: f.chat, Text: "Tidy the notes.",
		Module: "memory", Intent: []string{"keep my notes tidy"}})
	if err != nil {
		t.Fatal(err)
	}
	if name := f.engine.TaskName(unlabelled); name != "'keep my notes tidy' (#3)" {
		t.Errorf("name = %q", name)
	}

	// What was passed on is named by its own words, without the heading
	// that marks it.
	passed, err := f.engine.Submit(context.Background(), Submission{Chat: f.chat, Text: "Ann: the meeting moved", Untrusted: true})
	if err != nil {
		t.Fatal(err)
	}
	if name := f.engine.TaskName(passed); name != "'Ann: the meeting moved' (#4)" {
		t.Errorf("name = %q", name)
	}
}

// A task is named by the owner's own words, never by the context lines of
// the replies they answered, which come before them in its request.
func TestATaskIsNamedByTheOwnersWordsNotTheirContext(t *testing.T) {
	f := newFixture(t)
	task, err := f.engine.Submit(context.Background(), Submission{Chat: f.chat,
		Text: "Suggested replies: Look into it\nThe owner wrote: Look into it", Words: "Look into it", ReplyingTo: "The offer arrived."})
	if err != nil {
		t.Fatal(err)
	}
	if name := f.engine.TaskName(task); name != "'Look into it' (#1)" {
		t.Errorf("name = %q", name)
	}
	long := strings.Repeat("word ", 30)
	task, _ = f.engine.Submit(context.Background(), Submission{Chat: f.chat, Text: long})
	if name := f.engine.TaskName(task); name != "'"+textutil.FirstLine(long, 100)+"' (#2)" {
		t.Errorf("a long request is cut as /status cuts it: %q", name)
	}
}
