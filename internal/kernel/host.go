package kernel

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"time"

	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/loop"
	"blockclaw/internal/provider"
)

// moduleHost is what one module gets from the kernel (contract.Host). Each
// method goes through the kernel's own rules: calls through the guard and
// the audit log, questions through the budget, messages through the notify
// policy.
type moduleHost struct {
	kernel *Kernel
	name   string
	logger *slog.Logger
}

func (h *moduleHost) Dir() string { return h.kernel.layout.ModuleDir(h.name) }

func (h *moduleHost) EtcDir() string { return h.kernel.layout.ModuleEtc(h.name) }

func (h *moduleHost) Workspace() string {
	dir := h.kernel.layout.ModuleWorkspace(h.name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.logger.Error("could not create the module's workspace folder", "error", err)
	}
	return dir
}

func (h *moduleHost) Home() string { return h.kernel.layout.Workspace() }

func (h *moduleHost) Logger() *slog.Logger             { return h.logger }
func (h *moduleHost) Redact(text string) string        { return h.kernel.redactor.Redact(text) }
func (h *moduleHost) Now() time.Time                   { return h.kernel.clock() }
func (h *moduleHost) Prompt(name string) string        { return h.kernel.layout.ModulePrompt(h.name, name) }
func (h *moduleHost) Problem(problem contract.Problem) { h.kernel.fileIssue(problem) }

// Feedback hands a reaction the module received itself to the other
// modules that hear feedback, as the kernel hands them its own.
func (h *moduleHost) Feedback(ctx context.Context, feedback contract.Feedback) []string {
	return h.kernel.feedback(ctx, h.name, feedback)
}

func (h *moduleHost) Roles() []string {
	return slices.Sorted(maps.Keys(h.kernel.config.Roles))
}

func (h *moduleHost) InputBytes() int {
	return provider.TextBytes(h.kernel.currentConfig().Limits.InputTokens)
}

// Post sends a message to the owner, in the named chat it names (or
// the home chat headed by its name, where the channel cannot open chats), at the
// level the module chose or under the needs_you policy, with the replies it
// suggests.
func (h *moduleHost) Post(ctx context.Context, message contract.Message) error {
	k := h.kernel
	post := chat.Post{Kind: chat.KindUpdate, Text: message.Text, Replies: message.Replies}
	if message.NeedsYou {
		post.Kind = chat.KindNeedsYou
	}
	switch message.Level {
	case contract.LevelNormal, contract.LevelUrgent:
		// A message is always worth the buzz the module asked for.
		post.Urgent = true
	}
	if _, err := k.hub.SendNamed(ctx, message.Chat, post); err != nil {
		return fmt.Errorf("the message could not be posted: %w", err)
	}
	return nil
}

// StartTask queues a task for the module, as a message from the owner
// would be, in the chat it names.
func (h *moduleHost) StartTask(ctx context.Context, task contract.TaskRequest) (int64, error) {
	k := h.kernel
	chat, _, err := k.hub.ChatNamed(ctx, task.Chat)
	if err != nil {
		return 0, fmt.Errorf("the task has nowhere to report: %w", err)
	}
	queued, err := k.engine.Submit(ctx, loop.Submission{
		Chat: chat, Text: task.Goal, Module: h.name, Label: task.Label, Intent: task.Intent,
		Role: task.Role, ReadOnly: task.ReadOnly, Level: task.Level, Ran: task.Ran,
	})
	return queued.ID, err
}

func (h *moduleHost) Call(ctx context.Context, origin guard.Origin, call contract.Call) (contract.Result, error) {
	return h.kernel.abilities.Call(guard.WithOrigin(ctx, origin), call.Tool, call.Args)
}

func (h *moduleHost) Looks(call contract.Call) error { return h.kernel.abilities.Looking(call) }

// Ask puts a question to the model of the assist role, unless it names
// another, and books its cost under purpose.
func (h *moduleHost) Ask(ctx context.Context, purpose string, question provider.Question, answer any) error {
	if question.Role == "" {
		question.Role = h.kernel.config.Assist.Role
	}
	role := question.Role
	question.Book = func(result provider.Result) { h.kernel.budget.Record(ctx, purpose, role, result) }
	return provider.Ask(ctx, h.kernel.roles, question, answer)
}

var _ contract.Host = (*moduleHost)(nil)
