package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/base/internal/hosttest"
	"blockclaw/internal/contract"
)

// idle plays the kernel saying Claw is idle, at a time of the host's
// clock, and lets the module's thread work.
func (f *fixture) idle(at time.Time) {
	f.host.(*hosttest.Host).Clock = at
	f.Idle(context.Background())
	f.work(context.Background())
}

func tidies(p *planner) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for _, in := range p.inputs {
		if in.Tidy {
			count++
		}
	}
	return count
}

// Memory tidies itself when Claw is idle, at most once a week, without
// a task; what still waits to be organised is organised then too.
func TestMemoryTidiesOnIdleAtMostWeekly(t *testing.T) {
	p := &planner{}
	f, host := newOrganising(t, p)
	f.ok("", "save", args{"text": "Ana is the site engineer", "topic": "people"})
	monday := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)

	f.idle(monday)
	if p.asked() != 2 || p.inputs[0].Tidy || !p.inputs[1].Tidy {
		t.Fatalf("the first idle spell asked %d questions (%+v), want the waiting topic organised, then a tidy", p.asked(), p.inputs)
	}
	f.idle(monday.Add(time.Hour))
	f.idle(monday.AddDate(0, 0, 6))
	if tidies(p) != 1 {
		t.Errorf("memory was tidied %d times within a week", tidies(p))
	}
	f.idle(monday.AddDate(0, 0, 7))
	if tidies(p) != 2 {
		t.Errorf("a week later memory was not tidied again: %d tidies", tidies(p))
	}
	for _, purpose := range host.Asked() {
		if purpose != organisePurpose {
			t.Errorf("idle asked the model for %q", purpose)
		}
	}
	if len(host.Tasks()) != 0 {
		t.Errorf("the tidy started a task: %+v", host.Tasks())
	}
}

// Memory reads the newest of a compaction's turns that fit the input
// guard, each whole: one too big for what is left is skipped, and older
// ones still go in.
func TestBeforeCompactionMemoryReadsTheNewestTurnsThatFitEachWhole(t *testing.T) {
	p := &planner{}
	f, host := newOrganising(t, p)
	old := strings.Repeat("assistant: I read the supplier's offer and checked the prices.\n", 10)
	recent := "assistant: The oak is 520 EUR a cubic metre, delivered."
	huge := "tool result: " + strings.Repeat("measurement data ", 3000)
	host.Input = len(old) + len(turnsSeparator) + len(recent) // the two fit exactly
	var shown string
	p.keep = func(in keepInput) keepAnswer {
		shown = in.Turns
		return keepAnswer{}
	}
	f.BeforeCompaction(context.Background(), contract.Compaction{TaskID: 9, Turns: []string{old, huge, recent}})
	f.work(context.Background())
	if shown != old+turnsSeparator+recent {
		t.Errorf("memory read %.200q, want the two turns that fit, without the one too big", shown)
	}
}

// What a task's turns hold that is worth keeping is saved before they are
// compacted, with the task's source: never the owner's words, never into
// the owner's topics. It is organised when the task ends.
func TestBeforeCompactionWhatIsWorthKeepingIsSavedAsTheTask(t *testing.T) {
	p := &planner{}
	f, host := newOrganising(t, p)
	turns := strings.Repeat("assistant: I read the supplier's offer and checked the prices.\n", 10)
	p.keep = func(in keepInput) keepAnswer {
		if in.Turns != turns {
			t.Errorf("the model was shown %q", in.Turns)
		}
		var answer keepAnswer
		for _, e := range [][4]string{
			{"Elmwood Timber delivers oak at 520 EUR a cubic metre", "suppliers", "Prices", KindFact},
			{"The owner prefers Elmwood Timber", "preferences", "", KindFact},
			{"The owner likes long reports", "", "", KindPreference},
		} {
			answer.Entries = append(answer.Entries, struct {
				Text    string `json:"text"`
				Topic   string `json:"topic"`
				Section string `json:"section"`
				Kind    string `json:"kind"`
			}{e[0], e[1], e[2], e[3]})
		}
		return answer
	}

	// Short turns hold nothing worth a question.
	f.BeforeCompaction(context.Background(), contract.Compaction{TaskID: 9, Turns: []string{"user: hi"}})
	f.work(context.Background())
	if len(p.kept) != 0 {
		t.Fatalf("short turns were read: %+v", p.kept)
	}

	f.BeforeCompaction(context.Background(), contract.Compaction{TaskID: 9, Turns: []string{turns}})
	f.work(context.Background())
	if got := f.rawFile("suppliers"); got != "# Suppliers\n\n## Prices\n- Elmwood Timber delivers oak at 520 EUR a cubic metre <!-- fact; 2026-11-30; read in task 9 -->\n" {
		t.Errorf("suppliers.md = %q", got)
	}
	if got := f.rawFile("preferences") + f.rawFile("profile"); got != "" {
		t.Errorf("turns wrote into the owner's topics: %q", got)
	}
	if host.Asked()[0] != keepPurpose {
		t.Errorf("asked for %v", host.Asked())
	}
	// Any task's turns are what was read in it, never the owner's words.
	f.BeforeCompaction(context.Background(), contract.Compaction{TaskID: 7, Turns: []string{turns + " "}})
	p.keep = func(keepInput) keepAnswer {
		var answer keepAnswer
		answer.Entries = append(answer.Entries, struct {
			Text    string `json:"text"`
			Topic   string `json:"topic"`
			Section string `json:"section"`
			Kind    string `json:"kind"`
		}{"Ana checks every delivery", "suppliers", "People", KindPerson})
		return answer
	}
	f.work(context.Background())
	if got := f.rawFile("suppliers"); !strings.Contains(got, "- Ana checks every delivery <!-- person; 2026-11-30; read in task 7 -->") {
		t.Errorf("suppliers.md = %q", got)
	}
	// The task's end organises what was kept.
	f.endTask(7)
	if p.asked() != 1 {
		t.Errorf("what was kept was not organised when its task ended: %d passes", p.asked())
	}
}

// The owner's feedback, read with the recent feedback of its kind, saves a
// lasting preference under its section: as the owner's when their note
// says it, as learned when it is a pattern of reactions. Feedback that
// shows none saves nothing.
func TestFeedbackThatShowsALastingPreferenceIsSavedUnderItsSection(t *testing.T) {
	p := &planner{}
	f, _ := newOrganising(t, p)
	p.learn = func(in learnInput) learnedEntry {
		switch {
		case strings.Contains(in.Feedback.Note, "Spanish") && len(in.Earlier) == 1:
			return learnedEntry{Text: "Answers are in Spanish", Section: sectionWriting, Said: true, Quote: "not in Spanish"}
		case in.Feedback.Kind == contract.FeedbackDisliked && len(in.Earlier) == 1:
			// The model claims the owner said it; a reaction says nothing.
			return learnedEntry{Text: "Night reports are not wanted", Section: sectionAttention, Said: true, Quote: "not wanted"}
		}
		return learnedEntry{}
	}
	task := contract.TaskInfo{ID: 3, Goal: "summarise the offer"}
	give := func(feedback contract.Feedback) {
		if answer := f.Feedback(context.Background(), feedback); answer != "" {
			t.Errorf("memory answered feedback with %q", answer)
		}
		f.work(context.Background())
	}
	give(contract.Feedback{Kind: contract.FeedbackNote, Task: task, Note: "this should have been in Spanish"})
	if got := f.rawFile("preferences"); got != "" {
		t.Errorf("one complaint already made a preference: %q", got)
	}
	give(contract.Feedback{Kind: contract.FeedbackDisliked, Task: task})
	give(contract.Feedback{Kind: contract.FeedbackNote, Task: task, Note: "again not in Spanish"})
	give(contract.Feedback{Kind: contract.FeedbackDisliked, Task: task})
	got := f.rawFile("preferences")
	for _, want := range []string{
		"## How to write to me\n- Answers are in Spanish <!-- preference; 2026-11-30; you -->",
		"## Attention\n- Night reports are not wanted <!-- preference; 2026-11-30; learned from how you use Claw -->",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("preferences.md lacks %q:\n%s", want, got)
		}
	}
	if last := p.heard[2]; len(last.Earlier) != 1 || last.Earlier[0].Note != "this should have been in Spanish" || last.Feedback.Goal != "summarise the offer" {
		t.Errorf("the model was shown %+v, want the earlier issue only", last)
	}
}

// Feedback kept before the kinds were renamed is read under the names it
// has now: an old thumbs-down is an earlier disliked result, an old issue
// an earlier note.
func TestFeedbackKeptUnderTheOldKindsIsReadUnderTheNewOnes(t *testing.T) {
	p := &planner{learn: func(learnInput) learnedEntry { return learnedEntry{} }}
	f, host := newOrganising(t, p)
	old := `{"kind":"thumbs-down","date":"2026-11-01","goal":"night report"}` + "\n" +
		`{"kind":"issue","date":"2026-11-02","goal":"offer","note":"not in Spanish"}` + "\n"
	if err := os.WriteFile(filepath.Join(host.Dir(), feedbackFile), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	task := contract.TaskInfo{ID: 3, Goal: "night report"}
	f.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackDisliked, Task: task})
	f.work(context.Background())
	f.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackNote, Task: task, Note: "again"})
	f.work(context.Background())
	if len(p.heard) != 2 {
		t.Fatalf("the model heard %d pieces of feedback, want 2", len(p.heard))
	}
	for i, kind := range []string{contract.FeedbackDisliked, contract.FeedbackNote} {
		if earlier := p.heard[i].Earlier; len(earlier) != 1 || earlier[0].Kind != kind {
			t.Errorf("feedback %d was shown with %+v, want the one earlier %s", i, earlier, kind)
		}
	}
}
