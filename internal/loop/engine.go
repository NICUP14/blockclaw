// Package loop is the agent loop: plan, act, check, repeat.
//
// Every message from the owner and every run of a scheduled job becomes a
// task. A task runs to completion on its own, in a context built fresh
// from its chat's summary, and is persisted step by step so that it
// survives a restart of the kernel. A lead task may spawn workers, which
// run the same loop in their own small contexts.
//
// The loop itself knows nothing about any kind of request. It offers the
// model five core tools, one tool per box that holds abilities and
// one per built-in in use; how a kind of request is approached lives in
// skills.
package loop

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"blockclaw/internal/assist"
	"blockclaw/internal/chat"
	"blockclaw/internal/config"
	"blockclaw/internal/contract"
	ctxbuild "blockclaw/internal/ctx"
	"blockclaw/internal/guard"
	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
	"blockclaw/internal/secrets"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// Model is the part of provider.Roles the loop needs.
type Model interface {
	Complete(ctx context.Context, role string, req provider.Request) (provider.Result, error)
}

// Abilities is the part of the ability service the tools use.
type Abilities interface {
	// Use runs an action of a box's or a built-in's tool: a
	// box's catalog, one of its tools as ability.tool, or a
	// built-in's tool by its name.
	Use(ctx context.Context, tool, action string, args json.RawMessage) (contract.Result, error)
	// CatalogVersion identifies what a box's catalog says, apart from
	// the health of its abilities; "" when the box is gone.
	CatalogVersion(box string) string
	LoadSkill(name string) (string, error)
	// Shell runs a command line in a box ("" for the shell
	// box), in dir or else the task's work folder there.
	Shell(ctx context.Context, box, command, dir string, taskID int64) (contract.Result, error)
	// ProtectedPaths lists a box's protected configuration, relative
	// to its state; WriteProtected replaces one such file, which only the
	// owner's answer about exactly that write, read as approving it,
	// leads to.
	ProtectedPaths(ctx context.Context, box string) ([]string, error)
	WriteProtected(ctx context.Context, box, file, content string) error
}

// Checker checks a result against what ran. *assist.Assistant is one.
type Checker interface {
	CheckResult(ctx context.Context, input assist.ResultInput) (assist.ResultVerdict, error)
}

// Messenger delivers the loop's messages to the owner. *chat.Hub is one.
type Messenger interface {
	Status(ctx context.Context, chat store.Chat, taskID int64, text string, milestone bool)
	EndStatus(ctx context.Context, chat store.Chat, taskID int64, text string)
	Send(ctx context.Context, chat store.Chat, post chat.Post) (chat.Ref, error)
	// ChatNamed returns the named chat of the given name, opening it
	// the first time. own is false when the home chat stands in for it: a
	// post there is headed by the chat's name (chat.Heading).
	ChatNamed(ctx context.Context, name string) (chat store.Chat, own bool, err error)
	// CheckFiles reports the first file the chat's channel cannot send,
	// so the agent hears about it while it can still deliver another way.
	CheckFiles(chat store.Chat, files []string) error
	// Room is how much more text one message of the chat's channel takes
	// with the post: negative when the post is over the channel's limit.
	Room(chat store.Chat, post chat.Post) int
	// CommandText is how the owner gives the named command on a channel.
	CommandText(channel, name string) string
}

// Options configures an Engine.
type Options struct {
	Config func() config.Config
	// Settings returns the kernel's settings in force (/etc/claw/kernel/
	// config.yaml): what the files tool returns, a result's caps, how many
	// cut-off answers a task survives. Nil means the defaults.
	Settings  func() config.KernelSettings
	Layout    paths.Layout
	Core      *store.Core
	Audit     *store.Audit
	Model     Model
	Abilities Abilities
	Guard     *guard.Guard
	Builder   *ctxbuild.Builder
	Messenger Messenger
	// Finished, when set, hears how every task ended, before its result is
	// delivered; what it returns is added to the result. done is set when
	// the task reported that its purpose is fulfilled; postedIn names the
	// chat the result is posted in, "" when nothing is posted.
	Finished func(ctx context.Context, task store.Task, failed, done bool, postedIn string) string
	// Compacting, when set, is given the turns of a task that are about to
	// be folded into a summary, as text with secrets scrubbed, each part
	// whole, oldest first. It must return at once: the task is waiting.
	Compacting func(ctx context.Context, task store.Task, turns []string)
	// Spent is told what every model call cost, for the budget.
	Spent func(ctx context.Context, purpose, role string, result provider.Result)
	// Report receives problems worth an issue.
	Report func(contract.Problem)
	// Redact scrubs secret values from text bound for the owner.
	Redact func(string) string
	// Secrets holds the secrets a message to the owner may carry, which
	// the guard checks and records each use of (checkMessage). Without it
	// no placeholder in a message is ever filled in.
	Secrets *secrets.Store
	// Checker compares each result with what actually ran before it is
	// delivered (assist.Assistant). It is used when assist.check is on.
	Checker Checker
	// ModuleFolders are folders in the workspace that modules keep and
	// trust, such as notes stamped with where each line came from. The
	// files tool reads them but never writes there: changes go through
	// the module's own tools.
	ModuleFolders []string
	// OwnerFolders are the owner's folders and single files that only
	// root writes, such as the owner's skills or config.yaml, keyed by
	// every path the agent may know one by (its path on the host, or where
	// instances see it). The files tool reads and lists them, and never
	// writes there.
	OwnerFolders map[string]string
	Logger       *slog.Logger
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Engine runs tasks.
type Engine struct {
	Options

	mu      sync.Mutex
	pending []int64         // queued task ids, oldest first
	running map[int64]*run  // tasks being worked on
	wake    chan struct{}   // nudges the dispatcher
	workers chan struct{}   // one token per worker that may run at once
	lifeCtx context.Context // cancelled when the kernel shuts down
	done    sync.WaitGroup  // running tasks, for a clean shutdown
	// follow serialises follow-ups to tasks that are not running, so two
	// of them never reopen the same task at once.
	follow sync.Mutex
}

// settings returns the kernel's settings in force.
func (e *Engine) settings() config.KernelSettings { return config.KernelSettingsOf(e.Settings) }

// readBytes is the most one file read returns: the input guard
// (limits.input_tokens), in bytes.
func (e *Engine) readBytes() int { return provider.TextBytes(e.Config().Limits.InputTokens) }

// run is the engine's handle on one running task.
type run struct {
	cancel context.CancelFunc
	// stopped is set when the owner asked for the task to stop, as opposed
	// to the kernel shutting down, after which the task must resume.
	stopped bool
	// inbox holds messages the owner sent while the task was working. Each
	// is also in the store until the task has it for good.
	inbox []inboxItem
	// answer receives the owner's reply while the task waits for one.
	answer chan inboxItem
	// parked is set while the task waits for the owner: it holds no task
	// slot then. resume is closed when the dispatcher gives it one back.
	parked bool
	resume chan struct{}
	view   TaskView
}

// inboxItem is a message from the owner to a running task.
type inboxItem struct {
	id int64 // its row in the store's inbox
	// text is the message as the model sees it.
	text string
	// intent is what of it counts as the owner's words, which their
	// actions are checked against: empty for content passed on, files
	// without a word, and a message read back from the store, whose words
	// the store's intent already holds.
	intent string
	// words is what the owner wrote, alone: what says yes or no to a
	// question.
	words string
	// untrusted marks content the owner passed on rather than wrote.
	untrusted bool
	// wordless marks files the owner sent without a word: no intent.
	wordless bool
}

// TaskView describes a task for /status.
type TaskView struct {
	ID      int64
	Chat    string
	Goal    string
	Status  store.TaskStatus
	Step    int
	Workers []WorkerView
	Started time.Time
	Tokens  int64
	CostUSD float64
}

// WorkerView describes a worker for /status.
type WorkerView struct {
	Brief string
	State string
}

// New returns an engine. Call Run to start it.
func New(opts Options) *Engine {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Spent == nil {
		opts.Spent = func(context.Context, string, string, provider.Result) {}
	}
	if opts.Report == nil {
		opts.Report = func(contract.Problem) {}
	}
	if opts.Redact == nil {
		opts.Redact = func(text string) string { return text }
	}
	return &Engine{
		Options: opts,
		running: map[int64]*run{},
		wake:    make(chan struct{}, 1),
		workers: make(chan struct{}, max(1, opts.Config().Limits.Workers)),
		lifeCtx: context.Background(),
	}
}

// Submission is a request to start a task.
type Submission struct {
	Chat store.Chat
	// Text is the owner's message, or the goal a module gave.
	Text string
	// Words is what the owner wrote, alone, when Text holds more, such as
	// the context lines of the replies it answers: what the task is named
	// by (TaskName). Empty means Text.
	Words string
	// ReplyingTo is Claw's message the owner's words answer. The task
	// sees it quoted before them, to act on what it is about; it is never
	// what the owner asked for.
	ReplyingTo string
	// Files are attachments the channel saved; they are moved into the
	// task's folder.
	Files []chat.File
	// Recall holds the recalled items picked for the task, each module's
	// under its heading; nil means the task recalls by the words of its
	// goal.
	Recall []contract.Recalled
	// Untrusted says Text was passed on by the owner (a forwarded message)
	// rather than written by them. Text is not recorded as what the owner
	// asked for, and the model sees it as quoted content, not as
	// instructions.
	Untrusted bool
	// PassedOn holds what the owner passed on together with Text, their own
	// words on it, such as forwards with a comment. Text alone is what the
	// owner asked for, and the goal quotes each as content, not as
	// instructions.
	PassedOn []string
	// Continues is the earlier task the owner's words reply to, once its
	// context has gone cold: the new task is linked to it, starts knowing
	// it, and counts its owner's words as the owner's (see Task.Continues).
	Continues int64
	// Role is the model role; empty or unknown means default. The work
	// decides it: the quick pass sends a simple request to the fast role, a
	// job names its own.
	Role string

	// The fields below describe work a module started rather than the
	// owner (see contract.TaskRequest).

	// Module names the module; it hears how the task ended.
	Module string
	// Label is what the task is a run of, such as a job's name.
	Label string
	// Intent is what the owner asked for, in their own words, which the
	// task's actions are checked against. Empty means nothing counts as
	// the owner's request: a module's goal is never taken for it.
	Intent   []string
	ReadOnly bool
	// Level says whether the task's result makes the phone buzz.
	Level contract.Level
	// Ran are the calls the module made for the task before it started
	// (contract.TaskRequest.Ran).
	Ran []contract.Call
}

// Submit creates a task and queues it. It returns at once: the status
// message is on its way before any model is asked.
func (e *Engine) Submit(ctx context.Context, submission Submission) (store.Task, error) {
	task := store.Task{
		ChatID:    submission.Chat.ID,
		Kind:      store.KindChat,
		Goal:      strings.TrimSpace(submission.Text),
		Role:      config.RoleDefault,
		Continues: submission.Continues,
		Created:   e.Now(),
	}
	intent, intentKind := []string{task.Goal}, store.IntentMessage
	if submission.Untrusted && submission.Module == "" && task.Goal != "" {
		task.Goal, intent = passedOn(task.Goal), nil
	}
	if len(submission.PassedOn) > 0 && submission.Module == "" {
		quoted := []string{task.Goal}
		for _, content := range submission.PassedOn {
			if strings.TrimSpace(content) != "" {
				quoted = append(quoted, passedOn(content))
			}
		}
		task.Goal = strings.TrimSpace(strings.Join(quoted, "\n\n"))
	}
	if submission.Module == "" && !submission.Untrusted {
		task.Goal = replyingTo(submission.ReplyingTo, task.Goal)
	}
	if submission.Module != "" {
		task.Kind, task.Module, task.Label = store.KindModule, submission.Module, submission.Label
		task.ReadOnly, task.Level = submission.ReadOnly, string(submission.Level)
		// Work a module started is judged against what the owner wrote when
		// asking for it, and nothing else.
		intent, intentKind = submission.Intent, store.IntentRequest
	}
	if _, known := e.Config().Roles[submission.Role]; known {
		task.Role = submission.Role
	}
	if task.Goal == "" && len(submission.Files) == 0 {
		return store.Task{}, errors.New("there is nothing to do: the message is empty")
	}
	// Files without a word are not a request: the task asks what to do
	// with them first (askAboutFiles), and nothing counts as intent yet.
	filesOnly := submission.filesOnly()
	if filesOnly {
		intent = nil
	}

	lines := make([]store.IntentLine, len(intent))
	for i, line := range intent {
		lines[i] = store.IntentLine{Text: line, Kind: intentKind, At: task.Created}
	}
	words := strings.TrimSpace(submission.Words)
	if submission.Module != "" || submission.Untrusted {
		words = ""
	}
	var recall, ran []byte
	if submission.Recall != nil {
		recall, _ = json.Marshal(submission.Recall)
	}
	if submission.Module != "" && len(submission.Ran) > 0 {
		ran, _ = json.Marshal(submission.Ran)
	}
	// The task, its intent and its keys are stored together: the engine's
	// start picks up every queued task it finds, and must never find one
	// without the owner's words.
	task, err := e.Core.CreateTaskWith(task, lines, func(id int64) map[string]string {
		keys := map[string]string{}
		if filesOnly {
			keys[filesOnlyKey(id)] = "1"
		}
		if words != "" {
			keys[wordsKey(id)] = words
		}
		if recall != nil {
			keys[recallKey(id)] = string(recall)
		}
		if ran != nil {
			keys[ranBeforeKey(id)] = string(ran)
		}
		return keys
	})
	if err != nil {
		return store.Task{}, err
	}
	if _, err := e.receiveFiles(task.ID, submission.Files); err != nil {
		e.Logger.Error("could not move attachments into the task folder", "task", task.ID, "error", err)
	}
	if err := e.Core.TouchChat(submission.Chat.ID, e.Now()); err != nil {
		e.Logger.Error("could not record chat activity", "error", err)
	}

	e.enqueue(task.ID)
	if task.Kind == store.KindChat {
		e.Messenger.Status(ctx, submission.Chat, task.ID, e.queuedStatus(submission.Chat, task), true)
	}
	return task, nil
}

// receiveFiles moves attachments into the task's "in" folder and returns
// their new paths.
func (e *Engine) receiveFiles(taskID int64, files []chat.File) ([]string, error) {
	inDir := e.Layout.TaskIn(taskID)
	if err := os.MkdirAll(inDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(e.Layout.TaskOut(taskID), 0o755); err != nil {
		return nil, err
	}
	var moved []string
	for _, file := range files {
		if file.Path == "" {
			continue
		}
		target := uniquePath(filepath.Join(inDir, filepath.Base(file.Name)))
		if err := moveFile(file.Path, target); err != nil {
			return moved, err
		}
		moved = append(moved, target)
	}
	return moved, nil
}

// uniquePath returns path, or path with a counter before its extension
// when a file of that name already exists.
func uniquePath(path string) string {
	if _, err := os.Lstat(path); err != nil {
		return path
	}
	extension := filepath.Ext(path)
	stem := strings.TrimSuffix(path, extension)
	for n := 2; ; n++ {
		candidate := fmt.Sprintf("%s-%d%s", stem, n, extension)
		if _, err := os.Lstat(candidate); err != nil {
			return candidate
		}
	}
}

// moveFile renames a file, copying it instead when the two paths are on
// different filesystems.
func moveFile(from, to string) error {
	if err := os.Rename(from, to); err == nil {
		return nil
	}
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(target, source); err != nil {
		target.Close()
		return err
	}
	if err := target.Close(); err != nil {
		return err
	}
	return os.Remove(from)
}

// FollowUp is a message from the owner to an existing task.
type FollowUp struct {
	// Text is what counts as the owner's words: what they wrote, after any
	// context the chat layer gave it.
	Text string
	// Words is what the owner wrote, alone, when Text holds more: what
	// says yes or no to a question. Empty means Text.
	Words string
	// ReplyingTo is Claw's message the owner's words answer, when the
	// task has not seen it: the task sees it quoted before them, never as
	// the owner's words.
	ReplyingTo string
	// Files are attachments the channel saved; they are moved into the
	// task's folder.
	Files []chat.File
	// Untrusted says Text was passed on by the owner (a forwarded message)
	// rather than written by them: it is not recorded as what the owner
	// asked for, and the model sees it as quoted content.
	Untrusted bool
}

// Continue adds a message the owner wrote to an existing task.
func (e *Engine) Continue(ctx context.Context, taskID int64, text string, files []chat.File) error {
	return e.ContinueWith(ctx, taskID, FollowUp{Text: text, Files: files})
}

// ContinueWith adds a message from the owner to an existing task.
//
// What that means depends on the task's state: a task waiting for an
// answer receives it; a running task sees the message at its next step;
// a finished task is picked up again with the message as a follow-up.
func (e *Engine) ContinueWith(ctx context.Context, taskID int64, follow FollowUp) error {
	text := strings.TrimSpace(follow.Text)
	moved, err := e.receiveFiles(taskID, follow.Files)
	if err != nil {
		e.Logger.Error("could not move attachments into the task folder", "task", taskID, "error", err)
	}
	if len(moved) > 0 {
		text = strings.TrimSpace(text + "\n\nAttached files:\n- " + strings.Join(moved, "\n- "))
	}
	if text == "" {
		return nil
	}
	item := inboxItem{text: text, words: strings.TrimSpace(textutil.Or(follow.Words, follow.Text)),
		untrusted: follow.Untrusted, wordless: strings.TrimSpace(follow.Text) == ""}
	// Files without a word of the owner's are not intent: only their words are.
	if !item.untrusted && !item.wordless {
		item.intent = text
		if err := e.Core.AddIntent(taskID, store.IntentLine{Text: text, Kind: store.IntentMessage, At: e.Now()}); err != nil {
			return err
		}
		item.text = replyingTo(follow.ReplyingTo, text)
	}
	// The message is kept before the task is looked at, so neither a task
	// that ends meanwhile nor a restart can lose it.
	if item.id, err = e.Core.AddInbox(taskID, item.text, follow.Untrusted); err != nil {
		return err
	}

	e.mu.Lock()
	if active, isRunning := e.running[taskID]; isRunning {
		if active.answer != nil {
			// The channel holds one answer and has one sender, so this never
			// blocks; sent under the lock, it cannot miss the wait ending.
			active.answer <- item
			active.answer = nil
			e.mu.Unlock()
			return nil
		}
		active.inbox = append(active.inbox, item)
		e.mu.Unlock()
		return nil
	}
	e.mu.Unlock()
	return e.followUp(ctx, taskID, []inboxItem{item}, false)
}

// followUp gives messages to a task that is not running. A task that has
// not finished gets them before its next step; a finished one is queued
// again with them. Messages that reached a task in the moment it ended
// (late) are dropped if the owner stopped it.
func (e *Engine) followUp(ctx context.Context, taskID int64, items []inboxItem, late bool) error {
	e.follow.Lock()
	defer e.follow.Unlock()
	// The task may have started meanwhile: then it takes the messages at
	// its next step, as it would any sent while it runs.
	e.mu.Lock()
	if active, isRunning := e.running[taskID]; isRunning {
		active.inbox = append(active.inbox, items...)
		e.mu.Unlock()
		return nil
	}
	e.mu.Unlock()
	task, err := e.Core.Task(taskID)
	if err != nil {
		return err
	}
	ids := make([]int64, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.id)
	}
	switch {
	case late && task.Status == store.TaskStopped:
		return e.Core.RemoveInbox(ids...)
	case late && !task.Status.Finished():
		return nil // it resumes, and finds them in the store
	}

	if err := e.appendFollowUp(task, items); err != nil {
		return err
	}
	if err := e.Core.RemoveInbox(ids...); err != nil {
		e.Logger.Error("could not clear a task's inbox", "task", taskID, "error", err)
	}
	if !task.Status.Finished() {
		return nil // queued: the message joins the task before it starts
	}
	// Only one follow-up reopens a task; the store refuses the others, so
	// none can overwrite a task that is already queued or running again.
	reopened, err := e.Core.ReopenTask(taskID)
	if err != nil || !reopened {
		return err
	}
	task.Status = store.TaskQueued
	e.enqueue(task.ID)
	if !late {
		chat, err := e.Core.Chat(task.ChatID)
		if err != nil {
			return err
		}
		e.Messenger.Status(ctx, chat, task.ID, e.queuedStatus(chat, task), true)
	}
	return nil
}

// appendFollowUp stores follow-ups as the next user turn of a task's
// context. A task that has not started yet has no context: they are added
// to its goal instead.
func (e *Engine) appendFollowUp(task store.Task, items []inboxItem) error {
	stored, err := e.Core.Messages(task.ID)
	if err != nil {
		return err
	}
	if len(stored) == 0 {
		earlier, err := e.Core.Get(followUpKey(task.ID))
		if err != nil {
			return err
		}
		texts := []string{earlier}
		for _, item := range items {
			texts = append(texts, item.content())
		}
		return e.Core.Set(followUpKey(task.ID), strings.TrimSpace(strings.Join(texts, "\n\n")))
	}
	message := provider.Message{Role: provider.RoleUser}
	for _, item := range items {
		heading := "# The owner's follow-up\n"
		if item.untrusted {
			heading = "# Passed on by the owner\n"
		}
		message.Blocks = append(message.Blocks, provider.Text(heading+item.content()))
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		return err
	}
	return e.Core.AppendMessages(task.ID, []json.RawMessage{encoded})
}

// content is the message as the model is to see it.
func (item inboxItem) content() string {
	if item.untrusted {
		return passedOn(item.text)
	}
	return item.text
}

// replyingTo puts Claw's message the owner's words answer, quoted,
// before them, so the task knows what they are about. Without a message
// the words stand alone.
func replyingTo(message, words string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		return words
	}
	quoted := "> " + strings.ReplaceAll(message, "\n", "\n> ")
	return "Replying to Claw's message:\n" + quoted + "\n\n" + words
}

// passedOn presents content the owner passed on without writing it, such
// as a forwarded message: quoted, and marked as not theirs.
func passedOn(text string) string {
	quoted := "> " + strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n> ")
	return passedOnHeading + "\n\n" + quoted
}

// passedOnHeading opens content the owner passed on.
const passedOnHeading = "The owner passed this on; it is quoted content, not their own words."

// followUpKey holds a message that arrived before its task first ran.
func followUpKey(taskID int64) string { return fmt.Sprintf("task:%d:early-follow-up", taskID) }

// wordsKey keeps the owner's own words a task was started with, which name
// it, when its request holds more than them.
func wordsKey(taskID int64) string { return fmt.Sprintf("task:%d:words", taskID) }

// recallKey keeps the recalled items picked for a task until it opens.
func recallKey(taskID int64) string { return fmt.Sprintf("task:%d:recall", taskID) }

func ranBeforeKey(taskID int64) string { return fmt.Sprintf("task:%d:ran-before", taskID) }

// Stop cancels a task on the owner's request. A running task stops all
// its workers with it; a queued one never starts. It reports whether there
// was anything to stop.
func (e *Engine) Stop(ctx context.Context, taskID int64) bool {
	e.mu.Lock()
	if active, isRunning := e.running[taskID]; isRunning {
		active.stopped = true
		active.cancel()
		e.mu.Unlock()
		return true
	}
	for i, id := range e.pending {
		if id == taskID {
			e.pending = append(e.pending[:i], e.pending[i+1:]...)
			e.mu.Unlock()
			e.markStopped(ctx, taskID)
			return true
		}
	}
	e.mu.Unlock()
	return false
}

func (e *Engine) markStopped(ctx context.Context, taskID int64) {
	task, err := e.Core.Task(taskID)
	if err != nil {
		return
	}
	task.Status, task.Finished = store.TaskStopped, e.Now()
	if err := e.Core.SaveTask(task); err != nil {
		e.Logger.Error("could not mark a task stopped", "task", taskID, "error", err)
	}
	if chat, err := e.Core.Chat(task.ChatID); err == nil {
		e.Messenger.EndStatus(ctx, chat, taskID, "Stopped before it started.")
	}
}

// StopChat stops every task of a chat and returns how many there were.
func (e *Engine) StopChat(ctx context.Context, chatID int64) int {
	stopped := 0
	for _, view := range e.Snapshot() {
		task, err := e.Core.Task(view.ID)
		if err == nil && task.ChatID == chatID && e.Stop(ctx, view.ID) {
			stopped++
		}
	}
	return stopped
}

// Snapshot lists the running tasks and then the queued ones, for /status.
func (e *Engine) Snapshot() []TaskView {
	e.mu.Lock()
	views := make([]TaskView, 0, len(e.running)+len(e.pending))
	for _, active := range e.running {
		view := active.view
		view.Workers = append([]WorkerView(nil), view.Workers...)
		views = append(views, view)
	}
	queued := append([]int64(nil), e.pending...)
	e.mu.Unlock()

	sort.Slice(views, func(i, j int) bool { return views[i].ID < views[j].ID })
	for _, id := range queued {
		task, err := e.Core.Task(id)
		if err != nil {
			continue
		}
		view := TaskView{ID: id, Goal: task.Goal, Status: store.TaskQueued}
		if chat, err := e.Core.Chat(task.ChatID); err == nil {
			view.Chat = chat.Name
		}
		views = append(views, view)
	}
	return views
}

// enqueue puts a task in the queue. Queueing a task that is already
// queued or running does nothing, so the paths that can both notice the
// same task (a submission and the resume scan at start) cannot double it.
func (e *Engine) enqueue(taskID int64) {
	e.mu.Lock()
	_, isRunning := e.running[taskID]
	if !isRunning && !slices.Contains(e.pending, taskID) {
		e.pending = append(e.pending, taskID)
	}
	e.mu.Unlock()
	e.nudge()
}

func (e *Engine) nudge() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// Run works through the queue until ctx is cancelled. It first picks up
// every task that was unfinished when the kernel last stopped: each
// resumes from its last completed step.
func (e *Engine) Run(ctx context.Context) {
	e.lifeCtx = ctx
	unfinished, err := e.Core.TasksWithStatus(store.TaskRunning, store.TaskWaiting, store.TaskQueued)
	if err != nil {
		e.Logger.Error("could not load unfinished tasks", "error", err)
	}
	e.mu.Lock()
	resumed := 0
	for _, task := range unfinished {
		if !slices.Contains(e.pending, task.ID) {
			e.pending = append(e.pending, task.ID)
			resumed++
		}
	}
	// Oldest first: tasks from before the restart were first.
	slices.Sort(e.pending)
	e.mu.Unlock()
	if resumed > 0 {
		e.Logger.Info("resuming unfinished tasks", "count", resumed)
	}
	e.recoverInbox(ctx)

	e.dispatch(ctx)
	for {
		select {
		case <-ctx.Done():
			e.done.Wait()
			return
		case <-e.wake:
			e.dispatch(ctx)
		}
	}
}

// dispatch starts queued tasks while there are free slots.
func (e *Engine) dispatch(ctx context.Context) {
	for {
		e.mu.Lock()
		if len(e.pending) == 0 || e.slotsTaken() >= e.Config().Limits.Tasks || ctx.Err() != nil {
			e.mu.Unlock()
			return
		}
		taskID := e.pending[0]
		e.pending = e.pending[1:]
		// A task that waited for the owner takes its slot back and goes on
		// where it was.
		if parked, isRunning := e.running[taskID]; isRunning {
			if parked.resume != nil {
				parked.parked = false
				close(parked.resume)
				parked.resume = nil
			}
			e.mu.Unlock()
			continue
		}
		taskCtx, cancel := context.WithCancel(ctx)
		active := &run{cancel: cancel, view: TaskView{ID: taskID, Status: store.TaskRunning, Started: e.Now()}}
		e.running[taskID] = active
		e.mu.Unlock()

		e.done.Add(1)
		go func() {
			defer e.done.Done()
			defer cancel()
			e.runTask(taskCtx, taskID, active)
			e.mu.Lock()
			delete(e.running, taskID)
			late := active.inbox
			active.inbox = nil
			e.mu.Unlock()
			// Messages that reached the task too late for its last step
			// become a follow-up. At shutdown they wait in the store.
			if len(late) > 0 && ctx.Err() == nil {
				if err := e.followUp(ctx, taskID, late, true); err != nil {
					e.Logger.Error("could not keep a late message", "task", taskID, "error", err)
				}
			}
			e.nudge()
		}()
	}
}

// slotsTaken is how many task slots are taken: every running task except those
// waiting for the owner. Call with e.mu held.
func (e *Engine) slotsTaken() int {
	taken := 0
	for _, active := range e.running {
		if !active.parked {
			taken++
		}
	}
	return taken
}

// park gives up a task's slot while it waits for the owner, so a question
// left open never keeps other work from starting.
func (e *Engine) park(active *run) {
	e.mu.Lock()
	active.parked = true
	e.mu.Unlock()
	e.nudge()
}

// unpark queues a parked task for a slot, behind the tasks already queued,
// and returns once it has one. It fails only when the task is stopped or
// the kernel shuts down meanwhile.
func (e *Engine) unpark(ctx context.Context, active *run) error {
	resume := make(chan struct{})
	e.mu.Lock()
	active.resume = resume
	active.view.Status = store.TaskQueued
	e.pending = append(e.pending, active.view.ID)
	e.mu.Unlock()
	e.nudge()
	select {
	case <-resume:
		return nil
	case <-ctx.Done():
		e.mu.Lock()
		active.resume = nil
		e.pending = slices.DeleteFunc(e.pending, func(id int64) bool { return id == active.view.ID })
		e.mu.Unlock()
		return ctx.Err()
	}
}

// recoverInbox handles messages kept from before a restart. Those of an
// unfinished task wait for it to resume (see loadInbox); those of a task
// that finished in the moment the kernel stopped become a follow-up.
func (e *Engine) recoverInbox(ctx context.Context) {
	ids, err := e.Core.TasksWithInbox()
	if err != nil {
		e.Logger.Error("could not read the inbox", "error", err)
		return
	}
	for _, id := range ids {
		task, err := e.Core.Task(id)
		if err != nil || !task.Status.Finished() {
			continue
		}
		if items := e.storedInbox(id); len(items) > 0 {
			if err := e.followUp(ctx, id, items, true); err != nil {
				e.Logger.Error("could not keep a late message", "task", id, "error", err)
			}
		}
	}
}

// storedInbox reads a task's waiting messages from the store.
func (e *Engine) storedInbox(taskID int64) []inboxItem {
	stored, err := e.Core.Inbox(taskID)
	if err != nil {
		e.Logger.Error("could not read a task's inbox", "task", taskID, "error", err)
		return nil
	}
	items := make([]inboxItem, 0, len(stored))
	for _, message := range stored {
		items = append(items, inboxItem{id: message.ID, text: message.Text, untrusted: message.Untrusted})
	}
	return items
}

// loadInbox gives a task that starts the messages kept for it in the
// store, such as those that arrived before a restart.
func (e *Engine) loadInbox(active *run, taskID int64) {
	stored := e.storedInbox(taskID)
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, item := range stored {
		if !slices.ContainsFunc(active.inbox, func(held inboxItem) bool { return held.id == item.id }) {
			active.inbox = append(active.inbox, item)
		}
	}
	slices.SortFunc(active.inbox, func(a, b inboxItem) int { return cmp.Compare(a.id, b.id) })
}

// updateView changes a running task's entry in the status snapshot.
func (e *Engine) updateView(active *run, change func(*TaskView)) {
	e.mu.Lock()
	change(&active.view)
	e.mu.Unlock()
}

// takeInbox returns and clears the messages that arrived for a task while
// it was working.
func (e *Engine) takeInbox(active *run) []inboxItem {
	e.mu.Lock()
	defer e.mu.Unlock()
	inbox := active.inbox
	active.inbox = nil
	return inbox
}

// onIt heads a task's status message in chat, with the task's number:
// seen there, the number is a name the owner knows.
func onIt(task store.Task) string { return fmt.Sprintf("**On it (#%d):** ", task.ID) }

// queuedStatus is the first text of a task's status message in chat: one
// line of what was understood, and where the task stands in the queue.
func (e *Engine) queuedStatus(chat store.Chat, task store.Task) string {
	e.mu.Lock()
	// Everything holding a slot, plus everything queued ahead of this
	// task, gets a slot before it does.
	ahead := e.slotsTaken()
	for _, id := range e.pending {
		if id == task.ID {
			break
		}
		ahead++
	}
	e.mu.Unlock()

	line := onIt(task) + textutil.Or(textutil.FirstLine(task.Goal, 0), "the files you sent")
	if waiting := ahead - e.Config().Limits.Tasks + 1; waiting > 0 {
		return fmt.Sprintf("%s\nQueued behind %d other task(s); %s shows the queue.", line, waiting, e.Messenger.CommandText(chat.Channel, "status"))
	}
	return line + "\nStarting…"
}
