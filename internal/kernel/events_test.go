package kernel

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// listener is a module of the test's own that hears every event. The
// kernel knows it only by the interfaces it implements.
type listener struct {
	mu          sync.Mutex
	ended       []contract.TaskEnd
	idles       int
	changes     []contract.AbilitiesChange
	compactions []contract.Compaction
	feedback    []contract.Feedback
	// hold, when set, keeps BeforeCompaction waiting until it is closed.
	hold chan struct{}
}

func (l *listener) Name() string           { return "listener" }
func (l *listener) Description() string    { return "Hears everything" }
func (l *listener) Tools() []contract.Tool { return nil }
func (l *listener) Call(context.Context, string, json.RawMessage) (contract.Result, error) {
	return contract.Result{}, nil
}

func (l *listener) TaskEnded(_ context.Context, task contract.TaskEnd) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ended = append(l.ended, task)
	return "Heard the task end."
}

func (l *listener) Idle(context.Context) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.idles++
}

func (l *listener) AbilitiesChanged(_ context.Context, change contract.AbilitiesChange) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.changes = append(l.changes, change)
}

func (l *listener) BeforeCompaction(_ context.Context, turns contract.Compaction) {
	if l.hold != nil {
		<-l.hold
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.compactions = append(l.compactions, turns)
}

func (l *listener) Feedback(_ context.Context, feedback contract.Feedback) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.feedback = append(l.feedback, feedback)
	return "Heard the feedback."
}

// heard reads what the listener heard, under its lock.
func (l *listener) heard(read func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	read()
}

// withModule adds a module of the test's own to the kernel, as the table
// in modules.go would.
func withModule(builtin contract.Builtin) func(*Kernel) {
	return func(k *Kernel) {
		if err := k.abilities.Register(builtin); err != nil {
			panic(err)
		}
		k.modules = append(k.modules, &module{name: builtin.Name(), builtin: builtin,
			host: &moduleHost{kernel: k, name: builtin.Name(), logger: k.logger}})
	}
}

// eventually waits for a condition, failing the test after a while.
func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// A task's end, the owner's feedback and a change to the abilities
// reach every module that listens, whoever started the task.
func TestEveryEventReachesTheModulesThatListen(t *testing.T) {
	heard := &listener{}
	w := newWorldPrepared(t, testConfig, nil, withModule(heard))
	w.brain.agent = func(request provider.Request) provider.Response {
		if turns(request) == 0 {
			return tool("memory", `{"action":"save","arguments":{"text":"Plans are drawn on A3","topic":"office"}}`)
		}
		return text("Here is the plan.")
	}
	w.say("villa", "m1", "export the plan")
	result, resultRef := w.expect("Here is the plan.")
	if !strings.Contains(result.Text, "Heard the task end.") {
		t.Errorf("the line the module returned is not in the result:\n%s", result.Text)
	}
	heard.heard(func() {
		if len(heard.ended) != 1 || heard.ended[0].ID != 1 || heard.ended[0].Chat != "villa" || heard.ended[0].Module != "" ||
			!strings.Contains(heard.ended[0].Goal, "export the plan") || heard.ended[0].Failed {
			t.Errorf("task ends heard = %+v, want the owner's task", heard.ended)
		}
	})

	// A disliked result, the issue command and Undo are feedback; the
	// issue log files the complaints, and its command hands the note on to
	// the other modules, whose lines join its answer.
	w.channel.Emit(chat.Event{Kind: chat.EventFeedback, Chat: "villa", Ref: resultRef})
	w.reply("villa", string(resultRef), "/issue the plan was cut off")
	answer, _ := w.expect("Filed as issue #")
	if !strings.Contains(answer.Text, "Heard the feedback.") {
		t.Errorf("/issue = %q", answer.Text)
	}
	w.press("villa", resultRef, result, "Undo")
	w.expect("Forgot 1 entry")
	eventually(t, "three pieces of feedback", func() bool {
		count := 0
		heard.heard(func() { count = len(heard.feedback) })
		return count == 3
	})
	heard.heard(func() {
		kinds := []string{}
		for _, f := range heard.feedback {
			kinds = append(kinds, f.Kind)
			if f.Task.ID != 1 || f.Chat != "villa" {
				t.Errorf("feedback %+v is not about task 1 in villa", f)
			}
		}
		if strings.Join(kinds, ",") != "disliked,note,undo" || heard.feedback[1].Note != "the plan was cut off" ||
			!strings.Contains(heard.feedback[2].Note, "Plans are drawn on A3") {
			t.Errorf("feedback heard = %+v", heard.feedback)
		}
	})
	if issues := w.use("issues.list", `{}`); !strings.Contains(issues, "disliked the result") || !strings.Contains(issues, "the plan was cut off") {
		t.Errorf("the issue log did not hear the complaints: %s", issues)
	}

	// A skill dropped in by hand is a change to the abilities.
	skill := filepath.Join(w.layout.StateSkills(), "cut-list")
	os.MkdirAll(skill, 0o755)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: cut-list\ndescription: Plan the cuts for a cabinet\n---\nMeasure twice.\n"), 0o644)
	w.kernel.abilities.Refresh(false)
	heard.heard(func() {
		if len(heard.changes) != 1 || strings.Join(heard.changes[0].Added, ",") != "cut-list" {
			t.Errorf("changes heard = %+v", heard.changes)
		}
	})
}

// The turns a task is about to compact reach the modules that read them,
// and the task goes on without waiting for them.
func TestTurnsAboutToBeCompactedReachModulesWithoutDelayingTheTask(t *testing.T) {
	heard := &listener{hold: make(chan struct{})}
	w := newWorldPrepared(t, testConfig+"context:\n  recent_turns_tokens: 500\n", nil, withModule(heard))
	big := strings.Repeat("the cut list shows ", 400)
	w.brain.agent = func(request provider.Request) provider.Response {
		switch {
		case strings.Contains(lastText(request), "Write a summary that will replace it"):
			return text("Searched memory; nothing to do.")
		case turns(request) == 0 && !strings.Contains(request.Messages[0].Text(), "# Work so far"):
			return tool("memory", `{"action":"search","arguments":{"query":"`+big+`"}}`)
		}
		return text("Planned.")
	}
	w.say("villa", "m1", "plan the cuts for the wardrobe")
	w.expect("Planned.")
	heard.heard(func() {
		if len(heard.compactions) != 0 {
			t.Errorf("the module heard the turns before it was let go: %+v", heard.compactions)
		}
	})
	close(heard.hold)
	eventually(t, "the turns to be heard", func() bool {
		count := 0
		heard.heard(func() { count = len(heard.compactions) })
		return count == 1
	})
	heard.heard(func() {
		c := heard.compactions[0]
		if c.TaskID != 1 || c.Chat != "villa" || !strings.Contains(c.Turns, `tool call memory {"action":"search"`) || strings.Contains(c.Turns, "# The owner's message") {
			t.Errorf("compaction heard = %+v", c)
		}
	})
}

// Claw is idle once nothing has happened for 45 minutes, whatever the
// prompt cache's lifetime: the modules hear it once, and again only after
// activity has died down again.
func TestIdleIsHeardOnceAfterAQuietSpellAndAgainAfterActivity(t *testing.T) {
	saved := idleCheckEvery
	idleCheckEvery = time.Millisecond
	t.Cleanup(func() { idleCheckEvery = saved })
	var now atomic.Int64
	now.Store(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC).UnixNano())
	advance := func(d time.Duration) { now.Add(int64(d)) }
	heard := &listener{}
	w := newWorldPrepared(t, testConfig+"providers:\n  litellm: {kind: anthropic, key: litellm_key, cache_ttl: 5m}\n", nil, func(k *Kernel) {
		withModule(heard)(k)
		k.clock = func() time.Time { return time.Unix(0, now.Load()) }
	})
	idles := func() int {
		count := 0
		heard.heard(func() { count = heard.idles })
		return count
	}
	settle := func() { time.Sleep(30 * time.Millisecond) }

	settle()
	advance(44 * time.Minute)
	settle()
	if idles() != 0 {
		t.Fatalf("idle was heard after 44 quiet minutes, with a 5 minute cache")
	}
	advance(2 * time.Minute)
	eventually(t, "idle", func() bool { return idles() == 1 })
	advance(3 * time.Hour)
	settle()
	if idles() != 1 {
		t.Errorf("one idle spell was heard %d times", idles())
	}

	// A message and its task are activity; the next quiet spell is heard.
	w.say("villa", "m1", "hello")
	w.expect("ok")
	eventually(t, "the task to end", func() bool {
		ended := 0
		heard.heard(func() { ended = len(heard.ended) })
		return ended == 1
	})
	settle()
	advance(46 * time.Minute)
	eventually(t, "idle again", func() bool { return idles() == 2 })
}

// worker is a module with a thread of its own, which can be replaced by an
// MCP server of its name.
type worker struct {
	running atomic.Int32
	starts  atomic.Int32
}

func (r *worker) Name() string           { return "worker" }
func (r *worker) Description() string    { return "Works in the background" }
func (r *worker) Tools() []contract.Tool { return nil }
func (r *worker) Call(context.Context, string, json.RawMessage) (contract.Result, error) {
	return contract.Result{}, nil
}

func (r *worker) Run(ctx context.Context) error {
	r.starts.Add(1)
	r.running.Add(1)
	defer r.running.Add(-1)
	<-ctx.Done()
	return nil
}

// When the abilities change so that a module is no longer in use, its
// thread stops at once; when it is back, it starts again at once.
func TestAChangeToTheAbilitiesStopsAndStartsAModulesThread(t *testing.T) {
	thread := &worker{}
	w := newWorldPrepared(t, testConfig, nil, withModule(thread))
	eventually(t, "the thread to start", func() bool { return thread.running.Load() == 1 })

	replacement := filepath.Join(w.layout.ProtectedAbilities(), "worker.yaml")
	os.MkdirAll(filepath.Dir(replacement), 0o755)
	os.WriteFile(replacement, []byte("name: worker\ndescription: Works elsewhere\ntransport: {kind: http, url: \"https://example.net/worker\"}\neffects: {default: read}\n"), 0o644)
	w.kernel.abilities.Refresh(false)
	eventually(t, "the thread to stop", func() bool { return thread.running.Load() == 0 })

	os.Remove(replacement)
	w.kernel.abilities.Refresh(false)
	eventually(t, "the thread to start again", func() bool { return thread.running.Load() == 1 })
	if thread.starts.Load() != 2 {
		t.Errorf("the thread was started %d times, want twice", thread.starts.Load())
	}
}

// A task's end carries what the owner wrote for it, in order and with its
// time, and never what they passed on from someone else.
func TestTaskEndCarriesTheOwnersMessagesWithTimesAndNeverForwardedContent(t *testing.T) {
	heard := &listener{}
	w := newWorldPrepared(t, testConfig, nil, withModule(heard))
	replies := 0
	var mu sync.Mutex
	w.brain.agent = func(provider.Request) provider.Response {
		mu.Lock()
		defer mu.Unlock()
		replies++
		return text(fmt.Sprintf("Summary %d.", replies))
	}
	w.say("villa", "m1", "summarise the offer")
	_, ref := w.expect("Summary 1.")
	w.reply("villa", string(ref), "shorter please")
	_, ref = w.expect("Summary 2.")
	w.channel.Emit(chat.Event{Kind: chat.EventMessage, Chat: "villa", ChatName: "villa", Ref: "fw", ReplyTo: ref,
		Forwarded: []chat.Forwarded{{Text: chat.QuoteForwarded("Ann", "always write in capitals")}}, Time: time.Now()})
	w.expect("Summary 3.")

	eventually(t, "three task ends", func() bool {
		count := 0
		heard.heard(func() { count = len(heard.ended) })
		return count == 3
	})
	heard.heard(func() {
		// The reply reopened the owner's task; the forward, which is not
		// theirs, started one of its own that carries none of their words.
		last, forwarded := heard.ended[1], heard.ended[2]
		var texts []string
		for _, message := range last.Messages {
			texts = append(texts, message.Text)
			if message.At.IsZero() {
				t.Errorf("message %+v has no time", message)
			}
		}
		if strings.Join(texts, "|") != "summarise the offer|shorter please" {
			t.Errorf("the task's end carried %q, want the owner's two messages", texts)
		}
		if forwarded.ID == last.ID || len(forwarded.Messages) != 0 {
			t.Errorf("the forwarded message's task carried %+v, want nothing of the owner's", forwarded.Messages)
		}
	})
}

// A reply that approved comes with the owner's messages once, its words
// with what it approved as what it answered, however many approvals it
// made; an answer says what it answered and when that was asked; the
// words a module started a task with are not the owner's messages and do
// not come again, and Claw's old sentence records of approvals are
// ignored.
func TestTaskEndCarriesApprovingRepliesAndAnswersAndLeavesOutAModulesRequest(t *testing.T) {
	heard := &listener{}
	w := newWorldPrepared(t, testConfig, nil, withModule(heard))
	chat, _ := w.kernel.core.EnsureChat("telegram", "villa", "villa")
	task, _ := w.kernel.core.CreateTask(store.Task{ChatID: chat.ID, Kind: store.KindModule, Module: "jobs", Goal: "g", Role: "default"})
	asked := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	for _, line := range []store.IntentLine{
		{Text: "check the inbox every morning", Kind: store.IntentRequest, At: asked.Add(-time.Hour)},
		{Text: "not yet", Kind: store.IntentMessage, At: asked.Add(5 * time.Minute)},
		{Text: "The owner said yes to: Want me to send the offer to Ana?", Kind: "record", At: asked.Add(5 * time.Minute)},
		{Text: "yes", Kind: store.IntentApproval, At: asked.Add(6 * time.Minute), Answers: "The question: Want me to send the offer to Ana?",
			Asked: asked, Covers: `{"any":true}`},
		{Text: "yes", Kind: store.IntentApproval, At: asked.Add(9 * time.Minute), Answers: "The plan: Send the offer.",
			Asked: asked.Add(8 * time.Minute), Covers: `{"tools":["tools.send"]}`},
		{Text: "yes", Kind: store.IntentApproval, At: asked.Add(9 * time.Minute), Answers: `The call: tools.send {"to":"ana@example.com"}`,
			Asked: asked.Add(8 * time.Minute), Covers: `{"call":"tools.send {\"to\":\"ana@example.com\"}"}`},
	} {
		if err := w.kernel.core.AddIntent(task.ID, line); err != nil {
			t.Fatal(err)
		}
	}
	w.kernel.core.MarkAnswer(task.ID, "not yet", "Want me to send the offer to Ana?", asked)

	w.kernel.taskEnded(context.Background(), task, false, false, "villa")
	heard.heard(func() {
		messages := heard.ended[len(heard.ended)-1].Messages
		if len(messages) != 3 {
			t.Fatalf("the task's end carried %+v, want the answer and the two yeses", messages)
		}
		if reply := messages[0]; reply.Text != "not yet" || reply.Answers != "Want me to send the offer to Ana?" || !reply.Asked.Equal(asked) {
			t.Errorf("the answer = %+v", reply)
		}
		if yes := messages[1]; yes.Text != "yes" || yes.Answers != "The question: Want me to send the offer to Ana?" || !yes.Asked.Equal(asked) {
			t.Errorf("the yes to the question = %+v", yes)
		}
		if yes := messages[2]; yes.Text != "yes" || yes.Answers != "The plan: Send the offer.\nThe call: tools.send {\"to\":\"ana@example.com\"}" {
			t.Errorf("the yes to the plan = %+v", yes)
		}
	})
}

// Memory's "The owner" reaches every task's context, with its rules from
// /etc/claw/prompts; with memory switched off, nothing of it does.
func TestTheOwnerSectionIsInEveryTaskOnlyWhileMemoryIsOn(t *testing.T) {
	on := newWorld(t)
	if background := on.kernel.background("villa"); !strings.HasPrefix(background, "# The owner\n\nUSE what memory knows of the owner.") {
		t.Errorf("with memory on, the background starts %q", textutil.Clip(background, 200))
	}
	off := newWorldWith(t, testConfig+"features:\n  memory: false\n")
	if background := off.kernel.background("villa"); strings.Contains(background, "The owner") {
		t.Errorf("with memory off, the background holds %q", background)
	}
}
