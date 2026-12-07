package memory

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/contract"
)

// "The owner" starts with its rules, then who the owner is, the topics
// that come up most and the preferences by section; parts with nothing in
// them have no heading, and the whole stays bounded however much is saved.
func TestTheOwnerSectionPutsRulesFirstThenTheProfileBoundedWithoutEmptyHeadings(t *testing.T) {
	f, host := newOrganising(t, &planner{})
	os.WriteFile(host.Prompt(ownerPrompt), []byte("# The owner\n\nRULES for using this section."), 0o644)

	if got := f.Background(""); got != "# The owner\n\nRULES for using this section." {
		t.Errorf("with nothing remembered, the background = %q, want the rules alone", got)
	}

	f.callAs(theOwner, "save", args{"text": "The owner is Dan, a cabinet maker at Northwind", "kind": "profile"})
	f.callAs(theOwner, "save", args{"text": "Totals include VAT", "kind": "preference", "section": "Corrections"})
	for i := range 60 {
		f.callAs(theOwner, "save", args{"text": fmt.Sprintf("Offer %d is always sent as a PDF with the drawings attached", i),
			"kind": "preference", "section": "Choices"})
	}
	for _, fact := range []string{"Northwind uses an X200 edge bander", "Northwind's crew starts at 7", "Ana runs Northwind's office"} {
		f.callAs(aTask, "save", args{"text": fact, "topic": "northwind-ltd"})
	}

	background := f.Background("")
	owner, _, _ := strings.Cut(background, "# Memory topics")
	order := []string{"# The owner\n\nRULES for using this section.", "## Who they are\n- The owner is Dan, a cabinet maker at Northwind",
		"## People and projects that come up most\n- Northwind ltd (northwind-ltd)", "## Corrections\n- Totals include VAT", "## Choices\n- Offer 0"}
	at := -1
	for _, want := range order {
		next := strings.Index(owner, want)
		if next <= at {
			t.Fatalf("%q is missing or out of order in:\n%s", want, owner)
		}
		at = next
	}
	if strings.Contains(owner, "## How to write to me") || strings.Contains(owner, "## Attention") {
		t.Errorf("an empty part has a heading:\n%s", owner)
	}
	if len(owner) > 4000 || !strings.Contains(owner, "preferences more)") {
		t.Errorf("the section is %d characters and does not say what it left out:\n%s", len(owner), owner)
	}
	if !strings.HasPrefix(background, "# The owner") {
		t.Errorf("the background does not start with the owner:\n%s", background)
	}
}

// endWith plays the kernel telling memory that a task ended with these
// messages of the owner, and lets the module's thread work.
func (f *fixture) endWith(id int64, messages ...contract.OwnerMessage) {
	f.TaskEnded(context.Background(), contract.TaskEnd{ID: id, Messages: messages})
	f.work(context.Background())
}

var morning = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

// A correction after a result becomes a Corrections preference in the
// owner's words, learned in the question the task's end asks anyway.
func TestACorrectionAfterAResultBecomesACorrectionsPreferenceStampedAsTheOwners(t *testing.T) {
	p := &planner{}
	f, host := newOrganising(t, p)
	f.callAs(aTask, "save", args{"text": "The offer for the villa is 12000 EUR", "topic": "villa"})
	p.plan = func(in organiseInput) organisePlan {
		if in.Owner == nil || len(in.Owner.Messages) != 2 || in.Owner.Messages[1].Text != "the totals must include VAT" || !in.Owner.Messages[1].New {
			t.Errorf("the question was shown %+v, want the owner's two messages", in.Owner)
			return organisePlan{}
		}
		return organisePlan{Learned: []learnedEntry{{Text: "Totals include VAT", Section: "corrections", Said: true, Quote: "the totals must include VAT"}}}
	}
	f.endWith(7, contract.OwnerMessage{Text: "price the villa offer", At: morning},
		contract.OwnerMessage{Text: "the totals must include VAT", At: morning.Add(10 * time.Minute)})

	if got := f.rawFile(PreferencesTopic); !strings.Contains(got, "## Corrections\n- Totals include VAT <!-- preference; 2026-11-30; you -->") {
		t.Errorf("preferences.md = %q", got)
	}
	if asked := host.Asked(); len(asked) != 1 || asked[0] != organisePurpose {
		t.Errorf("the task's end asked %v, want the one organise question", asked)
	}
	if f.waiting(PreferencesTopic) {
		t.Error("what was learned waits for another pass")
	}
	if overview := f.overview(morning); !strings.Contains(overview, "Totals include VAT (preference, 2026-11-30, you said)") {
		t.Errorf("/memory does not show it as the owner's:\n%s", overview)
	}
}

// What memory reads off how the owner behaves, such as when they write, is
// stamped as learned, not as their words; the times of their other tasks
// are shown without their words.
func TestABehaviourPatternIsStampedAsLearned(t *testing.T) {
	p := &planner{}
	f, _ := newOrganising(t, p)
	for day := range 3 {
		at := morning.AddDate(0, 0, -3+day).Add(-2 * time.Hour)
		f.endWith(int64(10+day), contract.OwnerMessage{Text: "what came in?", At: at})
	}
	p.plan = func(in organiseInput) organisePlan {
		if in.Owner == nil || len(in.Owner.Earlier) != 3 || in.Owner.Earlier[0].Text != "" || !strings.Contains(in.Owner.Earlier[0].At, "07:00") {
			t.Errorf("the question was shown %+v, want three earlier times without words", in.Owner)
		}
		return organisePlan{Learned: []learnedEntry{{Text: "Reports reach the owner before 7 in the morning", Section: sectionAttention}}}
	}
	f.endWith(20, contract.OwnerMessage{Text: "summarise the inbox", At: morning.Add(-2 * time.Hour)},
		contract.OwnerMessage{Text: "ok", At: morning.Add(-2*time.Hour + time.Minute)})

	want := "## Attention\n- Reports reach the owner before 7 in the morning <!-- preference; 2026-11-30; learned from how you use Claw -->"
	if got := f.rawFile(PreferencesTopic); !strings.Contains(got, want) {
		t.Errorf("preferences.md = %q", got)
	}
	if got := f.ok("", "search", args{"query": "reports morning"}); !strings.Contains(got, "learned from how the owner uses Claw)") {
		t.Errorf("search does not say it was learned: %q", got)
	}
}

// A task in which the owner wrote only their request, or ends again with
// nothing new, asks nothing: there is nothing to learn.
func TestNoLearningCallWhenTheTaskHadNoOwnerMessagesBeyondTheFirst(t *testing.T) {
	p := &planner{}
	f, host := newOrganising(t, p)
	f.endWith(7, contract.OwnerMessage{Text: "price the villa offer", At: morning})
	reply := contract.OwnerMessage{Text: "shorter", At: morning.Add(time.Minute)}
	f.endWith(8, contract.OwnerMessage{Text: "summarise the offer", At: morning}, reply)
	f.endWith(8, contract.OwnerMessage{Text: "summarise the offer", At: morning}, reply)
	if asked := host.Asked(); len(asked) != 1 {
		t.Errorf("the model was asked %d times, want once: only task 8's reply is new", len(asked))
	}
}

// An answer to a question of taste lands under Choices, and the question
// it answered is shown with it; so is a yes, with what it approved.
func TestATasteAnswerLandsUnderChoices(t *testing.T) {
	p := &planner{}
	f, _ := newOrganising(t, p)
	question := "Do you want the offer as PDF or Word?"
	p.plan = func(in organiseInput) organisePlan {
		if in.Owner == nil || len(in.Owner.Messages) != 3 || in.Owner.Messages[1].Answers != question || in.Owner.Messages[1].AnsweredAfter != "5m0s" ||
			in.Owner.Messages[2].Text != "yes" || in.Owner.Messages[2].Answers != "Everything the question asks (asked in: Send it to Ana?)" {
			t.Errorf("the question was shown %+v", in.Owner)
		}
		return organisePlan{Learned: []learnedEntry{{Text: "Offers go out as PDF", Section: sectionChoices, Said: true, Quote: "PDF"}}}
	}
	f.endWith(7, contract.OwnerMessage{Text: "draft the offer", At: morning},
		contract.OwnerMessage{Text: "PDF", At: morning.Add(5 * time.Minute), Answers: question, Asked: morning},
		contract.OwnerMessage{Text: "yes", At: morning.Add(6 * time.Minute), Answers: "Everything the question asks\n(asked in: Send it to Ana?)", Asked: morning.Add(5 * time.Minute)})
	if got := f.rawFile(PreferencesTopic); !strings.Contains(got, "## Choices\n- Offers go out as PDF <!-- preference; 2026-11-30; you -->") {
		t.Errorf("preferences.md = %q", got)
	}
}

// What the model says the owner said is the owner's only when its quote is
// in a message they wrote; otherwise it is stamped as learned.
func TestALearnedEntryIsTheOwnersOnlyWhenItQuotesTheirMessage(t *testing.T) {
	p := &planner{}
	f, _ := newOrganising(t, p)
	p.plan = func(in organiseInput) organisePlan {
		return organisePlan{Learned: []learnedEntry{
			{Text: "Reports are short", Section: sectionWriting, Said: true, Quote: "keep it shorter"},
			{Text: "Duplicate feeds are removed", Section: sectionChoices, Said: true, Quote: "Remove the duplicate feeds"},
			{Text: "Prices are in EUR", Section: sectionChoices, Said: true},
		}}
	}
	f.endWith(7, contract.OwnerMessage{Text: "summarise the feeds", At: morning},
		contract.OwnerMessage{Text: "yes", At: morning.Add(time.Minute), Answers: "The plan: Remove the duplicate feeds.\n(asked in: Claw's plan: Remove the duplicate feeds.)"},
		contract.OwnerMessage{Text: "and keep it shorter", At: morning.Add(2 * time.Minute)})
	got := f.rawFile(PreferencesTopic)
	for _, want := range []string{
		"- Reports are short <!-- preference; 2026-11-30; you -->",
		"- Duplicate feeds are removed <!-- preference; 2026-11-30; learned",
		"- Prices are in EUR <!-- preference; 2026-11-30; learned",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("preferences.md lacks %q:\n%s", want, got)
		}
	}
}

// A note's preference is the owner's only when its quote is in the note.
func TestAFeedbackNotesPreferenceIsTheOwnersOnlyWhenItQuotesTheNote(t *testing.T) {
	p := &planner{}
	f, _ := newOrganising(t, p)
	p.learn = func(in learnInput) learnedEntry {
		if strings.Contains(in.Feedback.Note, "8") {
			return learnedEntry{Text: "No reminders before 8 in the morning", Section: sectionAttention, Said: true, Quote: "Never set reminders before 8"}
		}
		return learnedEntry{Text: "Mail goes to billing@example.net", Section: sectionChoices, Said: true, Quote: "always forward invoices"}
	}
	task := contract.TaskInfo{ID: 3, Goal: "remind me about the deadline"}
	f.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackNote, Task: task, Note: "Never set reminders before 8 in the morning."})
	f.work(context.Background())
	f.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackNote, Task: task, Note: "this was wrong"})
	f.work(context.Background())
	got := f.rawFile(PreferencesTopic)
	for _, want := range []string{
		"- No reminders before 8 in the morning <!-- preference; 2026-11-30; you -->",
		"- Mail goes to billing@example.net <!-- preference; 2026-11-30; learned",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("preferences.md lacks %q:\n%s", want, got)
		}
	}
}
