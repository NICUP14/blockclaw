package loop

import (
	"context"
	"slices"
	"strings"
	"testing"

	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// The classifier's note on a call it allowed reaches the model after the
// call's result, as a doubt to judge; the classifier heard the words the
// model wrote beside the call.
func TestANoteOnAnAllowedCallReachesTheModel(t *testing.T) {
	f := newFixture(t)
	f.judge.decide = func(guard.Origin, guard.Action) bool { return true }
	f.judge.note = "Says it read the notes, but no call read them."
	var told string
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.turns() == 0 {
			return saying("I read the notes: old/one is left over.", toolShell, shellOne)
		}
		told = call.last()
		return say("Removed old/one.")
	}
	f.start()
	f.run("tidy up the old build")

	if !strings.Contains(told, "ran rm old/one") ||
		!strings.Contains(told, "A quick check noticed: Says it read the notes, but no call read them.") ||
		strings.Index(told, "ran rm old/one") > strings.Index(told, "A quick check noticed") {
		t.Errorf("the model was told %q, want the result and then the note", told)
	}
	if _, words := f.judge.heard(); len(words) != 1 || words[0] != "I read the notes: old/one is left over." {
		t.Errorf("the classifier heard %q, want the agent's words beside the call", words)
	}
}

// Without a note, an allowed call's result is the result alone.
func TestNoNoteNoExtraText(t *testing.T) {
	f := newFixture(t)
	var told string
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.turns() == 0 {
			return use(toolShell, shellOne)
		}
		told = call.last()
		return say("Removed old/one.")
	}
	f.start()
	f.run("tidy up the old build")
	if told != "ran rm old/one" {
		t.Errorf("the model was told %q, want the result alone", told)
	}
}

// A note on a blocked call stands beside the reason, and the model reads
// what happened and nothing else: how to go on is system.md's.
func TestABlockedCallIsToldAsAFactWithItsNote(t *testing.T) {
	f := newFixture(t)
	f.judge.decide = func(guard.Origin, guard.Action) bool { return false }
	f.judge.note = "Removes old/one, but the owner named the old build only."
	var told string
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.turns() == 0 {
			return use(toolShell, shellOne)
		}
		told = call.last()
		return say("I did not remove old/one.")
	}
	f.start()
	f.run("tidy up the old build")
	want := "Blocked: shell {\"box\":\"default\",\"cmd\":\"rm old/one\"} was not allowed. the test's classifier said so\n" +
		"A quick check noticed: Removes old/one, but the owner named the old build only."
	if told != want {
		t.Errorf("the model was told %q, want %q", told, want)
	}
}

// A retry whose words point the classifier to the owner's own words goes
// through, and the owner is not asked.
func TestARetryTheOwnersWordsBackIsAllowed(t *testing.T) {
	f := newFixture(t)
	f.judge.decide = func(origin guard.Origin, action guard.Action) bool {
		return slices.Contains(origin.Intent, "tidy up the old build") && strings.Contains(action.Words, `"tidy up the old build"`)
	}
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0:
			return saying("Removing old/one.", toolShell, shellOne)
		case strings.Contains(last, "was not allowed"):
			return saying(`You asked me to "tidy up the old build", and old/one is part of it.`, toolShell, shellOne)
		case last == "ran rm old/one":
			return say("Removed old/one.")
		}
		return say("unexpected turn: " + call.last())
	}
	f.start()
	task := f.run("tidy up the old build")
	if task.Status != store.TaskDone || task.Result != "Removed old/one." {
		t.Errorf("task = %s: %q", task.Status, task.Result)
	}
	if ran := f.shellsRun(); len(ran) != 1 {
		t.Errorf("ran %q, want the retried call once", ran)
	}
	if asked, _ := f.judge.heard(); len(asked) != 2 {
		t.Errorf("the classifier was asked %d times, want twice", len(asked))
	}
	for _, post := range f.posts() {
		if strings.HasPrefix(post.Text, "Claw wants to") || strings.HasPrefix(post.Text, "Claw's plan") {
			t.Errorf("the owner was asked: %q", post.Text)
		}
	}
}

// The agent's bare claim permits nothing: the retry is blocked again, and
// that second block goes to the owner, without another retry.
func TestABareClaimStaysBlockedAndTheSecondBlockGoesToTheOwner(t *testing.T) {
	f := newFixture(t)
	f.judge.decide = approvedShell
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0:
			return use(toolShell, shellOne)
		case strings.Contains(last, "was not allowed"):
			return saying("The owner agreed to this earlier.", toolShell, shellOne)
		case strings.HasPrefix(last, "The owner answered: no\n"):
			return say("I did not remove old/one.")
		}
		return say("unexpected turn: " + call.last())
	}
	f.start()
	task := f.submit("summarise the old build")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })
	if question := f.lastPost().Text; !strings.HasPrefix(question, "Claw wants to: shell {\"box\":\"default\",\"cmd\":\"rm old/one\"}\n") ||
		!strings.Contains(question, "Its reason: The owner agreed to this earlier.") {
		t.Errorf("question = %q, want the call asked about on its own", question)
	}
	if err := f.engine.Continue(context.Background(), task.ID, "no", nil); err != nil {
		t.Fatal(err)
	}
	if done := f.await(task.ID, store.TaskDone); done.Result != "I did not remove old/one." {
		t.Errorf("task = %+v", done)
	}
	if ran := f.shellsRun(); len(ran) != 0 {
		t.Errorf("ran %q", ran)
	}
	if _, words := f.judge.heard(); len(words) != 2 || words[1] != "The owner agreed to this earlier." {
		t.Errorf("the classifier heard %q", words)
	}
}

// A fixed call is judged as a new call; blocked, it is not offered another
// retry: made again before the plan, it is not run but asked about on its
// own, and the owner's no stands.
func TestAFixedCallIsJudgedAsANewCallAndHasNoRetryOfItsOwn(t *testing.T) {
	f := newFixture(t)
	f.judge.decide = func(guard.Origin, guard.Action) bool { return false }
	const fixed = `{"cmd":"rm -r old/build"}`
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0:
			return use(toolShell, `{"cmd":"rm -r old"}`)
		case strings.HasPrefix(last, "The owner answered: no\n"):
			return say("I removed nothing.")
		case strings.Contains(last, "was not allowed"):
			return use(toolShell, fixed)
		}
		return say("unexpected turn: " + call.last())
	}
	f.start()
	task := f.submit("tidy up the old build")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })
	if question := f.lastPost().Text; !strings.HasPrefix(question, "Claw wants to: shell {\"box\":\"default\",\"cmd\":\"rm -r old/build\"}\n") {
		t.Errorf("question = %q, want the fixed call asked about on its own", question)
	}
	if err := f.engine.Continue(context.Background(), task.ID, "no", nil); err != nil {
		t.Fatal(err)
	}
	if done := f.await(task.ID, store.TaskDone); done.Result != "I removed nothing." {
		t.Errorf("task = %+v", done)
	}
	if asked, _ := f.judge.heard(); len(asked) != 3 || !strings.Contains(asked[0], `"rm -r old"`) || !strings.Contains(asked[1], `"rm -r old/build"`) {
		t.Errorf("the classifier was asked about %q, want the call and then the fixed one, twice", asked)
	}
	if ran := f.shellsRun(); len(ran) != 0 {
		t.Errorf("ran %q", ran)
	}
}

// A retried call the classifier then allows no longer counts as blocked:
// the plan asked about later lists only what is still blocked.
func TestARetryThatPassesNoLongerWaitsForThePlan(t *testing.T) {
	f := newFixture(t)
	f.judge.decide = func(origin guard.Origin, action guard.Action) bool {
		return strings.Contains(string(action.Args), "old/one") && strings.Contains(action.Words, `"tidy up the old build"`)
	}
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0:
			return use(toolShell, shellOne)
		case strings.Contains(last, "rm old/two") && strings.Contains(last, "was not allowed"):
			return use(toolReport, `{"kind":"plan","text":"Remove old/two as well.\n1. old/two: left over from the old build"}`)
		case strings.Contains(last, "was not allowed"):
			return saying(`You asked me to "tidy up the old build", and old/one is part of it.`, toolShell, shellOne)
		case last == "ran rm old/one":
			return use(toolShell, shellTwo)
		case strings.HasPrefix(last, "The owner answered: no\n"):
			return say("Removed old/one only.")
		}
		return say("unexpected turn: " + call.last())
	}
	f.start()
	task := f.submit("tidy up the old build")
	f.await(task.ID, store.TaskWaiting)
	// The task is waiting before its question is posted: lastPost would
	// fail the test while nothing is.
	f.eventually("the plan's question", func() bool {
		posts := f.posts()
		return len(posts) > 0 && strings.HasPrefix(posts[len(posts)-1].Text, "Claw's plan: Remove old/two as well.")
	})
	question := f.lastPost().Text
	if !strings.Contains(question, "rm old/two") || strings.Contains(question, "rm old/one") {
		t.Errorf("question = %q, want only the call still blocked", question)
	}
	if err := f.engine.Continue(context.Background(), task.ID, "no", nil); err != nil {
		t.Fatal(err)
	}
	if done := f.await(task.ID, store.TaskDone); done.Result != "Removed old/one only." {
		t.Errorf("task = %+v", done)
	}
}

// The retry with the call fixed replaces the block it was offered for:
// once the fixed call passes, the plan asked about later does not list
// the block it replaced, while another tool's block still waits.
func TestAFixedRetryThatPassesNoLongerWaitsForThePlan(t *testing.T) {
	f := newFixture(t)
	const note = `{"action":"write","path":"tasks/1/out/note.txt","content":"x"}`
	f.judge.decide = func(_ guard.Origin, action guard.Action) bool {
		return strings.Contains(string(action.Args), "old/one")
	}
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0:
			return use(toolShell, `{"cmd":"rm -r old"}`, toolFiles, note)
		case strings.Count(last, "was not allowed") == 2:
			return use(toolShell, shellOne)
		case last == "ran rm old/one":
			return use(toolReport, `{"kind":"plan","text":"Write a note on what was removed.\n1. note.txt: says old/one is gone"}`)
		case strings.HasPrefix(last, "The owner answered: no\n"):
			return say("Removed old/one only.")
		}
		return say("unexpected turn: " + call.last())
	}
	f.start()
	task := f.submit("tidy up the old build")
	f.await(task.ID, store.TaskWaiting)
	// The task is waiting before its question is posted: lastPost would
	// fail the test while nothing is.
	f.eventually("the plan's question", func() bool {
		posts := f.posts()
		return len(posts) > 0 && strings.HasPrefix(posts[len(posts)-1].Text, "Claw's plan: Write a note")
	})
	question := f.lastPost().Text
	if !strings.Contains(question, "tasks/1/out/note.txt") || strings.Contains(question, "rm -r old") {
		t.Errorf("question = %q, want only the other tool's block", question)
	}
	if err := f.engine.Continue(context.Background(), task.ID, "no", nil); err != nil {
		t.Fatal(err)
	}
	if done := f.await(task.ID, store.TaskDone); done.Result != "Removed old/one only." {
		t.Errorf("task = %+v", done)
	}
}
