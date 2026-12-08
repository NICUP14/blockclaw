package loop

import (
	"blockclaw/internal/contract"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"blockclaw/internal/chat"
	"blockclaw/internal/config"
	ctxbuild "blockclaw/internal/ctx"
	"blockclaw/internal/guard"
	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// scriptedModel answers model calls with a function the test supplies, and
// records every request it was given.
type scriptedModel struct {
	mu       sync.Mutex
	answer   func(call modelCall) (provider.Response, error)
	requests []modelCall
}

// modelCall is one request as the model saw it.
type modelCall struct {
	ctx     context.Context
	role    string
	request provider.Request
	// number is this call's position among all calls, starting at 1.
	number int
}

// isWorker reports whether the call comes from a worker's context.
func (c modelCall) isWorker() bool { return strings.Contains(c.first(), "# Your brief") }

// first returns the text of the conversation's opening message.
func (c modelCall) first() string { return c.request.Messages[0].Text() }

// last returns the text of the conversation's latest message, tool
// results included.
func (c modelCall) last() string {
	message := c.request.Messages[len(c.request.Messages)-1]
	var text []string
	for _, block := range message.Blocks {
		if block.Type == provider.BlockToolResult {
			text = append(text, provider.Message{Blocks: block.Content}.Text())
		} else if block.Text != "" {
			text = append(text, block.Text)
		}
	}
	return strings.Join(text, "\n")
}

// turns is the number of messages after the opening one.
func (c modelCall) turns() int { return len(c.request.Messages) - 1 }

func (m *scriptedModel) Complete(ctx context.Context, role string, request provider.Request) (provider.Result, error) {
	m.mu.Lock()
	call := modelCall{ctx: ctx, role: role, request: request, number: len(m.requests) + 1}
	m.requests = append(m.requests, call)
	answer := m.answer
	m.mu.Unlock()

	response, err := answer(call)
	if err != nil {
		return provider.Result{}, err
	}
	if response.Usage == (provider.Usage{}) {
		response.Usage = provider.Usage{Input: 1000, Output: 100}
	}
	return provider.Result{Response: response, Model: "anthropic/" + role, USD: 0.01}, nil
}

func (m *scriptedModel) calls() []modelCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]modelCall(nil), m.requests...)
}

// say is a final answer.
func say(text string) (provider.Response, error) {
	return provider.Response{Blocks: []provider.Block{provider.Text(text)}, Stop: provider.StopEnd}, nil
}

// use is a model turn that calls tools: pairs of tool name and JSON arguments.
func use(pairs ...string) (provider.Response, error) {
	var blocks []provider.Block
	for i := 0; i+1 < len(pairs); i += 2 {
		blocks = append(blocks, provider.Block{
			Type: provider.BlockToolUse, ToolID: fmt.Sprintf("tool-%d-%s", i/2, pairs[i]), ToolName: pairs[i], Input: json.RawMessage(pairs[i+1]),
		})
	}
	return provider.Response{Blocks: blocks, Stop: provider.StopToolUse}, nil
}

// fakeAbilities stands in for the ability service.
type fakeAbilities struct {
	mu     sync.Mutex
	calls  []string
	call   func(ctx context.Context, tool string, args json.RawMessage) contract.Result
	shells []string
	// protected lists each box's protected paths; writes records
	// WriteProtected as "box file: content".
	protected map[string][]string
	writes    []string
	// version counts the changes to each box's catalog.
	version map[string]int
}

func (f *fakeAbilities) ProtectedPaths(_ context.Context, box string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.protected[box], nil
}

func (f *fakeAbilities) WriteProtected(_ context.Context, box, file, content string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, fmt.Sprintf("%s %s: %s", box, file, content))
	return nil
}

func (f *fakeAbilities) protectedWrites() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.writes...)
}

// fakeBoxes are the boxes the fake offers, each a tool.
var fakeBoxes = []contract.Box{
	{Name: "browser", Description: "Browse the web"}, {Name: "cad", Description: "Draw things"},
	{Name: "mail", Description: "Read mail"}, {Name: "memory", Description: "Remember facts"},
	{Name: "reminders", Description: "Set reminders"}, {Name: "joinery", Description: "Read joinery files"},
}

// Use records a tool's full name, as Call does; catalog returns the
// box's catalog, which changes with f.version.
func (f *fakeAbilities) Use(ctx context.Context, name, action string, args json.RawMessage) (contract.Result, error) {
	if action == contract.CatalogAction {
		return contract.TextResult("catalog of " + name + " " + f.CatalogVersion(name)), nil
	}
	if !strings.Contains(action, ".") {
		action = name + "." + action
	}
	return f.Call(ctx, action, args)
}

func (f *fakeAbilities) CatalogVersion(box string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprintf("v%d", f.version[box])
}

// change makes a box's catalog say something else.
func (f *fakeAbilities) change(box string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.version == nil {
		f.version = map[string]int{}
	}
	f.version[box]++
}

func (f *fakeAbilities) Call(ctx context.Context, tool string, args json.RawMessage) (contract.Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, tool)
	handler := f.call
	f.mu.Unlock()
	if handler != nil {
		return handler(ctx, tool, args), nil
	}
	return contract.TextResult("result of " + tool), nil
}

func (f *fakeAbilities) LoadSkill(name string) (string, error) { return "instructions of " + name, nil }

func (f *fakeAbilities) Shell(_ context.Context, box, command, dir string, taskID int64) (contract.Result, error) {
	f.mu.Lock()
	f.shells = append(f.shells, fmt.Sprintf("%s %d %s: %s", box, taskID, dir, command))
	f.mu.Unlock()
	return contract.TextResult("ran " + command), nil
}

// shellsRun returns the shell commands that ran, as
// "box task dir: command".
func (f *fixture) shellsRun() []string {
	f.abilities.mu.Lock()
	defer f.abilities.mu.Unlock()
	return append([]string(nil), f.abilities.shells...)
}

func (f *fakeAbilities) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// fixture is an engine wired to fakes, with a real store, guard and hub.
type fixture struct {
	t         *testing.T
	engine    *Engine
	model     *scriptedModel
	abilities *fakeAbilities
	channel   *chat.Fake
	hub       *chat.Hub
	core      *store.Core
	audit     *store.Audit
	// ended records how every task ended, as "module/label failed done",
	// and postedIn the chat each one's result was posted in.
	ended    []string
	postedIn []string
	// compacted holds the turns handed over before each compaction.
	compacted []string
	layout    paths.Layout
	config    config.Config
	// settings are the kernel's settings the engine is given.
	settings config.KernelSettings
	chat     store.Chat
	judge    *judge

	mu sync.Mutex
	// added are boxes created while the fixture runs.
	added    []contract.Box
	problems []contract.Problem
	spent    []string
	stop     context.CancelFunc
	stopped  chan struct{}
}

type judge struct {
	allow bool
	// decide, when set, judges instead of allow; asked records what it
	// was asked, and words the agent's words beside each call.
	decide func(origin guard.Origin, action guard.Action) bool
	// note is the note the classifier adds to every judgement.
	note string
	// err, when set, is the classifier failing after it was asked.
	err   error
	mu    sync.Mutex
	asked []string
	words []string
}

func (j *judge) Judge(_ context.Context, origin guard.Origin, action guard.Action) (guard.Judgement, error) {
	allow := j.allow
	if j.decide != nil {
		allow = j.decide(origin, action)
		j.mu.Lock()
		j.asked = append(j.asked, string(action.Args))
		j.words = append(j.words, action.Words)
		j.mu.Unlock()
	}
	return guard.Judgement{Allow: allow, Reason: "the test's classifier said so", Note: j.note}, j.err
}

// heard returns the calls the judge was asked about and the agent's words
// beside each.
func (j *judge) heard() (asked, words []string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]string(nil), j.asked...), append([]string(nil), j.words...)
}

const fixtureRules = `
default_effect: external
`

// newFixture builds everything but does not start the engine.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{
		t:         t,
		model:     &scriptedModel{answer: func(modelCall) (provider.Response, error) { return say("ok") }},
		abilities: &fakeAbilities{},
		channel:   chat.NewFake("telegram"),
		layout:    paths.Under(root),
		config:    config.Default(),
		settings:  config.KernelDefaults(),
		judge:     &judge{allow: true},
	}
	f.config.Channels = map[string]config.Channel{"telegram": {Token: "t", Settings: map[string]any{"owner_ids": []any{1}}}}
	// The shipped config.yaml's sizes, which the defaults do not hold.
	f.config.Models = map[string]config.Model{}
	for _, models := range f.config.Roles {
		for _, model := range models {
			f.config.Models[model] = config.Model{Context: 1_000_000, Output: 128_000}
		}
	}
	for _, dir := range []string{f.layout.Etc, f.layout.State, f.layout.Workspace()} {
		os.MkdirAll(dir, 0o755)
	}
	os.MkdirAll(filepath.Dir(f.layout.SystemPrompt()), 0o755)
	os.WriteFile(f.layout.SystemPrompt(), []byte("You are Claw."), 0o644)
	os.WriteFile(f.layout.Prompt("compact"), []byte("Shorten the summary."), 0o644)
	// The words of a long task's summary and of the chat's log are the
	// shipped files, as on a host.
	for _, name := range []string{"task-compact", "chat-log"} {
		shipped, err := os.ReadFile(filepath.Join("..", "..", "etc", "prompts", name+".md"))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(f.layout.Prompt(name), shipped, 0o644)
	}
	os.WriteFile(f.layout.RulesFile(), []byte(fixtureRules), 0o644)

	var err error
	if f.core, err = store.OpenCore(f.layout.DB("core")); err != nil {
		t.Fatal(err)
	}
	if f.audit, err = store.OpenAudit(f.layout.DB("audit")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		f.shutdown()
		f.audit.Close()
		f.core.Close()
	})
	f.chat, _ = f.core.EnsureChat("telegram", "chat:7", "villa")
	f.hub = chat.NewHub(chat.HubOptions{
		Channels: []chat.Channel{f.channel}, Core: f.core,
		Config: func() config.Config { return f.config }, ScratchDir: filepath.Join(f.layout.Workspace(), "tmp"),
	})
	f.build()
	return f
}

// build creates a new engine over the same store, as a restart would.
func (f *fixture) build() {
	guardian, err := guard.New(guard.Options{RulesPath: f.layout.RulesFile(), Judge: f.judge, Audit: f.audit})
	if err != nil {
		f.t.Fatal(err)
	}
	builder := &ctxbuild.Builder{
		PromptPath: f.layout.SystemPrompt(),
		Overview:   func() string { return "# Skills\n- drafting: Draw plans\n" },
		Tools:      func() []provider.ToolDef { return Tools(f.boxes(), nil) },
	}
	f.engine = New(Options{
		Config: func() config.Config { return f.config }, Settings: func() config.KernelSettings { return f.settings },
		Layout: f.layout, Core: f.core, Audit: f.audit, Model: f.model, Abilities: f.abilities, Guard: guardian,
		Builder: builder, Messenger: f.hub,
		Finished: func(_ context.Context, task store.Task, failed, done bool, postedIn string) string {
			f.mu.Lock()
			f.ended = append(f.ended, fmt.Sprintf("%s/%s %v %v", task.Module, task.Label, failed, done))
			f.postedIn = append(f.postedIn, postedIn)
			f.mu.Unlock()
			if done {
				return "This watch has ended."
			}
			return ""
		},
		Compacting: func(_ context.Context, task store.Task, turns []string) {
			f.mu.Lock()
			f.compacted = append(f.compacted, fmt.Sprintf("task %d: %s", task.ID, strings.Join(turns, "\n\n")))
			f.mu.Unlock()
		},
		Spent: func(_ context.Context, purpose, role string, _ provider.Result) {
			f.mu.Lock()
			f.spent = append(f.spent, purpose+"/"+role)
			f.mu.Unlock()
		},
		Report: func(problem contract.Problem) {
			f.mu.Lock()
			f.problems = append(f.problems, problem)
			f.mu.Unlock()
		},
	})
}

// boxes are the boxes offered now: the fake's, and any a test
// added since.
func (f *fixture) boxes() []contract.Box {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append(append([]contract.Box(nil), fakeBoxes...), f.added...)
}

// start runs the engine in the background.
func (f *fixture) start() {
	ctx, cancel := context.WithCancel(context.Background())
	f.stop, f.stopped = cancel, make(chan struct{})
	engine, stopped := f.engine, f.stopped
	go func() {
		engine.Run(ctx)
		close(stopped)
	}()
}

// shutdown stops the engine the way the kernel being killed would: tasks
// in progress are not marked finished.
func (f *fixture) shutdown() {
	if f.stop == nil {
		return
	}
	f.stop()
	<-f.stopped
	f.stop = nil
}

// submit starts a task from a chat message.
func (f *fixture) submit(text string) store.Task {
	f.t.Helper()
	task, err := f.engine.Submit(context.Background(), Submission{Chat: f.chat, Text: text})
	if err != nil {
		f.t.Fatal(err)
	}
	return task
}

// await waits until a task reaches one of the given states.
func (f *fixture) await(taskID int64, states ...store.TaskStatus) store.Task {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		task, err := f.core.Task(taskID)
		if err != nil {
			f.t.Fatal(err)
		}
		for _, state := range states {
			if task.Status == state {
				return task
			}
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("task %d is %s after 10s, want one of %v", taskID, task.Status, states)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// run submits a message and waits for the task to finish.
func (f *fixture) run(text string) store.Task {
	f.t.Helper()
	task := f.submit(text)
	return f.await(task.ID, store.TaskDone, store.TaskFailed, store.TaskStopped)
}

// eventually waits for a condition.
func (f *fixture) eventually(what string, condition func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting for: %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// posts returns the non-status messages sent to the owner. The fake
// channel records status messages too; those are silent and start with
// the "On it" line or one of the closing labels.
func (f *fixture) posts() []chat.Out {
	var posts []chat.Out
	for _, out := range f.channel.Sent() {
		if strings.HasPrefix(out.Text, "**On it (#") {
			continue
		}
		posts = append(posts, out)
	}
	return posts
}

// ownerWords reads back what counts as the owner's words in a task, as a
// run of it after a restart would: their messages and their approvals.
func (f *fixture) ownerWords(taskID int64) guard.Origin {
	f.t.Helper()
	task, err := f.core.Task(taskID)
	if err != nil {
		f.t.Fatal(err)
	}
	var origin guard.Origin
	if err := f.engine.ownerWords(task, &origin); err != nil {
		f.t.Fatal(err)
	}
	return origin
}

// asked lists what the owner was shown for each approval.
func asked(approvals []guard.Approval) []string {
	var shown []string
	for _, approval := range approvals {
		shown = append(shown, approval.Asked)
	}
	return shown
}

func (f *fixture) lastPost() chat.Out {
	f.t.Helper()
	posts := f.posts()
	if len(posts) == 0 {
		f.t.Fatal("nothing was posted to the owner")
	}
	return posts[len(posts)-1]
}

func (f *fixture) reported() []contract.Problem {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]contract.Problem(nil), f.problems...)
}

// storedMessages returns a task's persisted context.
func (f *fixture) storedMessages(taskID int64) []provider.Message {
	f.t.Helper()
	raw, err := f.core.Messages(taskID)
	if err != nil {
		f.t.Fatal(err)
	}
	messages := make([]provider.Message, len(raw))
	for i, encoded := range raw {
		if err := json.Unmarshal(encoded, &messages[i]); err != nil {
			f.t.Fatal(err)
		}
	}
	return messages
}
