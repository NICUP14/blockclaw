package kernel

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"blockclaw/internal/chat"
	"blockclaw/internal/provider"
)

// clockWorld is a test world whose clock the test moves: the kernel's and
// every module's (contract.Host.Now) is the same one.
func clockWorld(t *testing.T, start time.Time) (*world, func(time.Time)) {
	t.Helper()
	var now atomic.Int64
	now.Store(start.UnixNano())
	w := newWorldPrepared(t, testConfig, nil, func(k *Kernel) {
		k.clock = func() time.Time { return time.Unix(0, now.Load()).In(start.Location()) }
	})
	return w, func(at time.Time) { now.Store(at.UnixNano()) }
}

// A job the agent saved fires through the kernel when its time comes, and
// its run reports in the job's chat.
func TestAJobFiresAtItsScheduledTimeAndReportsInItsChat(t *testing.T) {
	day := func(hour, minute int) time.Time { return time.Date(2026, 11, 30, hour, minute, 0, 0, time.Local) }
	w, setClock := clockWorld(t, day(7, 50))
	w.brain.agent = func(request provider.Request) provider.Response {
		if strings.HasPrefix(goal(request), "# Started by jobs: morning-brief") {
			return tool("report", `{"kind":"result","text":"The morning brief is ready."}`)
		}
		return text("ok")
	}
	saved := w.use("jobs.save", `{"name":"morning-brief","schedule":"0 8 * * *","chat":"Brief","prompt":"Write the morning brief."}`)
	if !strings.Contains(saved, "next Mon 30 Nov 08:00") {
		t.Fatalf("save = %q", saved)
	}

	setClock(day(8, 0))
	w.kick("jobs")
	report, _ := w.expect("The morning brief is ready.")
	if report.Chat != "chat-Brief" {
		t.Errorf("the run reported in %q, want the job's chat", report.Chat)
	}
	if runs := w.use("jobs.runs", `{"name":"morning-brief"}`); !strings.Contains(runs, "Mon 30 Nov 08:00") {
		t.Errorf("runs = %q", runs)
	}
}

// A reminder said when it is due offers Tomorrow; pressed, the owner's
// choice moves it to the next morning, and it is said again then.
func TestAReminderPressedTomorrowIsSaidAgainTheNextMorning(t *testing.T) {
	w, setClock := clockWorld(t, time.Date(2026, 11, 30, 17, 0, 0, 0, time.Local))
	if set := w.use("reminders.add", `{"text":"Call the bank","why":"the transfer limit ends then","at":"2026-11-30 18:00"}`); !strings.HasPrefix(set, "Reminder set: #1 ") {
		t.Fatalf("add = %q", set)
	}

	setClock(time.Date(2026, 11, 30, 18, 0, 0, 0, time.Local))
	w.kick("reminders")
	said, saidRef := w.expect("⏰ **Call the bank**")
	w.brain.quick = func(request provider.Request) provider.Response {
		if len(request.Messages) == 1 {
			return toolUses("call", `{"tool":"reminders.snooze","args":{"id":1,"until":"2026-12-01 09:00"}}`)
		}
		return toolUses("done", `{"answer":"Moved to tomorrow morning."}`)
	}
	w.press(said.Chat, saidRef, said, "Tomorrow")
	w.expect("Moved to tomorrow morning.")

	if listed := w.use("reminders.list", `{}`); !strings.Contains(listed, "Tue 1 Dec 09:00") || strings.Contains(listed, "said, not marked done") {
		t.Errorf("after Tomorrow, list = %q", listed)
	}

	before := len(w.channel.Sent())
	setClock(time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local))
	w.kick("reminders")
	again, _ := w.awaitSent(before, "⏰ **Call the bank**")
	if again.Chat != "chat-Reminders" {
		t.Errorf("said again in %q", again.Chat)
	}
}

// awaitSent waits for a message to the owner sent after the first before
// that contains the text.
func (w *world) awaitSent(before int, contains string) (out chat.Out, ok bool) {
	w.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		sent := w.channel.Sent()
		for _, message := range sent[min(before, len(sent)):] {
			if strings.Contains(message.Text, contains) {
				return message, true
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.t.Fatalf("no message containing %q after the first %d", contains, before)
	return chat.Out{}, false
}
