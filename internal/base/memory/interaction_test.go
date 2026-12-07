package memory

// Flows between the owner, the model and memory through the module's
// public entry points: its tools, its command, its events and its thread.
// The fake kernel is hosttest; the fast model is the planner of
// organise_test.go.

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/contract"
)

// memoryCommand runs /memory as the kernel does for the owner.
func (f *fixture) memoryCommand() string {
	f.t.Helper()
	for _, command := range f.Commands() {
		if command.Name == Name {
			if !command.Chat {
				f.t.Errorf("/%s is not answered in chat", command.Name)
			}
			text, err := command.Run(context.Background(), contract.CommandRequest{})
			if err != nil {
				f.t.Fatalf("/%s: %v", command.Name, err)
			}
			return text
		}
	}
	f.t.Fatalf("memory has no command %s", Name)
	return ""
}

// shownID returns the id an entry was shown under in an organise
// question, or "" when it was not shown.
func shownID(in organiseInput, text string) string {
	for _, topic := range in.Topics {
		for _, section := range topic.Sections {
			for _, entry := range section.Entries {
				if entry.Text == text {
					return entry.ID
				}
			}
		}
	}
	return ""
}

// The same entries read differently for the two who read them: /memory
// speaks to the owner ("you said", "learned from how you use Claw"); the
// tools speak to the model, to whom "you" is itself ("the owner said",
// "learned from how the owner uses Claw"). What is stored keeps its words.
func TestTheOwnerReadsYouSaidInMemoryWhileTheModelReadsTheOwnerSaid(t *testing.T) {
	p := &planner{learn: func(learnInput) learnedEntry {
		// The model claims the owner said it; an Undo says no words.
		return learnedEntry{Text: "Reminders are not set before nine in the morning", Section: sectionAttention, Said: true}
	}}
	f, _ := newOrganising(t, p)
	f.callAs(theOwner, "save", args{"text": "Ana is the site engineer at the villa", "kind": "person", "topic": "villa"})
	f.callAs(aTask, "save", args{"text": "The villa permit was filed on 12 November", "kind": "date", "topic": "villa"})
	// The owner pressed Undo on a reminder a task set; memory learns from it.
	if answer := f.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackUndo,
		Task: contract.TaskInfo{ID: 7, Goal: "remind me about the permit at seven"}, Note: "Cancelled: #1"}); answer != "" {
		t.Errorf("memory answered the Undo with %q", answer)
	}
	f.work(context.Background())

	if raw := f.rawFile(PreferencesTopic); !strings.Contains(raw, "- Reminders are not set before nine in the morning <!-- preference; 2026-11-30; learned from how you use Claw -->") {
		t.Errorf("preferences.md = %q, want the stamp as stored", raw)
	}
	if raw := f.rawFile("villa"); !strings.Contains(raw, "<!-- person; 2026-11-30; you -->") {
		t.Errorf("villa.md = %q, want the owner's stamp as stored", raw)
	}

	owner := f.memoryCommand()
	for _, want := range []string{
		"Ana is the site engineer at the villa (person, 2026-11-30, you said)",
		"Reminders are not set before nine in the morning (preference, 2026-11-30, learned from how you use Claw)",
		"The villa permit was filed on 12 November (date, 2026-11-30, learned in task 7)",
	} {
		if !strings.Contains(owner, want) {
			t.Errorf("/memory lacks %q:\n%s", want, owner)
		}
	}
	if strings.Contains(owner, "the owner said") || strings.Contains(owner, "the owner uses Claw") {
		t.Errorf("/memory speaks of the owner to the owner:\n%s", owner)
	}

	for _, model := range []string{
		f.ok("", "recent", args{"days": 1}),
		f.ok("", "search", args{"query": "site engineer reminders permit"}),
	} {
		for _, want := range []string{
			"Ana is the site engineer at the villa (person, 2026-11-30, the owner said)",
			"Reminders are not set before nine in the morning (preference, 2026-11-30, learned from how the owner uses Claw)",
			"(date, 2026-11-30, learned in task 7)",
		} {
			if !strings.Contains(model, want) {
				t.Errorf("the model reads, lacking %q:\n%s", want, model)
			}
		}
		if strings.Contains(model, "you said") || strings.Contains(model, "how you use Claw") {
			t.Errorf("the model is told it said what the owner said:\n%s", model)
		}
	}
}

// A line forgotten without naming a topic goes from every chat's topic
// that holds it, so no chat's tasks see it any more; the owner's Undo puts
// each back in its own chat.
func TestForgettingALineDeletesItFromEveryChatAndUndoPutsItBackInEach(t *testing.T) {
	f := newFixture(t)
	f.callAs(aTask, "save", args{"text": "Gate code 4812 opens the villa's side gate", "topic": "villa"})
	f.callAs(aTask, "save", args{"text": "Gate code 4812 also opens the office yard", "topic": "office"})
	for chat, line := range map[string]string{"villa": "Gate code 4812 opens the villa's side gate", "office": "Gate code 4812 also opens the office yard"} {
		if background := f.Background(chat); !strings.Contains(background, "# Notes pinned to this chat (topic "+chat+")\n- "+line) {
			t.Fatalf("a task in %s does not start with its note:\n%s", chat, background)
		}
	}

	forgot := f.callAs(aTask, "forget", args{"text": "gate code 4812"})
	if forgot.IsError || !strings.Contains(forgot.Text(), "Forgot 2 entries") ||
		!strings.Contains(forgot.Text(), "[villa] Gate code 4812 opens the villa's side gate") ||
		!strings.Contains(forgot.Text(), "[office] Gate code 4812 also opens the office yard") {
		t.Fatalf("forget = %q", forgot.Text())
	}
	for _, chat := range []string{"villa", "office", "elsewhere"} {
		if background := f.Background(chat); strings.Contains(background, "4812") {
			t.Errorf("a task in %s still starts with the forgotten line:\n%s", chat, background)
		}
	}
	if got := f.refused("", "search", args{"query": "4812"}); !strings.Contains(got, "nothing remembered matches") {
		t.Errorf("search after forgetting = %q", got)
	}

	f.undo(forgot.Reverse)
	if got := f.rawFile("villa"); got != "# Villa\n\n- Gate code 4812 opens the villa's side gate <!-- fact; 2026-11-30; task 7 -->\n" {
		t.Errorf("villa.md after Undo = %q", got)
	}
	if got := f.rawFile("office"); got != "# Office\n\n- Gate code 4812 also opens the office yard <!-- fact; 2026-11-30; task 7 -->\n" {
		t.Errorf("office.md after Undo = %q", got)
	}
}

// Each tidy archives what it drops beside what earlier tidies archived:
// an archive only grows. The tidy is never shown an archive, the organise
// action cannot be pointed at one, and /memory counts every archived
// entry.
func TestEveryTidyAddsToTheArchiveAndNoneDeletesIt(t *testing.T) {
	const first, second, newest = "Ana's phone is 555 0101", "Ana's phone is 555 0150", "Ana's phone is 555 0199"
	p := &planner{plan: func(in organiseInput) organisePlan {
		if !in.Tidy {
			return organisePlan{}
		}
		for _, stale := range []string{first, second} {
			if id := shownID(in, stale); id != "" {
				return organisePlan{Drop: []string{id}}
			}
		}
		return organisePlan{}
	}}
	f, _ := newOrganising(t, p)
	f.writeFile("contacts", "# Contacts\n\n## People\n"+
		"- "+first+" <!-- person; 2026-09-01; task 3 -->\n"+
		"- "+second+" <!-- person; 2026-10-01; task 4 -->\n"+
		"- "+newest+" <!-- person; 2026-11-20; task 5 -->\n")
	f.reopen()
	monday := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)

	f.idle(monday)
	f.idle(monday.AddDate(0, 0, 7))
	f.idle(monday.AddDate(0, 0, 14))
	if tidies(p) != 3 {
		t.Fatalf("memory was tidied %d times in three weeks, want 3", tidies(p))
	}
	for i, in := range p.inputs {
		for _, topic := range in.Topics {
			if isArchive(topic.Topic) {
				t.Errorf("question %d showed the archive %s", i+1, topic.Topic)
			}
		}
		if i > 0 && shownID(in, first) != "" {
			t.Errorf("question %d showed an entry archived before", i+1)
		}
	}

	want := "# Contacts\n\n## People (archived 2026-11-30)\n" +
		"- " + first + " <!-- person; 2026-09-01; task 3 -->\n" +
		"- " + second + " <!-- person; 2026-10-01; task 4 -->\n"
	if got := f.archiveFile("contacts"); got != want {
		t.Errorf("the archive after three tidies =\n%s\nwant\n%s", got, want)
	}
	if got := f.rawFile("contacts"); got != "# Contacts\n\n## People\n- "+newest+" <!-- person; 2026-11-20; task 5 -->\n" {
		t.Errorf("contacts.md = %q", got)
	}
	if refused := f.callAs(aTask, "organise", args{"topics": []string{"archive/contacts"}, "tidy": true}); !refused.IsError {
		t.Errorf("organise reached an archive: %q", refused.Text())
	}
	if got := f.archiveFile("contacts"); got != want {
		t.Errorf("the archive changed after a refused organise:\n%s", got)
	}
	if got := f.memoryCommand(); !strings.Contains(got, "2 entries archived as stale by the tidy") {
		t.Errorf("/memory =\n%s", got)
	}
}

// Organising without tidy files and merges but never drops: an entry the
// plan would drop stays where it is, and nothing is archived.
func TestOrganisingWithoutTidyArchivesNothing(t *testing.T) {
	const old, newer = "Ana's phone is 555 0101", "Ana's phone is 555 0199"
	p := &planner{plan: func(in organiseInput) organisePlan {
		if in.Tidy {
			t.Errorf("an organise without tidy was asked as a tidy")
		}
		return organisePlan{Drop: []string{shownID(in, old)}}
	}}
	f, _ := newOrganising(t, p)
	f.callAs(aTask, "save", args{"text": old, "topic": "contacts", "section": "People", "kind": "person"})
	f.callAs(aTask, "save", args{"text": newer, "topic": "contacts", "section": "People", "kind": "person"})

	result := f.callAs(aTask, "organise", args{"topics": []string{"contacts"}})
	if result.IsError || strings.Contains(result.Text(), "archived") || len(result.Reverse) != 0 {
		t.Errorf("organise = %q, reverse %v; want nothing changed", result.Text(), result.Reverse)
	}
	if got := f.readFile("contacts"); got != "# Contacts\n\n## People\n- "+old+"\n- "+newer+"\n" {
		t.Errorf("contacts.md = %q", got)
	}
	if got := f.archiveFile("contacts"); got != "" {
		t.Errorf("an organise without tidy archived %q", got)
	}
}

// A chore whose line cannot be read is skipped and filed as an issue; the
// work after it is still done, and the file empties once nothing waits.
func TestAChoreThatCannotBeReadIsSkippedFiledAndTheRestDone(t *testing.T) {
	p := &planner{learn: func(learnInput) learnedEntry { return learnedEntry{} }}
	f, host := newOrganising(t, p)
	if err := os.WriteFile(filepath.Join(host.Dir(), choresFile), []byte(waitingMark+"{not json\n"), choresPerm); err != nil {
		t.Fatal(err)
	}
	f.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackNote, Task: contract.TaskInfo{ID: 3}, Note: "too long"})
	f.work(context.Background())

	problems := host.Problems()
	if len(problems) != 1 || problems[0].Where != Name || problems[0].Kind != "tool-failure" ||
		!strings.Contains(problems[0].Summary, "skipped a chore it could not read") {
		t.Errorf("problems = %+v, want the unreadable chore filed", problems)
	}
	if len(p.heard) != 1 || p.heard[0].Feedback.Note != "too long" {
		t.Errorf("the model heard %+v, want the note after the broken line", p.heard)
	}
	if got := f.choresOnDisk(); got != "" {
		t.Errorf("the chores file still holds:\n%s", got)
	}
	if !slices.Contains(Module.Commands, Name) {
		t.Errorf("Module.Commands = %v, want /%s declared", Module.Commands, Name)
	}
}
