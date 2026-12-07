// What the kernel routes to the modules: problems, what every task should
// know, their health, and the five events of package contract (a task
// ended, Claw went idle, the abilities changed, a task's turns are
// about to be compacted, the owner reacted to a task). Each is offered to
// every module in use that implements the matching optional interface;
// none is known by name.

package kernel

import (
	"context"
	"strings"
	"time"

	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// fileIssue hands a problem the kernel or a module noticed to the modules
// that collect them, such as the issue log.
func (k *Kernel) fileIssue(problem contract.Problem) {
	for _, sink := range implementing[contract.ProblemSink](k) {
		sink.Problem(problem)
	}
}

// notify tells the owner something about Claw itself: an ability
// that keeps failing or works again, a budget warning. The first module
// that delivers notices (contract.NoticeSink), such as the issue log in its
// own chat, posts it; with none, it goes to the home chat.
func (k *Kernel) notify(text string) {
	for _, sink := range implementing[contract.NoticeSink](k) {
		err := sink.Notice(k.lifetime, text)
		if err == nil {
			return
		}
		k.logger.Warn("a module could not deliver a notice", "error", err)
	}
	k.hub.Notify(k.lifetime, chat.KindNeedsYou, text)
}

// background is what every task of a chat should know and that rarely
// changes, from every module that offers it.
func (k *Kernel) background(chat string) string {
	var parts []string
	for _, source := range implementing[contract.Background](k) {
		if text := strings.TrimSpace(source.Background(chat)); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// fresh is what every task should know that changes over time, from every
// module that offers it.
func (k *Kernel) fresh(chat string) string {
	var parts []string
	for _, source := range implementing[contract.Contextual](k) {
		if text := strings.TrimSpace(source.Context(k.lifetime, time.Now(), chat)); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// recall gathers what the modules bring up for a text, at most limit items
// from each, each module's under its own heading.
func (k *Kernel) recall(query string, limit int) []contract.Recalled {
	var all []contract.Recalled
	for _, recaller := range implementing[contract.Recaller](k) {
		found, err := recaller.Recall(query, limit)
		if err != nil {
			k.logger.Warn("a module could not recall", "error", err)
			continue
		}
		if len(found.Items) > 0 {
			all = append(all, found)
		}
	}
	return all
}

// moduleHealth collects what the modules say about their own health.
func (k *Kernel) moduleHealth(ctx context.Context) []string {
	var lines []string
	for _, reporter := range implementing[contract.HealthReporter](k) {
		lines = append(lines, reporter.Health(ctx)...)
	}
	if k.systemHealth != nil {
		lines = append(lines, k.systemHealth()...)
	}
	return lines
}

// --- the five events -------------------------------------------------------

// taskEnded tells the modules how a task ended, whoever started it, and
// returns the lines they add to its result. A task ending is activity.
func (k *Kernel) taskEnded(ctx context.Context, task store.Task, failed, done bool, postedIn string) string {
	k.stir()
	ended := contract.TaskEnd{ID: task.ID, Chat: k.chatName(task.ChatID), Goal: task.Goal, Failed: failed, Done: done,
		Module: task.Module, Label: task.Label, PostedIn: postedIn, Messages: k.ownerMessages(task.ID)}
	var lines []string
	for _, listener := range implementing[contract.TaskListener](k) {
		if line := strings.TrimSpace(listener.TaskEnded(ctx, ended)); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// Bounds on the owner's messages a task's end carries.
const (
	endMessages     = 20
	endMessageChars = 2000
)

// ownerMessages are what the owner wrote for a task, as its end carries
// them: their own messages, the latest endMessages, secrets scrubbed. A
// reply that approved something is one of them too, its words with what
// it approved as the question it answered: one message, however many
// approvals Claw recorded from it. What a module started the task with is
// not theirs to hear again, and what was passed on is never there.
func (k *Kernel) ownerMessages(taskID int64) []contract.OwnerMessage {
	lines, err := k.core.IntentLines(taskID)
	if err != nil {
		k.logger.Warn("could not read what the owner wrote for a task", "task", taskID, "error", err)
		return nil
	}
	var messages []contract.OwnerMessage
	var answers []string
	var approval *store.IntentLine
	for _, line := range lines {
		if line.Kind != store.IntentMessage && line.Kind != store.IntentApproval {
			continue
		}
		// The approvals of one reply share its words and its times.
		if line.Kind == store.IntentApproval && approval != nil &&
			line.Text == approval.Text && line.At.Equal(approval.At) && line.Asked.Equal(approval.Asked) {
			answers = append(answers, line.Answers)
			messages[len(messages)-1].Answers = textutil.Clip(k.redactor.Redact(strings.Join(answers, "\n")), endMessageChars)
			continue
		}
		approval, answers = nil, []string{line.Answers}
		if line.Kind == store.IntentApproval {
			approval = &line
		}
		messages = append(messages, contract.OwnerMessage{
			Text:    textutil.Clip(k.redactor.Redact(line.Text), endMessageChars),
			At:      line.At,
			Answers: textutil.Clip(k.redactor.Redact(line.Answers), endMessageChars),
			Asked:   line.Asked,
		})
	}
	return messages[max(0, len(messages)-endMessages):]
}

// compacting hands the turns a task is about to fold into a summary to the
// modules that read them. The task never waits: they hear it in the
// background, with a copy.
func (k *Kernel) compacting(_ context.Context, task store.Task, turns string) {
	listeners := implementing[contract.CompactionListener](k)
	if len(listeners) == 0 || strings.TrimSpace(turns) == "" {
		return
	}
	compaction := contract.Compaction{TaskID: task.ID, Chat: k.chatName(task.ChatID), Turns: turns}
	k.inBackground(func() {
		for _, listener := range listeners {
			listener.BeforeCompaction(k.lifetime, compaction)
		}
	})
}

// abilitiesChanged starts and stops the modules' threads to match what
// is in use now, then tells the modules what changed.
func (k *Kernel) abilitiesChanged(change contract.AbilitiesChange) {
	k.logger.Info("the abilities changed", "added", change.Added, "removed", change.Removed,
		"enabled", change.Enabled, "disabled", change.Disabled)
	k.syncRunners()
	// A module switched on or off brings or takes its commands.
	k.inBackground(func() { k.showCommands(k.lifetime) })
	for _, listener := range implementing[contract.AbilitiesListener](k) {
		listener.AbilitiesChanged(k.lifetime, change)
	}
}

// idle is what the kernel does when Claw has gone quiet: it compacts
// the summaries of chats, then tells the modules.
func (k *Kernel) idle(ctx context.Context) {
	k.logger.Info("Claw is idle")
	k.engine.CompactChats(ctx, k.cacheLifetime())
	for _, listener := range implementing[contract.IdleListener](k) {
		if ctx.Err() != nil {
			return
		}
		listener.Idle(ctx)
	}
}

// feedback hands the owner's reaction to a task to the modules that hear
// it, and returns what they answer, one line each. A module that raised
// the reaction itself (Host.Feedback), named by from, is not handed it
// back.
func (k *Kernel) feedback(ctx context.Context, from string, feedback contract.Feedback) []string {
	var lines []string
	for _, m := range k.inUse() {
		listener, ok := m.builtin.(contract.FeedbackListener)
		if !ok || m.name == from {
			continue
		}
		if line := strings.TrimSpace(listener.Feedback(ctx, feedback)); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// feedbackOn is feedback about a task, with what the kernel knows of it.
// A task that cannot be found leaves the feedback without one.
func (k *Kernel) feedbackOn(taskID int64, kind, chat, note string) contract.Feedback {
	feedback := contract.Feedback{Kind: kind, Chat: chat, Note: note}
	if taskID == 0 {
		return feedback
	}
	if task, err := k.core.Task(taskID); err == nil {
		feedback.Task = contract.TaskInfo{ID: task.ID, Goal: task.Goal, Name: k.engine.TaskName(task)}
	}
	return feedback
}

// chatName names a chat for a module, "" when it cannot be found.
func (k *Kernel) chatName(chatID int64) string {
	chat, err := k.core.Chat(chatID)
	if err != nil {
		return ""
	}
	return chat.Name
}
