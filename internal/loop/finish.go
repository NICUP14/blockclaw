// How a task ends: the result delivered with the kernel's account, the
// task recorded as finished, and one paragraph written to its chat.

package loop

import (
	"context"
	"fmt"
	"strings"
	"time"

	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// finish tells the owner how a task ended, records it, and writes one
// paragraph back to the chat.
//
// The result is delivered before the task is marked finished. If the
// kernel dies in between, the task resumes and delivers again: an answer
// may arrive twice, but it is never lost.
func (s *taskState) finish(ctx context.Context, lead *agent, outcome *ending) {
	e := s.engine
	// The owner must hear the outcome even if the task's context is gone.
	ctx = context.WithoutCancel(ctx)

	outcome.Text = e.Redact(strings.TrimSpace(outcome.Text))
	summary := lead.summarise(ctx, outcome)
	if e.Finished != nil {
		s.mu.Lock()
		ended := s.task
		s.mu.Unlock()
		postedIn := ""
		if !outcome.Silent {
			postedIn = textutil.Or(outcome.Chat, s.chat.Name)
		}
		if note := e.Finished(ctx, ended, outcome.Status == store.TaskFailed, outcome.Done, postedIn); note != "" {
			outcome.Text += "\n\n" + note
		}
	}
	if !outcome.Silent {
		s.deliver(ctx, lead, outcome)
	}

	s.mu.Lock()
	s.task.Status, s.task.Finished = outcome.Status, e.Now()
	s.task.Result, s.task.Summary = outcome.Text, summary
	if outcome.Status == store.TaskFailed {
		s.task.Error = outcome.Text
	}
	task := s.task
	s.mu.Unlock()
	// The chat learns of the task before the task counts as finished, so
	// whoever sees it finished also sees its line in the summary.
	s.recordInChat(task, summary)
	if err := e.Core.SaveTask(task); err != nil {
		e.Logger.Error("could not save a finished task", "task", task.ID, "error", err)
	}
	if err := e.markAtLimit(task.ID, outcome.AtLimit); err != nil {
		e.Logger.Error("could not record that a task stopped at a limit", "task", task.ID, "error", err)
	}
	if outcome.At > 0 { // the ending was stored with its step
		if err := e.Core.Set(endingKey(task.ID), ""); err != nil {
			e.Logger.Error("could not clear a finished task's result", "task", task.ID, "error", err)
		}
	}

	label := "Done"
	if outcome.Status == store.TaskFailed {
		label = "Stopped with a problem"
	}
	e.Messenger.EndStatus(ctx, s.chat, task.ID, fmt.Sprintf("%s · %d step(s) · %s · $%.2f",
		label, task.Steps, elapsed(task.Finished.Sub(task.Started)), task.CostUSD))
}

// StoppedAtLimit reports whether a task's last run stopped at one of its
// limits. Its message promised that a reply continues it, so a reply does,
// however long ago it stopped.
func (e *Engine) StoppedAtLimit(taskID int64) bool {
	value, err := e.Core.Get(atLimitKey(taskID))
	return err == nil && value != ""
}

// markAtLimit records whether a task's last run stopped at a limit.
func (e *Engine) markAtLimit(taskID int64, atLimit bool) error {
	if atLimit {
		return e.Core.Set(atLimitKey(taskID), "1")
	}
	if !e.StoppedAtLimit(taskID) {
		return nil
	}
	return e.Core.Set(atLimitKey(taskID), "")
}

// atLimitKey marks a task whose last run stopped at one of its limits.
func atLimitKey(taskID int64) string { return fmt.Sprintf("task:%d:at-limit", taskID) }

// deliver posts a task's outcome to its chat, or to the named chat
// its report named.
func (s *taskState) deliver(ctx context.Context, lead *agent, outcome *ending) {
	e, task := s.engine, s.task
	post := chat.Post{
		Kind: outcome.Kind, Text: outcome.Text + s.account(task.ID, outcome.Unchecked), Files: append(outcome.Files, lead.outbox...),
		Replies: outcome.Replies, Reverse: s.reverse(), TaskID: task.ID, Urgent: outcome.Urgent,
		Fill: outcome.Fill,
	}
	if task.Module != "" && outcome.Status == store.TaskDone {
		// The result of a module's task buzzes at the level the module
		// chose, not by the notify block (an ending stored before levels
		// existed may still name the kind it had then).
		post.Kind = chat.KindResult
		switch contract.Level(task.Level) {
		case contract.LevelUrgent:
			post.Urgent = true
		case contract.LevelNormal:
			post.Urgent = post.Urgent || outcome.Important
		}
		post.Quiet = !post.Urgent
	}
	if _, err := s.send(ctx, outcome.Chat, post); err != nil {
		// Most likely a file over the channel's limit: say so in plain
		// text rather than staying silent.
		e.Logger.Warn("could not deliver a result", "task", task.ID, "error", err)
		post.Files = nil
		post.Text += "\n\n(Some files could not be sent: " + e.Redact(err.Error()) + ". They are in " + e.Layout.TaskOut(task.ID) + ".)"
		if _, err := s.send(ctx, outcome.Chat, post); err != nil {
			e.Logger.Error("could not deliver a result at all", "task", task.ID, "error", err)
		}
	}
}

// send posts in the task's own chat, or in the chat named.
func (s *taskState) send(ctx context.Context, name string, post chat.Post) (chat.Ref, error) {
	ref, _, err := s.sendIn(ctx, name, post)
	return ref, err
}

// sendIn is send that also returns the chat the post went to.
func (s *taskState) sendIn(ctx context.Context, name string, post chat.Post) (chat.Ref, store.Chat, error) {
	to, heading, err := s.resolve(ctx, name)
	if err != nil {
		return "", store.Chat{}, err
	}
	ref, err := s.post(ctx, to, headed(heading, post))
	return ref, to, err
}

// resolve finds the chat a post goes to: the task's own, or the named
// chat of the given name, opened the first time. heading is the chat's
// name when the home chat stands in for it: a post there is headed by it
// (headed).
func (s *taskState) resolve(ctx context.Context, name string) (to store.Chat, heading string, err error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return s.chat, "", nil
	}
	named, own, err := s.engine.Messenger.ChatNamed(ctx, name)
	if err != nil {
		return store.Chat{}, "", err
	}
	if !own {
		heading = name
	}
	return named, heading, nil
}

// headed is the post with the chat's name as its heading, when there is
// one (resolve).
func headed(heading string, post chat.Post) chat.Post {
	if heading != "" {
		post.Text = chat.Heading(heading, post.Text)
	}
	return post
}

// post sends a post to a chat already resolved (resolve) and keeps
// it as the task's last message to the owner.
func (s *taskState) post(ctx context.Context, to store.Chat, post chat.Post) (chat.Ref, error) {
	ref, err := s.engine.Messenger.Send(ctx, to, post)
	if err == nil {
		s.engine.keepLastToOwner(s.task.ID, post.Text)
	}
	return ref, err
}

// lastToOwnerKey holds the last message a task posted to the owner.
func lastToOwnerKey(taskID int64) string { return fmt.Sprintf("task:%d:last-to-owner", taskID) }

// keepLastToOwner remembers a task's latest message to the owner, as it
// was posted, before any secret in it was filled in.
func (e *Engine) keepLastToOwner(taskID int64, text string) {
	if err := e.Core.Set(lastToOwnerKey(taskID), e.Redact(text)); err != nil {
		e.Logger.Error("could not keep a task's last message", "task", taskID, "error", err)
	}
}

// LastToOwner is the last message a task posted to the owner, or "" when it
// posted none: what a message the owner sends to the task without
// replying to anything most likely answers.
func (e *Engine) LastToOwner(taskID int64) string {
	text, err := e.Core.Get(lastToOwnerKey(taskID))
	if err != nil {
		return ""
	}
	return text
}

// blockedLine names the tools the guard did not allow during a task, each
// once, in the order they were first refused. Blocks never interrupt the
// owner; they show in the task's result. Empty when nothing was blocked.
func (s *taskState) blockedLine(taskID int64) string {
	if s.engine.Audit == nil {
		return ""
	}
	blocked, err := s.engine.Audit.Calls(store.CallFilter{TaskID: taskID, Verdict: store.VerdictBlock})
	if err != nil || len(blocked) == 0 {
		return ""
	}
	var tools []string
	seen := map[string]bool{}
	for i := len(blocked) - 1; i >= 0; i-- {
		if tool := blocked[i].Tool; !seen[tool] {
			seen[tool] = true
			tools = append(tools, tool)
		}
	}
	return "\n_Not allowed: " + strings.Join(tools, ", ") + "_"
}

// recordInChat appends a task's summary to its chat's rolling summary.
func (s *taskState) recordInChat(task store.Task, summary string) {
	if summary == "" {
		return
	}
	e := s.engine
	chat, err := e.Core.Chat(task.ChatID)
	if err != nil {
		return
	}
	line := fmt.Sprintf("- %s: %s", task.Finished.Format("2006-01-02"), summary)
	if err := e.Core.AppendChatSummary(chat.ID, line); err != nil {
		e.Logger.Error("could not update a chat summary", "chat", chat.ID, "error", err)
	}
	if err := e.Core.TouchChat(chat.ID, task.Finished); err != nil {
		e.Logger.Error("could not record chat activity", "chat", chat.ID, "error", err)
	}
}

// summarise writes the one paragraph that carries a task forward in its
// chat. A short exchange is summed up from its own text; anything longer
// is summarised by the model, which still has the whole task in its cache.
func (a *agent) summarise(ctx context.Context, outcome *ending) string {
	task := a.state.task
	if outcome.Silent {
		return ""
	}
	brief := fmt.Sprintf("Asked: %s. Outcome: %s", textutil.FirstLine(task.Goal, 0), textutil.FirstLine(outcome.Text, 0))
	if task.Steps <= a.state.engine.settings().Tasks.ShortSteps || outcome.Status != store.TaskDone || len(a.messages) == 0 {
		return brief
	}

	// Read at each use, so an edit counts at once. Without it the task is
	// summed up from its own text, as when the model fails.
	instruction, err := readInstructions(a.state.engine.Layout.Prompt("chat-log"))
	if err != nil {
		a.state.engine.Logger.Error("could not read the instructions for the chat's log; the task is summed up from its own text", "task", task.ID, "error", err)
		return brief
	}
	response, err := a.ask(ctx, store.PurposeSummary, provider.UserText(instruction))
	if err != nil || strings.TrimSpace(response.Text()) == "" {
		return brief
	}
	return textutil.Flatten(response.Text())
}

// elapsed writes a duration the way a status line needs it: 42s, 3m10s.
func elapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	return d.Round(time.Second).String()
}
