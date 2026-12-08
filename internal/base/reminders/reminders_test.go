package reminders

import (
	"blockclaw/internal/contract"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/base/internal/hosttest"
	"blockclaw/internal/guard"
	"blockclaw/internal/settings"
)

// The tests run in a fixed zone with a clock they move by hand.
var zone = time.FixedZone("EST", -5*60*60)

type fixture struct {
	r   *Reminders
	now time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{now: time.Date(2026, 11, 30, 18, 0, 0, 0, zone)} // a Monday
	r, err := Open(filepath.Join(t.TempDir(), "reminders.db"), Options{Now: func() time.Time { return f.now }, Location: zone})
	if err != nil {
		t.Fatal(err)
	}
	r.config = settings.Open("", Defaults(), nil)
	t.Cleanup(func() { r.Close() })
	f.r = r
	return f
}

func (f *fixture) call(t *testing.T, tool, args string) contract.Result {
	t.Helper()
	ctx := guard.WithOrigin(context.Background(), guard.Origin{Chat: "villa"})
	result, err := f.r.Call(ctx, tool, json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return result
}

// run executes reverse calls the way the kernel's Undo button does.
func (f *fixture) run(t *testing.T, calls []contract.Call) {
	t.Helper()
	for _, call := range calls {
		tool := strings.TrimPrefix(call.Tool, Name+".")
		if result := f.call(t, tool, string(call.Args)); result.IsError {
			t.Fatalf("%s failed: %s", call.Tool, result.Text())
		}
	}
}

func (f *fixture) due(t *testing.T) []announcement {
	t.Helper()
	due, err := f.r.due(f.now)
	if err != nil {
		t.Fatal(err)
	}
	return due
}

func TestAReminderIsSetForALocalTimeAndConfirmedWithItsWeekday(t *testing.T) {
	f := newFixture(t)
	result := f.call(t, "add", `{"text":"Call Ana about the permit","why":"the owner asked","at":"2026-12-04 09:00"}`)
	if result.IsError || result.Text() != "Reminder set: #1 Fri 4 Dec 09:00: Call Ana about the permit — the owner asked" {
		t.Fatalf("add = %q", result.Text())
	}
	// A date alone is the morning; another year shows its year.
	if got := f.call(t, "add", `{"text":"Renew the insurance","why":"the owner asked","at":"2027-01-15"}`).Text(); got != "Reminder set: #2 Fri 15 Jan 2027 09:00: Renew the insurance — the owner asked" {
		t.Errorf("add with a date = %q", got)
	}
	// The same reminder at the same time, in other words, is not set twice.
	if got := f.call(t, "add", `{"text":"call ana  about the PERMIT","why":"the owner asked","at":"2026-12-04T09:00"}`).Text(); !strings.HasPrefix(got, "Already set: #1") {
		t.Errorf("a duplicate = %q", got)
	}

	for args, want := range map[string]string{
		`{"text":"x","why":"the owner asked","at":"2026-11-29 09:00"}`:                  "is in the past",
		`{"text":"x","why":"the owner asked","at":"Friday morning"}`:                    "is not a time",
		`{"text":"x","why":"the owner asked","at":"2026-12-04 09:00","repeat":"often"}`: "must be daily, weekly, monthly or yearly",
		`{"text":"   ","why":"the owner asked","at":"2026-12-04 09:00"}`:                "holds no words",
		`{"text":"Call Ana","why":"  ","at":"2026-12-04 09:00"}`:                        "why holds no words",
		`{"text":"Call Ana","at":"2026-12-04 09:00"}`:                                   "why holds no words",
	} {
		if result := f.call(t, "add", args); !result.IsError || !strings.Contains(result.Text(), want) {
			t.Errorf("add %s = %q, want it refused with %q", args, result.Text(), want)
		}
	}
}

func TestEveryChangeSaysHowToUndoIt(t *testing.T) {
	f := newFixture(t)

	added := f.call(t, "add", `{"text":"Pay the electricity bill","why":"the owner asked","at":"2026-12-13 09:00"}`)
	f.run(t, added.Reverse)
	if got := f.call(t, "list", `{"days":30}`).Text(); !strings.Contains(got, "No reminders") {
		t.Errorf("undoing add left: %s", got)
	}

	f.call(t, "reopen", `{"id":1}`)
	snoozed := f.call(t, "snooze", `{"id":1,"until":"2026-12-14 18:30"}`)
	if !strings.Contains(snoozed.Text(), "Mon 14 Dec 18:30") {
		t.Errorf("snooze = %q", snoozed.Text())
	}
	f.run(t, snoozed.Reverse)
	if got := f.call(t, "list", `{"days":30}`).Text(); !strings.Contains(got, "#1 Sun 13 Dec 09:00") {
		t.Errorf("undoing a snooze did not restore the time: %s", got)
	}

	done := f.call(t, "done", `{"id":1}`)
	f.run(t, done.Reverse)
	if got := f.call(t, "list", `{"days":30}`).Text(); !strings.Contains(got, "#1 Sun 13 Dec") {
		t.Errorf("undoing done did not bring it back: %s", got)
	}

	// A read changes nothing and has nothing to undo.
	if listed := f.call(t, "list", `{}`); len(listed.Reverse) != 0 {
		t.Errorf("list returned reverse calls: %v", listed.Reverse)
	}
	if missing := f.call(t, "done", `{"id":99}`); !missing.IsError || !strings.Contains(missing.Text(), "no reminder #99") {
		t.Errorf("an unknown id: %q", missing.Text())
	}
}

// A reminder set without a chat is said in Reminders, not in the chat it
// was set from; one set with a chat is said there.
func TestAReminderIsSaidInRemindersUnlessItNamesAChat(t *testing.T) {
	f := newFixture(t)
	f.call(t, "add", `{"text":"Call Ana","why":"the owner asked","at":"2026-11-30 18:30"}`)
	f.call(t, "add", `{"text":"Water the plants","why":"the owner asked","at":"2026-11-30 18:30","chat":"Garden"}`)
	f.now = f.now.Add(30 * time.Minute)
	chats := map[string]string{}
	for _, said := range f.due(t) {
		chats[strings.SplitN(said.text, "\n", 2)[0]] = said.chat
	}
	if got := chats["⏰ **Call Ana**"]; got != "Reminders" {
		t.Errorf("a reminder without a chat is said in %q, want Reminders", got)
	}
	if got := chats["⏰ **Water the plants**"]; got != "Garden" {
		t.Errorf("a reminder with a chat is said in %q, want Garden", got)
	}
}

func TestADueReminderIsSaidWithRepliesAndOnceMoreIfUnanswered(t *testing.T) {
	f := newFixture(t)
	f.call(t, "add", `{"text":"Call Ana","why":"the owner asked","at":"2026-11-30 18:30"}`)
	if due := f.due(t); len(due) != 0 {
		t.Fatalf("a reminder was due early: %+v", due)
	}

	f.now = f.now.Add(30 * time.Minute)
	due := f.due(t)
	if len(due) != 1 {
		t.Fatalf("due = %+v", due)
	}
	said := due[0]
	if said.text != "⏰ **Call Ana**\nthe owner asked\nMon 30 Nov 18:30" || said.chat != "Reminders" {
		t.Errorf("announcement = %+v", said)
	}
	if strings.Join(said.replies, ",") != "Done,Snooze 1 hour,Tomorrow" {
		t.Errorf("replies = %v", said.replies)
	}
	if err := f.r.announced(said.id, f.now); err != nil {
		t.Fatal(err)
	}
	if again := f.due(t); len(again) != 0 {
		t.Errorf("a reminder already said was due again at once: %+v", again)
	}

	// Unanswered for an hour: said once more, then never again.
	f.now = f.now.Add(61 * time.Minute)
	again := f.due(t)
	if len(again) != 1 || !strings.HasPrefix(again[0].text, "⏰ Still open: **Call Ana**") {
		t.Fatalf("the second time = %+v", again)
	}
	f.r.announced(again[0].id, f.now)
	f.now = f.now.Add(5 * time.Hour)
	if third := f.due(t); len(third) != 0 {
		t.Errorf("said a third time: %+v", third)
	}
	// It stays open until it is marked done.
	if got := f.call(t, "list", `{}`).Text(); !strings.Contains(got, "said, not marked done") {
		t.Errorf("list = %s", got)
	}
	f.call(t, "done", `{"id":1}`)
	if got := f.call(t, "list", `{}`).Text(); !strings.Contains(got, "No reminders") {
		t.Errorf("after Done: %s", got)
	}
}

func TestAReminderMissedWhileTheMachineWasOffIsSaidLate(t *testing.T) {
	f := newFixture(t)
	f.call(t, "add", `{"text":"Take the bins out","why":"the owner asked","at":"2026-11-30 20:00"}`)
	f.now = time.Date(2026, 12, 1, 7, 15, 0, 0, zone)
	due := f.due(t)
	if len(due) != 1 || due[0].text != "⏰ **Take the bins out**\nthe owner asked\nThis was due Mon 30 Nov 20:00; I could not say it then." {
		t.Errorf("late = %+v", due)
	}
}

func TestARepeatingReminderSchedulesItsNextOccurrence(t *testing.T) {
	f := newFixture(t)
	f.call(t, "add", `{"text":"Weekly site report","why":"the owner asked","at":"2026-12-04 16:00","repeat":"weekly"}`)

	// Off for more than a week: the next occurrence is the first one to
	// come, not the ones missed.
	f.now = time.Date(2026, 12, 12, 10, 0, 0, 0, zone)
	due := f.due(t)
	if len(due) != 1 {
		t.Fatalf("due = %+v", due)
	}
	f.r.announced(due[0].id, f.now)
	if got := f.call(t, "list", `{"days":10}`).Text(); !strings.Contains(got, "#2 Fri 18 Dec 16:00: Weekly site report — the owner asked (weekly)") {
		t.Errorf("the next occurrence: %s", got)
	}
}

func TestTasksAndTheOwnerSeeWhatIsComing(t *testing.T) {
	f := newFixture(t)
	if got := f.r.Context(context.Background(), f.now, "villa"); got != "" {
		t.Errorf("context without reminders = %q", got)
	}
	if got := f.r.overview(f.now); got != "No reminders are set." {
		t.Errorf("overview = %q", got)
	}
	f.call(t, "add", `{"text":"Call Ana","why":"the owner asked","at":"2026-12-02 09:00"}`)
	f.call(t, "add", `{"text":"Pay rent","why":"the owner asked","at":"2026-12-20 09:00"}`)
	f.call(t, "add", `{"text":"Renew passport","why":"the owner asked","at":"2027-06-01 09:00"}`)

	context := f.r.Context(context.Background(), f.now, "anything")
	if !strings.Contains(context, "# Reminders (now Mon 30 Nov 18:00)") || !strings.Contains(context, "#1 Wed 2 Dec 09:00: Call Ana") ||
		strings.Contains(context, "Pay rent") {
		t.Errorf("context = %q", context)
	}
	overview := f.r.overview(f.now)
	if !strings.Contains(overview, "Call Ana") || !strings.Contains(overview, "Pay rent") || !strings.Contains(overview, "Renew passport") {
		t.Errorf("overview = %q", overview)
	}
}

func TestToolsDeclareTheirEffects(t *testing.T) {
	f := newFixture(t)
	for _, tool := range f.r.Tools() {
		want := guard.Local
		if tool.Name == "list" {
			want = guard.Read
		}
		if tool.Effect != want {
			t.Errorf("%s: effect %s, want %s", tool.Name, tool.Effect, want)
		}
	}
	var _ contract.Runner = f.r
	var _ contract.Contextual = f.r
	var _ contract.Commander = f.r
	var _ contract.Closer = f.r
}

func TestTheModuleSaysDueRemindersThroughItsHost(t *testing.T) {
	host := hosttest.New(t)
	// The module reads times in the machine's zone, so the clock is set in it.
	host.Clock = time.Date(2026, 11, 30, 18, 0, 0, 0, time.Local)
	opened, err := open(host)
	if err != nil {
		t.Fatal(err)
	}
	r := opened.(*Reminders)
	defer r.Close()
	ctx := guard.WithOrigin(context.Background(), guard.Origin{Chat: "villa"})
	r.Call(ctx, "add", json.RawMessage(`{"text":"Call Ana","why":"the owner asked","at":"2026-11-30 18:30"}`))

	// A post that fails is tried again; one that works is not repeated.
	host.Clock = host.Clock.Add(31 * time.Minute)
	host.FailPost = errors.New("offline")
	r.sayDue(context.Background())
	host.FailPost = nil
	r.sayDue(context.Background())
	r.sayDue(context.Background())
	posts := host.Posts()
	if len(posts) != 1 || !strings.Contains(posts[0].Text, "Call Ana") || posts[0].Level != contract.LevelUrgent || posts[0].Chat != "Reminders" || len(posts[0].Replies) != 3 {
		t.Errorf("posts = %+v", posts)
	}

	command := r.Commands()[0]
	if answer, _ := command.Run(context.Background(), contract.CommandRequest{}); command.Name != "reminders" || !strings.Contains(answer, "Call Ana") {
		t.Errorf("/reminders = %q", answer)
	}
}

func TestTheSettingsFileChangesTheTimingsWithoutARestart(t *testing.T) {
	host := hosttest.New(t)
	host.Clock = time.Date(2026, 11, 30, 18, 0, 0, 0, time.Local)
	opened, err := open(host)
	if err != nil {
		t.Fatal(err)
	}
	r := opened.(*Reminders)
	defer r.Close()
	ctx := guard.WithOrigin(context.Background(), guard.Origin{Chat: "villa"})

	host.WriteSettings(t, "morning_hour: 7\nlater: 30m\n")
	if result, _ := r.Call(ctx, "add", json.RawMessage(`{"text":"Call Ana","why":"the owner asked","at":"2026-12-01"}`)); !strings.Contains(result.Text(), "07:00") {
		t.Errorf("a date alone with morning_hour 7: %s", result.Text())
	}
	host.Clock = time.Date(2026, 12, 1, 7, 0, 0, 0, time.Local)
	r.sayDue(context.Background())
	if posts := host.Posts(); len(posts) != 1 || posts[0].Replies[1] != "Snooze 30 minutes" {
		t.Errorf("posts = %+v", posts)
	}

	host.WriteSettings(t, "morning_hour: 25\n")
	if result, _ := r.Call(ctx, "add", json.RawMessage(`{"text":"Water the plants","why":"the owner asked","at":"2026-12-02"}`)); !strings.Contains(result.Text(), "07:00") {
		t.Errorf("a bad file replaced the last good settings: %s", result.Text())
	}
	if health := strings.Join(r.Health(context.Background()), "\n"); !strings.Contains(health, "morning_hour is 25; it must be at most 23") {
		t.Errorf("health = %q", health)
	}
}

func TestTheShippedSettingsAreTheDefaults(t *testing.T) {
	data, err := os.ReadFile("../../../etc/reminders/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Same(data, Defaults()); err != nil {
		t.Error(err)
	}
}

func TestAReminderIsNamedByItsTextAsWellAsItsNumber(t *testing.T) {
	f := newFixture(t)
	f.call(t, "add", `{"text":"Call Ana about the permit","why":"the owner asked","at":"2026-12-04 09:00"}`)
	f.call(t, "add", `{"text":"Call the bank","why":"the owner asked","at":"2026-12-05 09:00"}`)
	if got := f.call(t, "done", `{"text":"ana about the PERMIT"}`); got.IsError || !strings.HasPrefix(got.Text(), "Marked done: #1") {
		t.Fatalf("done by text = %q", got.Text())
	}
	// Words that fit more than one open reminder are refused with the list.
	f.call(t, "add", `{"text":"Call the plumber","why":"the owner asked","at":"2026-12-06 09:00"}`)
	if got := f.call(t, "cancel", `{"text":"call"}`); !got.IsError || !strings.Contains(got.Text(), "#2") || !strings.Contains(got.Text(), "#3") {
		t.Errorf("an ambiguous name = %q", got.Text())
	}
	// Reopening looks among the reminders that are closed.
	if got := f.call(t, "reopen", `{"text":"permit"}`); got.IsError || !strings.HasPrefix(got.Text(), "Reopened: #1") {
		t.Errorf("reopen by text = %q", got.Text())
	}
	if got := f.call(t, "snooze", `{"text":"dentist","minutes":10}`); !got.IsError || !strings.Contains(got.Text(), "list shows") {
		t.Errorf("an unknown name = %q", got.Text())
	}
}
