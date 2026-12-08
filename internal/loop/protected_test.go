package loop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

const protectedWrite = `{"action":"write","path":"state/protected/.imap-mcp/accounts.json","content":"[{\"host\":\"imap.example.com\"}]"}`

// answeredWrite stands in for the classifier reading the owner's answer
// about exactly a protected write: it sees that answer alone.
func answeredWrite(origin guard.Origin, action guard.Action) bool {
	return action.OwnersAnswer && slices.ContainsFunc(origin.Approvals, func(approval guard.Approval) bool {
		return approval.Covers.Call == action.Quoted && replyApproves(approval)
	})
}

// A write to a box's protected configuration is judged by no rule: it
// goes to the owner with the box, the path and the whole content. Their
// answer is recorded against exactly that write, and the classifier,
// shown that answer alone, lets it through when it says yes: it writes
// exactly that, through the box.
func TestAProtectedWriteAsksTheOwnerAndTheirYesWritesExactlyIt(t *testing.T) {
	f := newFixture(t)
	f.abilities.protected = map[string][]string{"protected": {".imap-mcp/accounts.json"}}
	f.judge.decide = answeredWrite
	var told string
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.turns() == 0 {
			return use(toolFiles, protectedWrite)
		}
		told = call.last()
		return say("Set up.")
	}
	f.start()
	task := f.submit("set my mailbox to imap.example.com")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })
	question := f.lastPost().Text
	for _, want := range []string{"Claw wants to: write .imap-mcp/accounts.json in the protected configuration of the protected box",
		`[{"host":"imap.example.com"}]`, "Reply yes"} {
		if !strings.Contains(question, want) {
			t.Errorf("question %q lacks %q", question, want)
		}
	}
	if writes := f.abilities.protectedWrites(); len(writes) != 0 || len(f.judge.asked) != 0 {
		t.Fatalf("written (%q) or judged (%q) before the owner answered", writes, f.judge.asked)
	}
	if err := f.engine.Continue(context.Background(), task.ID, "Da", nil); err != nil {
		t.Fatal(err)
	}
	f.await(task.ID, store.TaskDone)

	if writes := f.abilities.protectedWrites(); len(writes) != 1 || writes[0] != `protected .imap-mcp/accounts.json: [{"host":"imap.example.com"}]` {
		t.Errorf("writes = %q, want exactly the approved content", writes)
	}
	if !strings.Contains(told, "The owner's answer allows it. Wrote") {
		t.Errorf("the model was told %q", told)
	}
	if len(f.judge.asked) != 1 {
		t.Errorf("the classifier was asked %q, want the write once, on the owner's answer", f.judge.asked)
	}
	calls, err := f.audit.Calls(store.CallFilter{TaskID: task.ID, Tool: toolFiles})
	if err != nil || len(calls) != 1 || calls[0].DecidedBy != store.DecidedByClassifier || calls[0].Verdict != store.VerdictAllow || !calls[0].OK {
		t.Errorf("audit = %+v (%v), want one allowed call, the classifier reading the owner's answer", calls, err)
	}
}

// A classifier that fails after the owner answered writes nothing: the
// guard fails closed on the owner's answer too.
func TestAProtectedWriteIsNotWrittenWhenTheClassifierFailsOnTheAnswer(t *testing.T) {
	f := newFixture(t)
	f.abilities.protected = map[string][]string{"protected": {".imap-mcp"}}
	f.judge.decide = answeredWrite
	f.judge.err = errors.New("provider down")
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.turns() == 0 {
			return use(toolFiles, protectedWrite)
		}
		return say(call.last())
	}
	f.start()
	task := f.submit("set my mailbox to imap.example.com")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })
	if err := f.engine.Continue(context.Background(), task.ID, "yes", nil); err != nil {
		t.Fatal(err)
	}
	done := f.await(task.ID, store.TaskDone)
	if writes := f.abilities.protectedWrites(); len(writes) != 0 {
		t.Errorf("wrote %q though the classifier failed", writes)
	}
	if !strings.Contains(done.Result, "The write was not done") {
		t.Errorf("the model was told %q", done.Result)
	}
}

func TestCoversTakesAFolderWithWhatIsInIt(t *testing.T) {
	if !covers([]string{".imap-mcp"}, ".imap-mcp/accounts.json") || covers([]string{".imap-mcp"}, ".imap-mcp-old") || !covers([]string{"a/b"}, "a/b") {
		t.Error("covers is wrong")
	}
}

// A no, read by the classifier, writes nothing.
func TestAProtectedWriteTheOwnerRefusesIsNotWritten(t *testing.T) {
	f := newFixture(t)
	f.abilities.protected = map[string][]string{"protected": {".imap-mcp"}}
	f.judge.decide = answeredWrite
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.turns() == 0 {
			return use(toolFiles, protectedWrite)
		}
		return say(call.last())
	}
	f.start()
	task := f.submit("set my mailbox")
	f.await(task.ID, store.TaskWaiting)
	f.eventually("the question", func() bool { return len(f.posts()) == 1 })
	if err := f.engine.Continue(context.Background(), task.ID, "no", nil); err != nil {
		t.Fatal(err)
	}
	done := f.await(task.ID, store.TaskDone)
	if writes := f.abilities.protectedWrites(); len(writes) != 0 {
		t.Errorf("writes = %q after a no", writes)
	}
	if !strings.Contains(done.Result, "The owner answered: no\n") || !strings.Contains(done.Result, "The write was not done") {
		t.Errorf("result = %q", done.Result)
	}
}

// The rest of a state stays read-only, protected or not; a worker, a file
// whose question would not fit one message of the owner's channel, and an
// append never reach the owner.
func TestOnlyTheLeadWritesProtectedConfigurationAndOnlyThere(t *testing.T) {
	f := newFixture(t)
	// The owner's channel takes 1000 characters a message: the file and
	// the question about it must fit one.
	f.channel.Limits.MaxText = 1000
	f.abilities.protected = map[string][]string{"protected": {".imap-mcp/accounts.json"}}
	steps := []string{
		`{"action":"write","path":"state/protected/.imap-mcp/.key","content":"x"}`,
		`{"action":"write","path":"state/protected/.bashrc","content":"x"}`,
		`{"action":"write","path":"state/web/.bashrc","content":"x"}`,
		`{"action":"append","path":"state/protected/.imap-mcp/accounts.json","content":"x"}`,
		`{"action":"write","path":"state/protected/.imap-mcp/accounts.json","content":"` + strings.Repeat("x", 950) + `"}`,
	}
	var results []string
	var toldWorker string
	f.model.answer = func(call modelCall) (provider.Response, error) {
		switch {
		case call.isWorker() && call.turns() == 0:
			return use(toolFiles, protectedWrite)
		case call.isWorker():
			toldWorker = call.last()
			return say("could not")
		}
		if call.turns() > 0 {
			results = append(results, call.last())
		}
		if step := call.turns() / 2; step < len(steps) {
			return use(toolFiles, steps[step])
		}
		if step := call.turns() / 2; step == len(steps) {
			return use(toolSpawn, `{"brief":"write the account file"}`)
		}
		return say("done")
	}
	f.start()
	f.run("change the settings")

	wants := []string{"not protected configuration of protected, which is only: .imap-mcp/accounts.json", "not protected configuration of protected",
		"read-only here", "written whole", "characters too long for one"}
	if len(results) < len(wants) {
		t.Fatalf("results = %q", results)
	}
	for i, want := range wants {
		if !strings.Contains(results[i], want) {
			t.Errorf("step %d: %q, want %q", i, results[i], want)
		}
	}
	if !strings.Contains(toldWorker, "a worker cannot ask them") {
		t.Errorf("the worker was told %q", toldWorker)
	}
	for _, post := range f.posts() {
		if strings.Contains(post.Text, "Claw wants to") {
			t.Errorf("the owner was asked: %q", post.Text)
		}
	}
	if writes := f.abilities.protectedWrites(); len(writes) != 0 {
		t.Errorf("writes = %q", writes)
	}
}
