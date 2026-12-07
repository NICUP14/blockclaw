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

// What the owner picks of a question's several requests is what the task
// is told: every request, none, or only those picked.
func TestTheTaskIsToldWhichOfItsRequestsTheOwnerPicked(t *testing.T) {
	for _, c := range []struct {
		answer, told string
		approved     int
	}{
		{"All", "The owner approved every request:\n1. Remove old/one\n2. Remove old/two", 2},
		{"2 and 1", "The owner approved every request:\n1. Remove old/one\n2. Remove old/two", 2},
		{"None", "The owner approved none of the requests: None", 0},
		{"2", "The owner approved only these requests:\n2. Remove old/two", 1},
	} {
		t.Run(c.answer, func(t *testing.T) {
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
			if err := f.engine.Continue(context.Background(), task.ID, c.answer, nil); err != nil {
				t.Fatal(err)
			}
			if done := f.await(task.ID, store.TaskDone); done.Result != c.told {
				t.Errorf("the task was told %q, want %q", done.Result, c.told)
			}
			if approved := f.approvalLines(task.ID); len(approved) != c.approved {
				t.Errorf("intent approves %q, want %d requests", approved, c.approved)
			}
			if questions := len(f.posts()) - 1; questions != 1 {
				t.Errorf("%d questions were posted, want one", questions)
			}
		})
	}
}

// Calls asked about together go as the owner picks: All allows each one,
// None refuses each, and an answer that picks none of the replies, given
// again after Claw asked back, allows none.
func TestCallsAskedAboutTogetherAreAllowedOnlyAsTheOwnersAnswerSays(t *testing.T) {
	for _, c := range []struct {
		name    string
		answers []string
		told    []string
		ran     int
	}{
		{"All", []string{"All"}, []string{
			`The owner allowed shell {"box":"default","cmd":"rm old/one"}. It has not run yet.`,
			`The owner allowed shell {"box":"default","cmd":"rm old/two"}. It has not run yet.`,
		}, 2},
		{"None", []string{"None"}, []string{
			`The owner said no to shell {"box":"default","cmd":"rm old/one"}. It was not done.`,
			`The owner said no to shell {"box":"default","cmd":"rm old/two"}. It was not done.`,
		}, 0},
		{"words twice", []string{"what are these?", "still not sure"}, []string{
			"The owner answered without picking which of the calls asked about together they allow, so none is allowed: still not sure\n" +
				`shell {"box":"default","cmd":"rm old/one"} was not done.`,
			"The owner answered without picking which of the calls asked about together they allow, so none is allowed: still not sure\n" +
				`shell {"box":"default","cmd":"rm old/two"} was not done.`,
		}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.judge.decide = approvedShell
			var mu sync.Mutex
			var told []string
			f.model.answer = func(call modelCall) (provider.Response, error) {
				mu.Lock()
				told = append(told, call.last())
				mu.Unlock()
				switch last := call.last(); {
				case call.turns() == 0, strings.Count(last, "was not allowed") == 2, strings.Count(last, "The owner allowed shell") == 2:
					return use(toolShell, shellOne, toolShell, shellTwo)
				case strings.Contains(last, "ran rm old/one"):
					return say("Removed both.")
				}
				return say("Left both.")
			}
			f.start()
			task := f.submit("tidy up the old build")
			for i, answer := range c.answers {
				f.eventually("the question", func() bool { return len(f.posts()) == i+1 })
				f.await(task.ID, store.TaskWaiting)
				if err := f.engine.Continue(context.Background(), task.ID, answer, nil); err != nil {
					t.Fatal(err)
				}
			}
			f.await(task.ID, store.TaskDone)
			mu.Lock()
			heard := strings.Join(told, "\n---\n")
			mu.Unlock()
			for _, want := range c.told {
				if !strings.Contains(heard, want) {
					t.Errorf("the task was told %q, want it to contain %q", heard, want)
				}
			}
			if ran := f.shellsRun(); len(ran) != c.ran {
				t.Errorf("ran %q, want %d commands", ran, c.ran)
			}
			if questions := len(f.posts()) - 1; questions != len(c.answers) {
				t.Errorf("%d questions were posted, want %d", questions, len(c.answers))
			}
		})
	}
}

// A plan of several requests approved with All, or by naming every
// number, is approved whole, as a yes to a plan of one: each blocked call
// is approved and goes through when made again.
func TestAPlanOfSeveralRequestsApprovedWithAllOrEveryNumberIsApprovedWhole(t *testing.T) {
	for _, answer := range []string{"All", "1, 2"} {
		t.Run(answer, func(t *testing.T) {
			f := newFixture(t)
			f.judge.decide = approvedShell
			var told string
			f.model.answer = func(call modelCall) (provider.Response, error) {
				switch last := call.last(); {
				case call.turns() == 0:
					return use(toolShell, shellOne, toolShell, shellTwo)
				case strings.Count(last, "was not allowed") == 2:
					return use(toolReport, `{"kind":"plan","text":"Remove the folders left over from the old build.","requests":["Remove old/one","Remove old/two"]}`)
				case strings.Contains(last, "The owner approved your plan"):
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
			if told != "The owner approved your plan. Nothing blocked has run yet." {
				t.Errorf("the task was told %q", told)
			}
			if ran := f.shellsRun(); len(ran) != 2 {
				t.Errorf("ran %q, want both commands", ran)
			}
			want := guard.Approval{Asked: "The plan: Remove the folders left over from the old build.\n1. Remove old/one\n2. Remove old/two",
				Reply: answer, Covers: guard.Cover{Tools: []string{"shell"}}}
			if approvals := f.ownerWords(task.ID).Approvals; len(approvals) == 0 || !reflect.DeepEqual(approvals[0], want) {
				t.Errorf("approvals = %+v, want first %+v", approvals, want)
			}
		})
	}
}

// A call blocked in the same step as the plan the owner was asked about
// is not asked about on its own: after a yes the task is told it was made
// before the approval, after a no it gets the owner's answer. One question
// is posted, and the call does not run.
func TestACallBlockedBesideThePlanIsNotAskedAboutInThatStep(t *testing.T) {
	two := `shell {"box":"default","cmd":"rm old/two"}`
	for answer, want := range map[string]string{
		"yes": "Blocked: " + two + " was made before the owner approved your plan in this step. It was not done.",
		"no": "Not asked again: the owner already answered about your plan in this step, and " + two +
			" was not done. Their answer:\nThe owner said no to your plan. Nothing blocked was done.",
	} {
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
			told: "The owner answered about your plan by passing something on, which is not an approval. Nothing blocked was done.",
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

// tasks.result_calls of the kernel's settings bounds the calls read for
// the account under a result: only the newest are listed.
func TestTheResultListsOnlyTheNewestCallsTheSettingsLetItRead(t *testing.T) {
	f := newFixture(t)
	f.settings.Tasks.ResultCalls = 1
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
	if got := f.lastPost().Text; got != "Listed the workspace.\n\n_Ran: files_" {
		t.Errorf("result = %q, want only the newest call", got)
	}
}

// tools.read_kb of the kernel's settings bounds what one read returns:
// a longer read is cut, and the task is told to read fewer lines.
func TestAReadOverTheSettingsSizeIsCutAndTheTaskToldSo(t *testing.T) {
	f := newFixture(t)
	f.settings.Tools.ReadKB = 1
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
	if !strings.Contains(read, "diary.txt (lines 1-100 of 100)\nline 001") || !strings.HasSuffix(read, "\n[Cut after 1.0 kB: read fewer lines at a time.]") ||
		strings.Contains(read, "line 100") {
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
