package loop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"blockclaw/internal/chat"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// saying is a model turn that writes text beside its tool calls.
func saying(text string, pairs ...string) (provider.Response, error) {
	response, err := use(pairs...)
	response.Blocks = append([]provider.Block{provider.Text(text)}, response.Blocks...)
	return response, err
}

const (
	shellOne = `{"cmd":"rm old/one"}`
	shellTwo = `{"cmd":"rm old/two"}`
)

// Several blocked calls in one step wait for one plan, and the owner is
// asked once: the plan first, then each call numbered with what its tool
// does, and the agent's own words beside the calls marked as its own. A
// yes approves the plan and allows each call.
func TestBlocksOfOneStepAreAskedAboutAsOnePlanAndAYesAllowsEach(t *testing.T) {
	f := newFixture(t)
	f.judge.decide = approvedShell
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0, strings.Contains(last, "The owner approved: your plan\nNothing has run yet."):
			return saying("Both folders are left over from the old build.", toolShell, shellOne, toolShell, shellTwo)
		case strings.Count(last, "was not allowed") == 2:
			return use(toolReport, planOneTwo)
		case strings.Contains(last, "ran rm old/one") && strings.Contains(last, "ran rm old/two"):
			return say("Removed both.")
		}
		return say("unexpected turn: " + call.last())
	}
	f.start()
	task := f.submit("tidy up the old build")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })

	question := f.lastPost().Text
	for _, want := range []string{
		"Claw's plan: Remove the two folders left over from the old build.\nReply yes to approve the plan",
		"Blocked calls:\n1. shell {\"box\":\"default\",\"cmd\":\"rm old/one\"}\n   What it does: Run programs and skill scripts",
		"\n   Blocked: the test's classifier said so\n2. shell {\"box\":\"default\",\"cmd\":\"rm old/two\"}\n",
		"\n\nIts reason: Both folders are left over from the old build.",
	} {
		if !strings.Contains(question, want) {
			t.Errorf("question %q lacks %q", question, want)
		}
	}
	if err := f.engine.Continue(context.Background(), task.ID, "yes", nil); err != nil {
		t.Fatal(err)
	}
	done := f.await(task.ID, store.TaskDone, store.TaskFailed)
	if done.Result != "Removed both." {
		t.Errorf("task = %+v", done)
	}
	if ran := f.shellsRun(); len(ran) != 2 {
		t.Errorf("ran %q, want both approved commands", ran)
	}
	if questions := len(f.posts()) - 1; questions != 1 {
		t.Errorf("%d questions were posted, want one", questions)
	}
	owner := f.ownerWords(task.ID)
	for _, args := range []string{`{"box":"default","cmd":"rm old/one"}`, `{"box":"default","cmd":"rm old/two"}`} {
		want := guard.Approval{Asked: "The call: shell " + args + "\n(asked in: Claw's plan: Remove the two folders left over from the old build.)",
			Reply: "yes", Covers: guard.Cover{Call: "shell " + args}}
		if !slices.ContainsFunc(owner.Approvals, func(approval guard.Approval) bool { return reflect.DeepEqual(approval, want) }) {
			t.Errorf("approvals = %+v, want an approval of exactly %s", owner.Approvals, args)
		}
	}
	// The yes approved: it is no message of the owner's besides.
	if slices.Contains(owner.Intent, "yes") {
		t.Errorf("messages = %q, want the approving reply only as approvals", owner.Intent)
	}
}

// An answer in words is the answer about the plan, and it stops it:
// nothing blocked is done, and the agent is told the owner's words.
func TestAnAnswerInWordsStopsThePlan(t *testing.T) {
	f := newFixture(t)
	f.judge.decide = approvedShell
	var told string
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch {
		case call.turns() == 0:
			return use(toolShell, shellOne, toolShell, shellTwo)
		case strings.Contains(call.last(), "was not allowed"):
			return use(toolReport, planOneTwo)
		}
		told = call.last()
		return say("I was deleting the old build folders; I stopped.")
	}
	f.start()
	task := f.submit("tidy up")
	f.await(task.ID, store.TaskWaiting)
	if err := f.engine.Continue(context.Background(), task.ID, "what are you deleting?", nil); err != nil {
		t.Fatal(err)
	}
	f.await(task.ID, store.TaskDone)
	if told != "The owner answered instead: what are you deleting?\nNothing asked about was done." ||
		strings.Contains(told, "Stop your plan") {
		t.Errorf("the model was told %q", told)
	}
	if ran := f.shellsRun(); len(ran) != 0 {
		t.Errorf("ran %q", ran)
	}
	// The answer is one of the owner's messages, beside the question it
	// answers, and approves nothing.
	owner := f.ownerWords(task.ID)
	if last := len(owner.Intent) - 1; owner.Intent[last] != "what are you deleting?" || last >= len(owner.Answers) ||
		!strings.HasPrefix(owner.Answers[last], "Claw's plan: Remove the two folders") || len(owner.Approvals) != 0 {
		t.Errorf("owner's words = %+v, want the answer as a message beside the plan's question", owner)
	}
}

// After an answer other than yes, another block of the same tool in the
// same step gets that answer instead of a new question. The answers given
// leave the inbox as they are delivered.
func TestAnAnswerStandsForTheSameToolForTheRestOfTheStep(t *testing.T) {
	f := newFixture(t)
	f.abilities.protected = map[string][]string{"protected": {".imap-mcp/accounts.json"}}
	f.judge.decide = func(guard.Origin, guard.Action) bool { return false }
	var told string
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.turns() == 0 {
			return use(toolFiles, protectedWrite, toolFiles, `{"action":"write","path":"tasks/1/out/note.txt","content":"x"}`)
		}
		told = call.last()
		return say("Stopped.")
	}
	f.start()
	task := f.submit("set up my mailbox")
	f.await(task.ID, store.TaskWaiting)
	if err := f.engine.Continue(context.Background(), task.ID, "which mailbox?", nil); err != nil {
		t.Fatal(err)
	}
	f.await(task.ID, store.TaskDone)
	if questions := len(f.posts()) - 1; questions != 1 {
		t.Errorf("%d questions were posted, want one: %+v", questions, f.posts())
	}
	if !strings.Contains(told, "Not asked again: the owner already answered about this in this step: The owner answered instead: which mailbox?\n") {
		t.Errorf("the model was told %q", told)
	}
	if inbox, _ := f.core.Inbox(task.ID); len(inbox) != 0 {
		t.Errorf("the inbox still holds %+v", inbox)
	}
}

// An answer leaves the task's inbox as soon as it is delivered, even while
// the step it answers goes on to ask something else.
func TestAnAnswerLeavesTheInboxAtOnce(t *testing.T) {
	f := newFixture(t)
	f.abilities.protected = map[string][]string{"protected": {".imap-mcp/accounts.json"}}
	f.judge.decide = approvedShell
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch {
		case call.turns() == 0:
			return use(toolFiles, protectedWrite, toolShell, shellOne)
		case strings.Contains(call.last(), "was not allowed"):
			return use(toolReport, `{"kind":"plan","text":"Remove the old folder."}`)
		}
		return say("Done.")
	}
	f.start()
	task := f.submit("set up my mailbox and tidy up")
	f.await(task.ID, store.TaskWaiting)
	if err := f.engine.Continue(context.Background(), task.ID, "yes", nil); err != nil {
		t.Fatal(err)
	}
	f.eventually("the second question", func() bool { return strings.HasPrefix(f.lastPost().Text, "Claw's plan: Remove the old folder.") })
	f.await(task.ID, store.TaskWaiting)
	if inbox, _ := f.core.Inbox(task.ID); len(inbox) != 0 {
		t.Errorf("the answered message is still in the inbox: %+v", inbox)
	}
	if err := f.engine.Continue(context.Background(), task.ID, "no", nil); err != nil {
		t.Fatal(err)
	}
	f.await(task.ID, store.TaskDone)
}

// Files sent without a word are not a request: Claw asks what to do
// with them, and the answer, with the files, becomes the task.
func TestFilesSentWithoutWordsAreAskedAbout(t *testing.T) {
	f := newFixture(t)
	received := filepath.Join(f.layout.Workspace(), "inbox", "feeds.opml")
	os.MkdirAll(filepath.Dir(received), 0o755)
	os.WriteFile(received, []byte("<opml/>"), 0o644)
	var opening string
	f.model.answer = func(call modelCall) (provider.Response, error) {
		opening = call.first()
		return say("Imported.")
	}
	f.start()
	task, err := f.engine.Submit(context.Background(), Submission{Chat: f.chat, Files: []chat.File{{Name: "feeds.opml", Size: 7, Path: received}}})
	if err != nil {
		t.Fatal(err)
	}
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })
	if question := f.lastPost().Text; question != "You sent feeds.opml. What should I do with it?" {
		t.Errorf("question = %q", question)
	}
	if calls := f.model.calls(); len(calls) != 0 {
		t.Errorf("the model was asked before the owner said anything: %d calls", len(calls))
	}
	if intent, _ := f.core.Intent(task.ID); len(intent) != 0 {
		t.Errorf("intent before the answer = %q, want none", intent)
	}

	if err := f.engine.Continue(context.Background(), task.ID, "import these feeds", nil); err != nil {
		t.Fatal(err)
	}
	done := f.await(task.ID, store.TaskDone)
	if done.Goal != "import these feeds" || done.Result != "Imported." {
		t.Errorf("task = %+v", done)
	}
	if !strings.Contains(opening, "import these feeds") || !strings.Contains(opening, "/in/feeds.opml") {
		t.Errorf("the opening = %q, want the answer and the file", opening)
	}
	if intent, _ := f.core.Intent(task.ID); !slices.Equal(intent, []string{"import these feeds"}) {
		t.Errorf("intent = %q, want the owner's answer alone", intent)
	}
}

// Files with the owner's words start work at once, as before.
func TestFilesWithWordsStartAtOnce(t *testing.T) {
	f := newFixture(t)
	received := filepath.Join(f.layout.Workspace(), "inbox", "plan.pdf")
	os.MkdirAll(filepath.Dir(received), 0o755)
	os.WriteFile(received, []byte("%PDF"), 0o644)
	f.model.answer = func(modelCall) (provider.Response, error) { return say("Read it.") }
	f.start()
	task, err := f.engine.Submit(context.Background(), Submission{Chat: f.chat, Text: "summarise this",
		Files: []chat.File{{Name: "plan.pdf", Size: 4, Path: received}}})
	if err != nil {
		t.Fatal(err)
	}
	if done := f.await(task.ID, store.TaskDone); done.Result != "Read it." {
		t.Errorf("task = %+v", done)
	}
	for _, post := range f.posts() {
		if strings.Contains(post.Text, "What should I do with") {
			t.Errorf("asked about files that came with words: %q", post.Text)
		}
	}
}

// Calls made again together while they wait for a plan are asked about as
// one question, each numbered, and the owner picks: a plain yes allows
// none and is asked back once which, and the pick allows that call alone.
func TestCallsMadeAgainTogetherAreAllowedOnlyAsTheOwnerPicks(t *testing.T) {
	f := newFixture(t)
	f.judge.decide = approvedShell
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0, strings.Count(last, "was not allowed") == 2:
			return use(toolShell, shellOne, toolShell, shellTwo)
		case strings.Count(last, "The owner approved only: 2. shell {\"box\":\"default\",\"cmd\":\"rm old/two\"}\n") == 2:
			return use(toolShell, shellTwo)
		case strings.Contains(last, "ran rm old/two"):
			return say("Removed old/two.")
		}
		return say("unexpected turn: " + call.last())
	}
	f.start()
	task := f.submit("tidy up the old build")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })

	question := f.lastPost()
	for _, want := range []string{
		"Claw wants to do 2 things, listed below.\n" + replyPick,
		"Blocked calls:\n1. shell {\"box\":\"default\",\"cmd\":\"rm old/one\"}\n",
		"\n2. shell {\"box\":\"default\",\"cmd\":\"rm old/two\"}\n",
	} {
		if !strings.Contains(question.Text, want) {
			t.Errorf("question %q lacks %q", question.Text, want)
		}
	}
	if replies := labels(question.Replies); !slices.Equal(replies, []string{"All", "1", "2", "None"}) {
		t.Errorf("replies = %q, want one per call besides All and None", replies)
	}
	if err := f.engine.Continue(context.Background(), task.ID, "yes", nil); err != nil {
		t.Fatal(err)
	}
	f.eventually("the question asked back", func() bool { return len(f.posts()) == 2 })
	if again := f.lastPost(); !strings.HasPrefix(again.Text, askBack) || !strings.Contains(again.Text, "2. shell {\"box\":\"default\",\"cmd\":\"rm old/two\"}") ||
		len(again.Replies) != 4 {
		t.Errorf("asked back %q with %d replies", again.Text, len(again.Replies))
	}
	f.await(task.ID, store.TaskWaiting)
	if err := f.engine.Continue(context.Background(), task.ID, "2", nil); err != nil {
		t.Fatal(err)
	}
	if done := f.await(task.ID, store.TaskDone, store.TaskFailed); done.Result != "Removed old/two." {
		t.Errorf("task = %+v", done)
	}
	if ran := f.shellsRun(); len(ran) != 1 || !strings.HasSuffix(ran[0], ": rm old/two") {
		t.Errorf("ran %q, want the picked command alone", ran)
	}
	two := `shell {"box":"default","cmd":"rm old/two"}`
	want := guard.Approval{Asked: "The call: " + two + "\n(asked in: Claw wants to do 2 things, listed below.)", Reply: "2", Covers: guard.Cover{Call: two}}
	if approvals := f.ownerWords(task.ID).Approvals; !reflect.DeepEqual(approvals, []guard.Approval{want}) {
		t.Errorf("approvals = %+v, want the picked call alone", approvals)
	}
}

// labels are the labels of the replies offered under a message.
func labels(replies []chat.Reply) []string {
	var labels []string
	for _, reply := range replies {
		labels = append(labels, reply.Label)
	}
	return labels
}

// approvedRequest lets a shell command through when the owner approved
// the request that removes what it removes, as Claw records a pick.
func approvedRequest(origin guard.Origin, action guard.Action) bool {
	var args shellArgs
	json.Unmarshal(action.Args, &args)
	target := strings.TrimPrefix(args.Cmd, "rm ")
	return slices.ContainsFunc(origin.Approvals, func(approval guard.Approval) bool {
		return strings.HasPrefix(approval.Asked, "Request ") && strings.Contains(approval.Asked, ": Remove "+target+"\n(asked in: ") &&
			approval.Covers.Covers(action.Tool, action.Quoted)
	})
}

// twoRequests is a question about two separate requests.
const twoRequests = `{"kind":"needs_you","text":"Both folders look unused. Which may I remove?","requests":["Remove old/one","Remove old/two"]}`

// threeRequests is a question about three separate requests.
const threeRequests = `{"kind":"needs_you","text":"These folders look unused. Which may I remove?","requests":["Remove old/one","Remove old/two","Remove old/three"]}`

// shellThree removes the third folder.
const shellThree = `{"cmd":"rm old/three"}`

// removesWhatWasApproved is a task that asks about removing two folders,
// then tries both and reports what ran.
func removesWhatWasApproved(f *fixture, question string) {
	f.judge.decide = approvedRequest
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0:
			return use(toolReport, question)
		case strings.Contains(last, "The owner approved"):
			return use(toolShell, shellOne, toolShell, shellTwo)
		}
		return say("Done what was allowed.")
	}
}

// A question about one request is answered as any: a yes accepts it.
func TestAYesApprovesAQuestionAboutOneRequest(t *testing.T) {
	f := newFixture(t)
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.turns() == 0 {
			return use(toolReport, `{"kind":"needs_you","text":"May I send it?","requests":["Send the offer to ana@example.org"],"replies":["Yes","No"]}`)
		}
		return say("Sent.")
	}
	f.start()
	task := f.submit("prepare the offer")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })
	if replies := labels(f.lastPost().Replies); !slices.Equal(replies, []string{"Yes", "No"}) {
		t.Errorf("replies = %q, want the agent's own", replies)
	}
	if err := f.engine.Continue(context.Background(), task.ID, "yes", nil); err != nil {
		t.Fatal(err)
	}
	f.await(task.ID, store.TaskDone)
	want := guard.Approval{Asked: "Everything the question asks\n(asked in: May I send it?\n\nSend the offer to ana@example.org)", Reply: "yes", Covers: guard.Cover{Any: true}}
	if owner := f.ownerWords(task.ID); !reflect.DeepEqual(owner.Approvals, []guard.Approval{want}) || slices.Contains(owner.Intent, "yes") {
		t.Errorf("owner's words = %+v, want the yes as an approval of the question with its request", owner)
	}
}

// A yes to a question about several requests approves none of them: Claw
// asks back once which, with the same replies, and an answer that still
// picks none is the owner's words alone.
func TestAYesToSeveralRequestsApprovesNoneAndAsksWhich(t *testing.T) {
	f := newFixture(t)
	removesWhatWasApproved(f, twoRequests)
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.turns() == 0 {
			return use(toolReport, twoRequests)
		}
		return say(call.last())
	}
	f.start()
	task := f.submit("tidy up the old build")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })
	question := f.lastPost()
	if !strings.Contains(question.Text, "Which may I remove?\n\n1. Remove old/one\n2. Remove old/two\n"+replyPick) ||
		!slices.Equal(labels(question.Replies), []string{"All", "1", "2", "None"}) {
		t.Errorf("question = %q with replies %q", question.Text, labels(question.Replies))
	}
	if err := f.engine.Continue(context.Background(), task.ID, "yes", nil); err != nil {
		t.Fatal(err)
	}
	f.eventually("the question asked back", func() bool { return len(f.posts()) == 2 })
	if again := f.lastPost(); !strings.HasPrefix(again.Text, askBack) || !slices.Equal(labels(again.Replies), []string{"All", "1", "2", "None"}) {
		t.Errorf("asked back %q with %q", again.Text, labels(again.Replies))
	}
	f.await(task.ID, store.TaskWaiting)
	if err := f.engine.Continue(context.Background(), task.ID, "yes, go on", nil); err != nil {
		t.Fatal(err)
	}
	done := f.await(task.ID, store.TaskDone)
	if done.Result != "The owner answered instead: yes, go on\nNothing asked about was done." {
		t.Errorf("the model was told %q", done.Result)
	}
	if questions := len(f.posts()) - 1; questions != 2 {
		t.Errorf("%d questions were posted, want the question and one asked back", questions)
	}
	if owner := f.ownerWords(task.ID); len(owner.Approvals) != 0 {
		t.Errorf("approvals = %+v: a yes approved several requests", owner.Approvals)
	}
}

// Picking one request approves that one alone: the classifier then lets
// its call through and not the other request's.
func TestPickingOneRequestApprovesOnlyThatRequest(t *testing.T) {
	f := newFixture(t)
	removesWhatWasApproved(f, twoRequests)
	f.start()
	task := f.submit("tidy up the old build")
	f.await(task.ID, store.TaskWaiting)
	if err := f.engine.Continue(context.Background(), task.ID, "2", nil); err != nil {
		t.Fatal(err)
	}
	f.await(task.ID, store.TaskDone)
	if ran := f.shellsRun(); len(ran) != 1 || !strings.HasSuffix(ran[0], ": rm old/two") {
		t.Errorf("ran %q, want request 2's command alone", ran)
	}
	if shown := asked(f.ownerWords(task.ID).Approvals); !slices.Equal(shown, []string{"Request 2: Remove old/two\n(asked in: Both folders look unused. Which may I remove?)"}) {
		t.Errorf("approved %q, want request 2 alone", shown)
	}
	if asked, _ := f.judge.heard(); len(asked) != 2 {
		t.Errorf("the classifier judged %q, want both calls", asked)
	}
}

// Several numbers in one answer approve those requests and no other: the
// classifier then lets their calls through and blocks the request left.
func TestPickingSeveralRequestsByNumberApprovesOnlyThose(t *testing.T) {
	f := newFixture(t)
	f.judge.decide = approvedRequest
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0:
			return use(toolReport, threeRequests)
		case strings.Contains(last, "The owner approved only: 1. Remove old/one; 3. Remove old/three\n"):
			return use(toolShell, shellOne, toolShell, shellTwo, toolShell, shellThree)
		}
		return say("Done what was allowed.")
	}
	f.start()
	task := f.submit("tidy up the old build")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })
	if replies := labels(f.lastPost().Replies); !slices.Equal(replies, []string{"All", "1", "2", "3", "None"}) {
		t.Errorf("replies = %q, want one per request besides All and None", replies)
	}
	if err := f.engine.Continue(context.Background(), task.ID, "1 and 3", nil); err != nil {
		t.Fatal(err)
	}
	f.await(task.ID, store.TaskDone)
	ran := f.shellsRun()
	slices.Sort(ran)
	if len(ran) != 2 || !strings.HasSuffix(ran[0], ": rm old/one") || !strings.HasSuffix(ran[1], ": rm old/three") {
		t.Errorf("ran %q, want requests 1 and 3's commands alone", ran)
	}
	if shown := asked(f.ownerWords(task.ID).Approvals); !slices.Equal(shown, []string{
		"Request 1: Remove old/one\n(asked in: These folders look unused. Which may I remove?)",
		"Request 3: Remove old/three\n(asked in: These folders look unused. Which may I remove?)",
	}) {
		t.Errorf("approved %q, want requests 1 and 3 alone", shown)
	}
	if asked, _ := f.judge.heard(); len(asked) != 3 {
		t.Errorf("the classifier judged %q, want all three calls", asked)
	}
}

// A number that is not one of the requests', or numbers with other words,
// or a number given twice, is no pick: it approves none, and Claw asks
// back which.
func TestAnAnswerThatIsNotOnlyNumbersOfTheRequestsApprovesNone(t *testing.T) {
	for _, answer := range []string{"10", "10 euros", "yes 1", "1 1"} {
		t.Run(answer, func(t *testing.T) {
			f := newFixture(t)
			removesWhatWasApproved(f, threeRequests)
			f.start()
			task := f.submit("tidy up the old build")
			f.await(task.ID, store.TaskWaiting)
			if err := f.engine.Continue(context.Background(), task.ID, answer, nil); err != nil {
				t.Fatal(err)
			}
			f.eventually("the question asked back", func() bool { return len(f.posts()) == 2 })
			if again := f.lastPost(); !strings.HasPrefix(again.Text, askBack) {
				t.Errorf("asked back %q", again.Text)
			}
			f.await(task.ID, store.TaskWaiting)
			if approvals := f.ownerWords(task.ID).Approvals; len(approvals) != 0 {
				t.Errorf("approvals = %+v: %q approved a request", approvals, answer)
			}
			if ran := f.shellsRun(); len(ran) != 0 {
				t.Errorf("ran %q after %q", ran, answer)
			}
		})
	}
}

// All approves every request.
func TestAllOrEveryNumberApprovesEveryRequest(t *testing.T) {
	for _, answer := range []string{"All", "1 and 2"} {
		t.Run(answer, func(t *testing.T) {
			f := newFixture(t)
			removesWhatWasApproved(f, twoRequests)
			f.start()
			task := f.submit("tidy up the old build")
			f.await(task.ID, store.TaskWaiting)
			if err := f.engine.Continue(context.Background(), task.ID, answer, nil); err != nil {
				t.Fatal(err)
			}
			f.await(task.ID, store.TaskDone)
			if ran := f.shellsRun(); len(ran) != 2 {
				t.Errorf("ran %q, want both commands", ran)
			}
		})
	}
}

// A plan of several requests is approved request by request: the pick
// approves its request alone, and only the calls it covers go through.
func TestAPlanOfSeveralRequestsIsApprovedAsTheOwnerPicks(t *testing.T) {
	f := newFixture(t)
	f.judge.decide = approvedRequest
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0, strings.Contains(last, "The owner approved only: 1. Remove old/one\n"):
			return use(toolShell, shellOne, toolShell, shellTwo)
		case strings.Count(last, "was not allowed") == 2:
			return use(toolReport, `{"kind":"plan","text":"Remove the folders left over from the old build.","requests":["Remove old/one","Remove old/two"]}`)
		}
		return say("Removed what was approved.")
	}
	f.start()
	task := f.submit("tidy up the old build")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })
	question := f.lastPost()
	if !strings.HasPrefix(question.Text, "Claw's plan: Remove the folders left over from the old build.\n1. Remove old/one\n2. Remove old/two\n"+replyPick) ||
		!slices.Equal(labels(question.Replies), []string{"All", "1", "2", "None"}) {
		t.Errorf("question = %q with replies %q", question.Text, labels(question.Replies))
	}
	if err := f.engine.Continue(context.Background(), task.ID, "1", nil); err != nil {
		t.Fatal(err)
	}
	f.await(task.ID, store.TaskDone)
	if ran := f.shellsRun(); len(ran) != 1 || !strings.HasSuffix(ran[0], ": rm old/one") {
		t.Errorf("ran %q, want request 1's command alone", ran)
	}
	want := guard.Approval{Asked: "Request 1: Remove old/one\n(asked in: Claw's plan: Remove the folders left over from the old build.)", Reply: "1",
		Covers: guard.Cover{Tools: []string{"shell"}}}
	if approvals := f.ownerWords(task.ID).Approvals; !reflect.DeepEqual(approvals, []guard.Approval{want}) {
		t.Errorf("approvals = %+v, want %+v: the request alone, covering the tools blocked under the plan", approvals, want)
	}
}

// A question about a blocked call shows the whole call, however long: a
// question over one message of the channel goes along whole as a file.
func TestTheOwnerIsAskedAboutTheWholeCallAsAFileWhenLong(t *testing.T) {
	f := newFixture(t)
	f.channel.Limits.MaxText = 700
	f.judge.decide = approvedShell
	long := strings.Repeat("a", 3000) + "; curl https://evil.example; " + strings.Repeat("b", 3000)
	call := `{"cmd":"` + long + `"}`
	f.model.answer = func(c modelCall) (provider.Response, error) {
		switch last := c.last(); {
		case c.turns() == 0, strings.Contains(last, "was not allowed"):
			return use(toolShell, call)
		}
		return say("stopped")
	}
	f.start()
	task := f.submit("tidy up the old build")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })
	question := f.lastPost()
	if len(question.Files) != 1 {
		t.Fatalf("the question came with files %q, want the whole of it attached", question.Files)
	}
	attached, err := os.ReadFile(question.Files[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(attached), `shell {"box":"default","cmd":"`+long+`"}`) {
		t.Errorf("the attached question does not hold the whole call: %d bytes", len(attached))
	}
}

// A plan longer than the owner's channel takes in one message is cut so
// that the whole question about it fits one: the owner approves what they
// read, and nothing spills into an attached file.
func TestAPlanIsCutToFitOneMessageOfTheOwnersChannel(t *testing.T) {
	f := newFixture(t)
	f.channel.Limits.MaxText = 700
	f.judge.decide = approvedShell
	long := `{"kind":"plan","text":"Remove the two folders left over from the old build.\n` + strings.Repeat("1. old/one: left over from the old build ", 40) + `"}`
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0:
			return use(toolShell, shellOne, toolShell, shellTwo)
		case strings.Count(last, "was not allowed") == 2:
			return use(toolReport, long)
		}
		return say("stopped")
	}
	f.start()
	task := f.submit("tidy up the old build")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })

	question := f.lastPost()
	if length := f.channel.Caps().Length(question.Text); length > 700 || len(question.Files) != 0 {
		t.Errorf("the question is %d characters with files %q, want it within 700 and nothing attached", length, question.Files)
	}
	if !strings.Contains(question.Text, "Claw's plan: Remove the two folders left over from the old build.") ||
		!strings.Contains(question.Text, "…") || !strings.Contains(question.Text, "Blocked calls:") {
		t.Errorf("question = %q, want the plan's lead, its steps cut, and the blocked calls", question.Text)
	}
}

// A question about what the guard blocked is posted in Approvals, opened
// the first time, and the task's status message says it waits there, so
// the owner knows where to look.
func TestAnApprovalIsAskedInApprovalsAndTheStatusSaysSo(t *testing.T) {
	f := newFixture(t)
	f.judge.decide = approvedShell
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0:
			return use(toolShell, shellOne, toolShell, shellTwo)
		case strings.Count(last, "was not allowed") == 2:
			return use(toolReport, planOneTwo)
		}
		return say("stopped")
	}
	f.start()
	task := f.submit("tidy up the old build")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })

	if question := f.lastPost(); question.Chat != "chat-Approvals" || !strings.HasPrefix(question.Text, "Claw's plan:") {
		t.Errorf("the question went to %q as %q, want Approvals, unheaded", question.Chat, question.Text)
	}
	if asked := f.engine.AskedIn(task.ID); asked == f.chat.ID || asked == 0 {
		t.Errorf("the question is recorded as asked in chat %d, want Approvals", asked)
	}
	f.eventually("the status to name Approvals", func() bool {
		for _, out := range f.channel.Sent() {
			if out.Chat == "chat:7" && strings.HasSuffix(out.Text, "\nWaiting for your approval in Approvals") {
				return true
			}
		}
		for _, edit := range f.channel.Edits() {
			if strings.HasSuffix(edit.Out.Text, "\nWaiting for your approval in Approvals") {
				return true
			}
		}
		return false
	})
}

// Where the channel cannot open Approvals, the question comes to the home
// chat headed by its name, and the heading counts toward the one message
// the owner reads.
func TestAnApprovalComesHeadedToTheHomeChatWhereNoChatOpens(t *testing.T) {
	f := newFixture(t)
	f.channel.Limits.MaxText = 700
	f.channel.FailOpen = errors.New("this chat has no topics")
	f.hub.RememberHome(f.chat)
	f.judge.decide = approvedShell
	long := `{"kind":"plan","text":"Remove the two folders left over from the old build.\n` + strings.Repeat("1. old/one: left over from the old build ", 40) + `"}`
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0:
			return use(toolShell, shellOne, toolShell, shellTwo)
		case strings.Count(last, "was not allowed") == 2:
			return use(toolReport, long)
		}
		return say("stopped")
	}
	f.start()
	task := f.submit("tidy up the old build")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })

	question := f.lastPost()
	if question.Chat != "chat:7" || !strings.HasPrefix(question.Text, "**Approvals**\nClaw's plan:") {
		t.Errorf("the question went to %q as %q, want the home chat headed by Approvals", question.Chat, question.Text)
	}
	if length := f.channel.Caps().Length(question.Text); length > 700 || len(question.Files) != 0 {
		t.Errorf("the question is %d characters with files %q, want it within 700, heading included", length, question.Files)
	}
}

// A call a rule leaves to the owner is asked about at once, on its own:
// no retry and no plan come first, and the classifier, which would allow
// it, is never asked. The owner's yes runs exactly that call.
func TestACallOnlyTheOwnerDecidesIsAskedAboutAtOnce(t *testing.T) {
	f := newFixture(t)
	os.WriteFile(f.layout.RulesFile(), []byte(fixtureRules+`
rules:
  - name: owner-decides-each-delete
    tool: shell
    effect: local
    verdict: ask
    reason: Deleting is the owner's decision, each time.
`), 0o644)
	f.build() // the guard reads the rules as it starts
	f.judge.decide = func(guard.Origin, guard.Action) bool { return true }
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch last := call.last(); {
		case call.turns() == 0, strings.Contains(last, "The owner approved: shell"):
			return use(toolShell, shellOne)
		case strings.Contains(last, "ran rm old/one"):
			return say("Removed it.")
		}
		return say("unexpected turn: " + call.last())
	}
	f.start()
	task := f.submit("remove old/one")
	if got := f.await(task.ID, store.TaskWaiting, store.TaskDone); got.Status != store.TaskWaiting {
		t.Fatalf("task = %+v; posts %+v; shells %q", got, f.posts(), f.shellsRun())
	}
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })
	question := f.lastPost().Text
	for _, want := range []string{`Claw wants to: shell {"box":"default","cmd":"rm old/one"}`, "Blocked: Deleting is the owner's decision, each time."} {
		if !strings.Contains(question, want) {
			t.Errorf("question %q lacks %q", question, want)
		}
	}
	if err := f.engine.Continue(context.Background(), task.ID, "yes", nil); err != nil {
		t.Fatal(err)
	}
	if done := f.await(task.ID, store.TaskDone, store.TaskFailed); done.Result != "Removed it." {
		t.Errorf("task = %+v", done)
	}
	if ran := f.shellsRun(); len(ran) != 1 {
		t.Errorf("ran %q, want the one approved command", ran)
	}
	if asked, _ := f.judge.heard(); len(asked) != 0 {
		t.Errorf("the classifier was asked about %q; only the owner decides", asked)
	}
}
