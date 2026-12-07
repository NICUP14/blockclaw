package reminders

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/base/internal/hosttest"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
)

// Interaction tests: a reminder's whole life between the owner, Claw and
// the module, through the module's public entry points only
// (Module.Open, its tool, its command, its thread, what it adds to every
// task), with the fake kernel. What the owner sees is what was posted.

// openReminders opens the module through its contract on a fake kernel
// whose clock is 18:00 on Monday 30 November 2026, in the machine's zone,
// which is the one the module reads times in.
func openReminders(t *testing.T) (*Reminders, *hosttest.Host) {
	t.Helper()
	host := hosttest.New(t)
	host.Clock = time.Date(2026, 11, 30, 18, 0, 0, 0, time.Local)
	builtin, err := Module.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	r := builtin.(*Reminders)
	t.Cleanup(func() { r.Close() })
	return r, host
}

// set calls one of the module's actions from a task in the villa chat, as
// the agent or the quick pass does, and fails the test on a refusal.
func set(t *testing.T, r *Reminders, action, args string) contract.Result {
	t.Helper()
	ctx := guard.WithOrigin(context.Background(), guard.Origin{Chat: "villa", Intent: []string{"remind me"}})
	result, err := r.Call(ctx, action, json.RawMessage(args))
	if err != nil || result.IsError {
		t.Fatalf("%s %s = %q, %v", action, args, result.Text(), err)
	}
	return result
}

// lookAt moves the clock and lets the module's own thread
// (contract.Runner) look once for what is due: its context is already
// done, so it returns after that one look.
func lookAt(t *testing.T, r *Reminders, host *hosttest.Host, at time.Time) {
	t.Helper()
	host.Clock = at
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

func on(day, hour, minute int) time.Time {
	return time.Date(2026, 11, 30, hour, minute, 0, 0, time.Local).AddDate(0, 0, day)
}

// A reminder the owner asked for from a chat is said when due in the
// Reminders chat, buzzing, with its reason and the replies the owner
// most often gives it; every task meanwhile sees it coming, then sees it
// said and not done. Unanswered for an hour, it is said once more, never
// a third time. The owner's Done closes it.
func TestAReminderIsSaidWhenDueInRemindersAndOnceMoreIfUnanswered(t *testing.T) {
	r, host := openReminders(t)
	added := set(t, r, "add", `{"text":"Call Ana","why":"the permit is due on Friday","at":"2026-11-30 18:30"}`)
	if added.Text() != "Reminder set: #1 Mon 30 Nov 18:30: Call Ana — the permit is due on Friday" {
		t.Errorf("add = %q", added.Text())
	}
	if seen := r.Context(context.Background(), host.Now(), "office"); seen != "# Reminders (now Mon 30 Nov 18:00)\n- #1 Mon 30 Nov 18:30: Call Ana — the permit is due on Friday" {
		t.Errorf("a task sees %q", seen)
	}

	lookAt(t, r, host, on(0, 18, 29))
	if posts := host.Posts(); len(posts) != 0 {
		t.Fatalf("said early: %+v", posts)
	}
	lookAt(t, r, host, on(0, 18, 30))
	lookAt(t, r, host, on(0, 18, 31))
	posts := host.Posts()
	if len(posts) != 1 {
		t.Fatalf("posts = %+v, want the reminder said once", posts)
	}
	if said := posts[0]; said.Chat != "Reminders" || said.Text != "⏰ **Call Ana**\nthe permit is due on Friday\nMon 30 Nov 18:30" ||
		said.Level != contract.LevelUrgent || strings.Join(said.Replies, " · ") != "Done · Snooze 1 hour · Tomorrow" {
		t.Errorf("said = %+v", said)
	}
	if seen := r.Context(context.Background(), host.Now(), "office"); !strings.Contains(seen, "#1 Mon 30 Nov 18:30: Call Ana — the permit is due on Friday — said, not marked done") {
		t.Errorf("a task sees %q", seen)
	}

	lookAt(t, r, host, on(0, 19, 31))
	lookAt(t, r, host, on(0, 23, 0))
	posts = host.Posts()
	if len(posts) != 2 {
		t.Fatalf("posts = %+v, want the reminder said once more", posts)
	}
	if again := posts[1]; again.Chat != "Reminders" || again.Text != "⏰ Still open: **Call Ana**\nthe permit is due on Friday\nMon 30 Nov 18:30" ||
		again.Level != contract.LevelUrgent || strings.Join(again.Replies, " · ") != "Done · Snooze 1 hour · Tomorrow" {
		t.Errorf("said again = %+v", again)
	}

	// It is described as it is now: done, not "said, not marked done".
	if done := set(t, r, "done", `{"id":1}`); done.Text() != "Marked done: #1 Mon 30 Nov 18:30: Call Ana — the permit is due on Friday" {
		t.Errorf("done = %q", done.Text())
	}
	if seen := r.Context(context.Background(), host.Now(), "office"); seen != "" {
		t.Errorf("after Done a task sees %q", seen)
	}
	if answer, _ := r.Commands()[0].Run(context.Background(), contract.CommandRequest{}); answer != "No reminders are set." {
		t.Errorf("/reminders = %q", answer)
	}
	lookAt(t, r, host, on(1, 9, 0))
	if posts := host.Posts(); len(posts) != 2 {
		t.Errorf("a reminder marked done was said again: %+v", posts)
	}
}

// The replies under a said reminder do what they say: "Snooze 1 hour"
// says it again an hour later, as due, in the chat it was set for;
// "Tomorrow" moves it to tomorrow morning.
func TestTheRepliesUnderASaidReminderSnoozeItOrMoveItToTomorrow(t *testing.T) {
	r, host := openReminders(t)
	set(t, r, "add", `{"text":"Call the bank","why":"the transfer limit ends today","at":"2026-11-30 18:30","chat":"Office"}`)
	lookAt(t, r, host, on(0, 18, 30))

	host.Clock = on(0, 18, 31)
	if snoozed := set(t, r, "snooze", `{"id":1,"minutes":60}`); snoozed.Text() != "Snoozed: #1 Mon 30 Nov 19:31: Call the bank — the transfer limit ends today" {
		t.Errorf("snooze = %q", snoozed.Text())
	}
	lookAt(t, r, host, on(0, 19, 30))
	lookAt(t, r, host, on(0, 19, 31))
	posts := host.Posts()
	if len(posts) != 2 || posts[1].Chat != "Office" || posts[1].Text != "⏰ **Call the bank**\nthe transfer limit ends today\nMon 30 Nov 19:31" {
		t.Fatalf("posts = %+v, want it said again at 19:31 in Office", posts)
	}

	host.Clock = on(0, 19, 32)
	if tomorrow := set(t, r, "snooze", `{"id":1,"until":"2026-12-01"}`); tomorrow.Text() != "Snoozed: #1 Tue 1 Dec 09:00: Call the bank — the transfer limit ends today" {
		t.Errorf("tomorrow = %q", tomorrow.Text())
	}
	lookAt(t, r, host, on(0, 20, 32)) // no "still open" for one moved on
	lookAt(t, r, host, on(1, 9, 0))
	posts = host.Posts()
	if len(posts) != 3 || posts[2].Text != "⏰ **Call the bank**\nthe transfer limit ends today\nTue 1 Dec 09:00" {
		t.Errorf("posts = %+v, want it said again tomorrow morning", posts)
	}
}

// A repeating reminder said by the module's thread is followed by its
// next occurrence, which tasks see coming, while the one said stays open
// until it is marked done.
func TestARepeatingReminderSaidIsFollowedByItsNext(t *testing.T) {
	r, host := openReminders(t)
	set(t, r, "add", `{"text":"Weekly site report","why":"the client reads it on Monday","at":"2026-12-04 16:00","repeat":"weekly"}`)
	lookAt(t, r, host, time.Date(2026, 12, 4, 16, 0, 0, 0, time.Local))
	if posts := host.Posts(); len(posts) != 1 || !strings.HasPrefix(posts[0].Text, "⏰ **Weekly site report**") {
		t.Fatalf("posts = %+v", posts)
	}
	seen := r.Context(context.Background(), host.Now(), "office")
	for _, want := range []string{
		"#1 Fri 4 Dec 16:00: Weekly site report — the client reads it on Monday (weekly) — said, not marked done",
		"#2 Fri 11 Dec 16:00: Weekly site report — the client reads it on Monday (weekly)",
	} {
		if !strings.Contains(seen, want) {
			t.Errorf("a task does not see %q:\n%s", want, seen)
		}
	}
	set(t, r, "done", `{"id":1}`)
	if listed := set(t, r, "list", `{}`).Text(); listed != "- #2 Fri 11 Dec 16:00: Weekly site report — the client reads it on Monday (weekly)" {
		t.Errorf("list = %q", listed)
	}
}

// /reminders lists the coming month and counts what is later; the
// owner's settings file sets how far ahead /reminders and the tasks look.
func TestTheRemindersCommandListsTheComingMonthAndCountsTheRest(t *testing.T) {
	r, host := openReminders(t)
	set(t, r, "add", `{"text":"Call Ana","why":"the permit is due on Friday","at":"2026-12-02 09:00"}`)
	set(t, r, "add", `{"text":"Pay the rent","why":"it is due on the 20th","at":"2026-12-20 09:00"}`)
	set(t, r, "add", `{"text":"Renew the passport","why":"it runs out in March","at":"2027-01-29"}`)
	command := r.Commands()[0]
	if command.Name != "reminders" || !command.Chat {
		t.Fatalf("command = %+v", command)
	}
	answer, err := command.Run(context.Background(), contract.CommandRequest{})
	want := "**Reminders**, the next 30 days:\n- #1 Wed 2 Dec 09:00: Call Ana — the permit is due on Friday\n" +
		"- #2 Sun 20 Dec 09:00: Pay the rent — it is due on the 20th\nand 1 later."
	if err != nil || answer != want {
		t.Errorf("/reminders =\n%s\nwant\n%s", answer, want)
	}

	host.WriteSettings(t, "ahead:\n  overview: 7\n  tasks: 1\n")
	answer, _ = command.Run(context.Background(), contract.CommandRequest{})
	if want := "**Reminders**, the next 7 days:\n- #1 Wed 2 Dec 09:00: Call Ana — the permit is due on Friday\nand 2 later."; answer != want {
		t.Errorf("/reminders with overview 7 =\n%s\nwant\n%s", answer, want)
	}
	if seen := r.Context(context.Background(), host.Now(), "office"); seen != "" {
		t.Errorf("with tasks 1, a task sees %q", seen)
	}
}
