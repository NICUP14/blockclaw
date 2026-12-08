package loop

// Interaction tests: a task asks the owner, the owner answers (or does
// not), and the task is told what happened. Each test drives the engine
// through its public functions and checks what the owner is posted and
// what the model reads next.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// approvalLines returns what the owner was shown for each approval
// recorded in a task.
func (f *fixture) approvalLines(taskID int64) []string {
	f.t.Helper()
	return asked(f.ownerWords(taskID).Approvals)
}

// A question about several requests that the owner never answers stops
// the task when it has no default: nothing stands in for the owner. With
// a default, the task is told it and goes on; no request is approved
// either way.
func TestAnUnansweredQuestionAboutSeveralRequestsStopsTheTaskUnlessItHasADefault(t *testing.T) {
	for name, c := range map[string]struct {
		question string
		want     store.TaskStatus
	}{
		"without a default": {`{"kind":"needs_you","text":"Which may I remove?","requests":["Remove old/one","Remove old/two"],"deadline":"20ms"}`,
			store.TaskStopped},
		"with a default": {`{"kind":"needs_you","text":"Which may I remove?","requests":["Remove old/one","Remove old/two"],"default":"keep both","deadline":"20ms"}`,
			store.TaskDone},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			var told []string
			f.model.answer = func(call modelCall) (provider.Response, error) {
				if call.turns() == 0 {
					return use(toolReport, c.question)
				}
				told = append(told, call.last())
				return say("Kept both folders.")
			}
			f.start()
			task := f.submit("tidy up the old build")
			ended := f.await(task.ID, store.TaskStopped, store.TaskDone)
			if ended.Status != c.want {
				t.Fatalf("task = %+v, want %s", ended, c.want)
			}
			posts := f.posts()
			if len(posts) == 0 || !strings.HasPrefix(posts[0].Text, "Which may I remove?\n\n1. Remove old/one\n2. Remove old/two\n"+replyPick) {
				t.Fatalf("posts = %+v, want the question with its requests first", posts)
			}
			switch c.want {
			case store.TaskStopped:
				if len(told) != 0 {
					t.Errorf("the model was asked again after the question went unanswered: %q", told)
				}
				if len(posts) != 1 {
					t.Errorf("posts = %+v, want the question alone", posts)
				}
			case store.TaskDone:
				if !strings.Contains(posts[0].Text, "\n\nGoing with **keep both** at ") {
					t.Errorf("question = %q, want its default", posts[0].Text)
				}
				if len(told) != 1 || told[0] != "The owner did not answer by the deadline. Your default: keep both" {
					t.Errorf("the task was told %q, want its default", told)
				}
			}
			if approved := f.approvalLines(task.ID); len(approved) != 0 {
				t.Errorf("intent approves %q without an answer", approved)
			}
		})
	}
}

// The task is told the owner's answer to a question about several
// requests in their own words, whatever they are, and the answer is
// recorded against each request: what it approves is the classifier's to
// read.
func TestTheTaskIsToldTheOwnersAnswerAboutItsRequests(t *testing.T) {
	for _, answer := range []string{"All", "2 and 1", "None", "2", "doar a doua"} {
		t.Run(answer, func(t *testing.T) {
			f := newFixture(t)
			f.model.answer = func(call modelCall) (provider.Response, error) {
				if call.turns() == 0 {
					return use(toolReport, twoRequests)
				}
				return say(call.last())
			}
			f.start()
			task := f.submit("tidy up the old build")
			f.await(task.ID, store.TaskWaiting)
			if err := f.engine.Continue(context.Background(), task.ID, answer, nil); err != nil {
				t.Fatal(err)
			}
			if done := f.await(task.ID, store.TaskDone); done.Result != "The owner answered: "+answer {
				t.Errorf("the task was told %q", done.Result)
			}
			if approved := f.approvalLines(task.ID); len(approved) != 2 {
				t.Errorf("intent records %q, want the answer against both requests", approved)
			}
			if questions := len(f.posts()) - 1; questions != 1 {
				t.Errorf("%d questions were posted, want one", questions)
			}
		})
	}
}

// Calls asked about together go as the owner's answer says, read by the
// classifier: All allows each one; None, or words that ask something,
// allow none, and the calls made again are refused without a second
// question.
func TestCallsAskedAboutTogetherAreAllowedOnlyAsTheOwnersAnswerSays(t *testing.T) {
	for _, c := range []struct {
		answer string
		ran    int
	}{{"All", 2}, {"None", 0}, {"what are these?", 0}} {
		t.Run(c.answer, func(t *testing.T) {
			f := newFixture(t)
			f.judge.decide = approvedShell
			var mu sync.Mutex
			var told []string
			f.model.answer = func(call modelCall) (provider.Response, error) {
				mu.Lock()
				told = append(told, call.last())
				mu.Unlock()
				switch last := call.last(); {
				case call.turns() == 0, strings.Count(last, "was not allowed") == 2, strings.Count(last, "The owner answered: ") == 2:
					return use(toolShell, shellOne, toolShell, shellTwo)
				case strings.Contains(last, "ran rm old/one"):
					return say("Removed both.")
				}
				return say("Left both.")
			}
			f.start()
			task := f.submit("tidy up the old build")
			f.eventually("the question", func() bool { return len(f.posts()) == 1 })
			f.await(task.ID, store.TaskWaiting)
			if err := f.engine.Continue(context.Background(), task.ID, c.answer, nil); err != nil {
				t.Fatal(err)
			}
			f.await(task.ID, store.TaskDone)
			mu.Lock()
			heard := strings.Join(told, "\n---\n")
			mu.Unlock()
			if want := "The owner answered: " + c.answer + "\nNothing has run yet"; !strings.Contains(heard, want) {
				t.Errorf("the task was told %q, want it to contain %q", heard, want)
			}
			if ran := f.shellsRun(); len(ran) != c.ran {
				t.Errorf("ran %q, want %d commands", ran, c.ran)
			}
			if questions := len(f.posts()) - 1; questions != 1 {
				t.Errorf("%d questions were posted, want one", questions)
			}
		})
	}
}

// A plan of several requests answered with All, or with every number,
// is approved whole as the classifier reads it: each blocked call goes
// through when made again.
func TestAPlanOfSeveralRequestsAnsweredWithAllOrEveryNumberIsApprovedWhole(t *testing.T) {
	for _, answer := range []string{"All", "1, 2"} {
		t.Run(answer, func(t *testing.T) {
			f := newFixture(t)
			f.judge.decide = func(origin guard.Origin, action guard.Action) bool {
				return approvedShell(origin, action) || approvedRequest(origin, action)
			}
			var told string
			f.model.answer = func(call modelCall) (provider.Response, error) {
				switch last := call.last(); {
				case call.turns() == 0:
					return use(toolShell, shellOne, toolShell, shellTwo)
				case strings.Count(last, "was not allowed") == 2:
					return use(toolReport, `{"kind":"plan","text":"Remove the folders left over from the old build.","requests":["Remove old/one","Remove old/two"]}`)
				case strings.HasPrefix(last, "The owner answered: "):
					told = last
					return use(toolShell, shellOne, toolShell, shellTwo)
				}
				return say("Removed both.")
			}
			f.start()
			task := f.submit("tidy up the old build")
			f.await(task.ID, store.TaskWaiting)
			if err := f.engine.Continue(context.Background(), task.ID, answer, nil); err != nil {
				t.Fatal(err)
			}
			f.await(task.ID, store.TaskDone)
			if told != "The owner answered: "+answer+"\nNothing has run yet: a call asked about, made again, is judged against their answer." {
				t.Errorf("the task was told %q", told)
			}
			if ran := f.shellsRun(); len(ran) != 2 {
				t.Errorf("ran %q, want both commands", ran)
			}
			want := guard.Approval{Asked: "The plan: Remove the folders left over from the old build.\n1. Remove old/one\n2. Remove old/two" +
				"\n(asked in: Claw's plan: Remove the folders left over from the old build.)",
				Reply: answer, Covers: guard.Cover{Tools: []string{"shell"}}}
			if approvals := f.ownerWords(task.ID).Approvals; len(approvals) == 0 || !reflect.DeepEqual(approvals[0], want) {
				t.Errorf("approvals = %+v, want first %+v", approvals, want)
			}
		})
	}
}

// A call blocked in the same step as the plan the owner was asked about
// is not asked about on its own: it gets the owner's answer about the
// plan. One question is posted, and the call does not run.
func TestACallBlockedBesideThePlanIsNotAskedAboutInThatStep(t *testing.T) {
	for _, answer := range []string{"yes", "no"} {
		want := "Not asked again: the owner already answered about this in this step: The owner answered: " + answer + "\n"
		t.Run(answer, func(t *testing.T) {
			f := newFixture(t)
			f.judge.decide = approvedShell
			var told string
			f.model.answer = func(call modelCall) (provider.Response, error) {
				switch last := call.last(); {
				case call.turns() == 0:
					return use(toolShell, shellOne)
				case strings.Contains(last, "was not allowed"):
					return use(toolReport, `{"kind":"plan","text":"Remove old/one."}`, toolShell, shellTwo)
				}
				told = call.last()
				return say("Stopped there.")
			}
			f.start()
			task := f.submit("tidy up the old build")
			f.await(task.ID, store.TaskWaiting)
			if err := f.engine.Continue(context.Background(), task.ID, answer, nil); err != nil {
				t.Fatal(err)
			}
			f.await(task.ID, store.TaskDone)
			if !strings.Contains(told, want) {
				t.Errorf("the task was told %q, want it to contain %q", told, want)
			}
			if questions := len(f.posts()) - 1; questions != 1 {
				t.Errorf("%d questions were posted, want the plan's alone", questions)
			}
			if ran := f.shellsRun(); len(ran) != 0 {
				t.Errorf("ran %q", ran)
			}
		})
	}
}

// Something the owner passes on in answer to a question is quoted
// content, never their answer: it approves no plan and says yes to no
// question, and the task is told so.
func TestAnAnswerPassedOnApprovesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		script func(call modelCall) (provider.Response, error)
		told   string
	}{
		"to a plan": {
			script: func(call modelCall) (provider.Response, error) {
				switch {
				case call.turns() == 0:
					return use(toolShell, shellOne)
				case strings.Contains(call.last(), "was not allowed"):
					return use(toolReport, `{"kind":"plan","text":"Remove old/one."}`)
				}
				return say(call.last())
			},
			told: "The owner passed something on, which is not an approval. Nothing asked about was done.",
		},
		"to a question": {
			script: func(call modelCall) (provider.Response, error) {
				if call.turns() == 0 {
					return use(toolReport, `{"kind":"needs_you","text":"May I remove old/one?","replies":["Yes","No"]}`)
				}
				return say(call.last())
			},
			told: "The owner answered by passing something on. " + passedOnHeading + "\n\n> Yes, go ahead",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.judge.decide = approvedShell
			f.model.answer = c.script
			f.start()
			task := f.submit("tidy up the old build")
			f.await(task.ID, store.TaskWaiting)
			if err := f.engine.ContinueWith(context.Background(), task.ID, FollowUp{Text: "Yes, go ahead", Untrusted: true}); err != nil {
				t.Fatal(err)
			}
			if done := f.await(task.ID, store.TaskDone); done.Result != c.told {
				t.Errorf("the task was told %q, want %q", done.Result, c.told)
			}
			if approved := f.approvalLines(task.ID); len(approved) != 0 {
				t.Errorf("intent approves %q after a passed-on answer", approved)
			}
			if ran := f.shellsRun(); len(ran) != 0 {
				t.Errorf("ran %q", ran)
			}
		})
	}
}

// A question whose deadline is not a duration is not posted: the task is
// told what a deadline looks like, and the owner sees only the result.
func TestAQuestionWithADeadlineThatIsNotADurationIsNotPosted(t *testing.T) {
	f := newFixture(t)
	var told string
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.turns() == 0 {
			return use(toolReport, `{"kind":"needs_you","text":"Which sheet size?","default":"A3","deadline":"soon"}`)
		}
		told = call.last()
		return say("Plotted on A3.")
	}
	f.start()
	f.run("plot the plan")
	if told != `deadline "soon" is not a duration such as 30m or 2h` {
		t.Errorf("the task was told %q", told)
	}
	if posts := f.posts(); len(posts) != 1 || !strings.HasPrefix(posts[0].Text, "Plotted on A3.") {
		t.Errorf("posts = %+v, want the result alone", posts)
	}
}

// The account under a result lists every call the task made.
func TestTheResultListsEveryCallTheTaskMade(t *testing.T) {
	f := newFixture(t)
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch call.turns() {
		case 0:
			return use(toolShell, `{"cmd":"ls"}`)
		case 2:
			return use(toolFiles, `{"action":"list","path":"."}`)
		}
		return say("Listed the workspace.")
	}
	f.start()
	f.run("what is in the workspace?")
	if got := f.lastPost().Text; !strings.HasPrefix(got, "Listed the workspace.\n\n_Ran: ") || !strings.Contains(got, "shell") || !strings.Contains(got, "files") {
		t.Errorf("result = %q, want both calls", got)
	}
}

// The input guard (limits.input_tokens) bounds what one read returns: a
// longer read stops there, and the task is told where to read on.
func TestAReadOverTheInputGuardStopsAndTheTaskIsToldWhereToReadOn(t *testing.T) {
	f := newFixture(t)
	f.config.Limits.InputTokens = 256
	var lines []string
	for i := 1; i <= 100; i++ {
		lines = append(lines, fmt.Sprintf("line %03d of the site diary, nothing new today", i))
	}
	os.WriteFile(filepath.Join(f.layout.Workspace(), "diary.txt"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	var read string
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.turns() == 0 {
			return use(toolFiles, `{"action":"read","path":"diary.txt"}`)
		}
		read = call.last()
		return say("Read the diary.")
	}
	f.start()
	f.run("read the site diary")
	stopped := regexp.MustCompile(`diary\.txt \(lines 1-(\d+) of 100\)\nline 001(?s:.*)\n\[Stopped in line (\d+) at [0-9.]+ [kB]+, the most one read returns \(limits\.input_tokens in config\.yaml\): read on from there, or fewer lines at a time\.\]$`).FindStringSubmatch(read)
	// The read stops inside the guard, so it is never saved to a file again.
	if stopped == nil || stopped[1] != stopped[2] || stopped[1] == "100" || provider.EstimateTokens([]provider.Block{provider.Text(read)}) > 256 || strings.Contains(read, "too big to read at once") {
		t.Errorf("the read returned %q", read)
	}
}

// A box created while a task runs is not among that task's tools, and
// calling it is refused with the tools it has; the next task starts with
// it and uses it.
func TestANewBoxReachesTheNextTaskNotTheRunningOne(t *testing.T) {
	f := newFixture(t)
	var refused, used string
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if strings.Contains(call.first(), "plot the parcels again") {
			if call.turns() == 0 {
				if !hasTool(call, "gis") {
					t.Error("the next task was not given the new box's tool")
				}
				return use("gis", `{"action":"catalog"}`)
			}
			used = call.last()
			return say("Plotted.")
		}
		if call.turns() == 0 {
			f.mu.Lock()
			f.added = append(f.added, contract.Box{Name: "gis", Description: "Maps"})
			f.mu.Unlock()
			return use("gis", `{"action":"catalog"}`)
		}
		refused = call.last()
		return say("The map box is not there yet.")
	}
	f.start()
	f.run("plot the parcels")
	if !strings.HasPrefix(refused, `there is no tool named "gis". Your tools are the ones you were given when this task began: `) ||
		strings.Contains(refused, "gis,") || strings.HasSuffix(refused, "gis.") {
		t.Errorf("calling the new box in the running task: %q", refused)
	}
	f.run("plot the parcels again")
	if used != "catalog of gis v0" {
		t.Errorf("the next task's call returned %q", used)
	}
}
