package kernel

import (
	"context"
	"strings"
	"time"

	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	"blockclaw/internal/loop"
	"blockclaw/internal/store"
)

// Handle receives one event from the owner. It never waits for a model:
// messages become tasks, and control commands are answered from the
// kernel's own state, so they work even while every task slot is busy.
func (k *Kernel) Handle(ctx context.Context, incoming chat.Incoming) {
	k.stir()
	switch incoming.Kind {
	case chat.EventMessage:
		k.hub.RememberHome(incoming.Chat)
		k.handleMessage(ctx, incoming)
	case chat.EventFeedback:
		k.handleFeedback(ctx, incoming)
	}
}

func (k *Kernel) handleMessage(ctx context.Context, incoming chat.Incoming) {
	// The channel said it is a command; it is one if Claw has it.
	if incoming.Command != "" && k.handleCommand(ctx, incoming) {
		return
	}
	// What the owner passed on is someone else's words: with their own
	// words on it, both are one request; alone, it is content for a task.
	if len(incoming.Forwarded) > 0 {
		if strings.TrimSpace(incoming.Text) == "" && len(incoming.Files) == 0 {
			k.handlePassedOn(ctx, incoming)
		} else {
			k.handleCommented(ctx, incoming)
		}
		return
	}
	// A reply, pressed or typed, is an ordinary message: what it answers
	// came with it from the chat layer (ownerWords).
	k.handleOwn(ctx, incoming)
}

// handleOwn handles a message the owner wrote: it continues a task, or
// the fast model answers it or starts a task for it.
func (k *Kernel) handleOwn(ctx context.Context, incoming chat.Incoming) {
	quick := k.config.Assist.Quick && strings.TrimSpace(incoming.Text) != ""
	// A reply to a task too long finished to reopen comes with that task:
	// a task started for the reply continues it.
	taskID, ok, waiting := k.taskToContinue(incoming)
	if len(waiting) > 1 {
		k.reply(ctx, incoming, k.whichApproval(waiting))
		return
	}
	if ok {
		follow := loop.FollowUp{Text: k.ownerWords(incoming), Words: incoming.Text, Files: incoming.Files}
		// A task knows its own messages; another's is quoted for it.
		if incoming.Answering != nil && incoming.Answering.TaskID != taskID {
			follow.ReplyingTo = k.answering(incoming)
		}
		if err := k.engine.ContinueWith(ctx, taskID, follow); err != nil {
			k.logger.Error("could not continue a task", "task", taskID, "error", err)
			k.reply(ctx, incoming, "I could not add that to the task: "+err.Error())
		}
		if quick {
			// A message that is not a reply most likely answers the task's
			// last message to the owner: the pass sees it as a reply's
			// would, so a detail the owner adds is understood, and only
			// their own words count.
			replyingTo := k.answering(incoming)
			if incoming.ReplyTo == "" && incoming.Answering == nil {
				replyingTo = k.engine.LastToOwner(taskID)
			}
			k.inBackground(func() { k.takeNote(ctx, incoming, replyingTo) })
		}
		return
	}
	// A message with files is always a task; the fast model only takes
	// note of what it says.
	if !quick || len(incoming.Files) > 0 {
		if _, err := k.engine.Submit(ctx, loop.Submission{Chat: incoming.Chat, Text: k.ownerWords(incoming), ReplyingTo: k.answering(incoming),
			Words: incoming.Text, Files: incoming.Files, Continues: taskID}); err != nil {
			k.reply(ctx, incoming, "I could not start on that: "+err.Error())
		}
		if quick {
			k.inBackground(func() { k.takeNote(ctx, incoming, k.answering(incoming)) })
		}
		return
	}
	k.inBackground(func() { k.quick(ctx, incoming, taskID) })
}

// handlePassedOn starts a task for what the owner passed on without a
// word of their own, such as forwarded messages. Its words are someone
// else's: the fast model, which acts on the owner's words at once, never
// sees them, and they never continue a task as if they were the owner's
// answer. The text stays out of the intent its actions are checked
// against.
func (k *Kernel) handlePassedOn(ctx context.Context, incoming chat.Incoming) {
	submission := loop.Submission{Chat: incoming.Chat, Untrusted: true}
	var texts []string
	for _, forward := range incoming.Forwarded {
		texts = append(texts, forward.Text)
		submission.Files = append(submission.Files, forward.Files...)
	}
	submission.Text = strings.Join(texts, "\n\n")
	if _, err := k.engine.Submit(ctx, submission); err != nil {
		k.reply(ctx, incoming, "I could not start on that: "+err.Error())
	}
}

// handleCommented starts one task for what the owner passed on and their
// own words on it. Only their words are the intent; the forwards are
// quoted in the goal as passed on. The fast model sees the owner's words
// alone, and only to take note.
func (k *Kernel) handleCommented(ctx context.Context, incoming chat.Incoming) {
	submission := loop.Submission{Chat: incoming.Chat, Text: strings.TrimSpace(k.ownerWords(incoming)), Words: incoming.Text, Files: incoming.Files}
	for _, forward := range incoming.Forwarded {
		submission.PassedOn = append(submission.PassedOn, forward.Text)
		submission.Files = append(submission.Files, forward.Files...)
	}
	if _, err := k.engine.Submit(ctx, submission); err != nil {
		k.reply(ctx, incoming, "I could not start on that: "+err.Error())
	}
	if k.config.Assist.Quick && submission.Text != "" {
		owner := incoming
		// The words already carry their context lines.
		owner.Text, owner.Files, owner.Forwarded, owner.Context, owner.Answering = submission.Text, nil, nil, nil, nil
		k.inBackground(func() { k.takeNote(ctx, owner, "") })
	}
}

// taskToContinue decides whether a message belongs to an existing task.
//
// A reply to one of a task's messages continues that task while it is
// still running, waiting, or finished recently enough for its context to
// be warm in the provider's cache, and always when it stopped at a limit.
// Later, the reply starts a new task that continues it: the task is
// returned, with false.
// A message that is not a reply goes to the owner's task at work in that
// chat, if there is exactly one: a task of the chat that is running or
// waiting for the owner, or one whose question was posted there. A job's
// task counts only while it waits on a question. Everything else starts a
// new task, except in Approvals: there, when several tasks wait on a
// question asked there, the message answers none of them and starts
// nothing, and waiting lists them, so the owner is asked to reply to the
// one they mean.
func (k *Kernel) taskToContinue(incoming chat.Incoming) (taskID int64, ok bool, waiting []int64) {
	if incoming.ReplyTo != "" {
		taskID, _, err := k.core.TaskForRef(incoming.Channel, string(incoming.ReplyTo))
		if err != nil {
			return 0, false, nil
		}
		task, err := k.core.Task(taskID)
		if err != nil {
			return 0, false, nil
		}
		// A task that stopped at a limit said a reply continues it, so a
		// reply does, however long ago that was.
		if !task.Status.Finished() || time.Since(task.Finished) <= k.cacheLifetime() || k.engine.StoppedAtLimit(taskID) {
			return taskID, true, nil
		}
		return taskID, false, nil
	}

	// One task per chat at a time: a plain message goes to the task
	// already at work there, which sees it at its next step, rather than
	// starting a second task beside it. A job's task takes a message only
	// when it waits on a question asked there.
	open, err := k.core.TasksWithStatus(store.TaskRunning, store.TaskWaiting)
	if err != nil {
		return 0, false, nil
	}
	var inChat, askedHere []int64
	for _, task := range open {
		asked := task.Status == store.TaskWaiting && k.engine.AskedIn(task.ID) == incoming.Chat.ID
		switch {
		case asked:
			askedHere = append(askedHere, task.ID)
		case task.Status == store.TaskWaiting && task.ChatID == incoming.Chat.ID:
		case task.Status == store.TaskRunning && task.Kind == store.KindChat && task.ChatID == incoming.Chat.ID:
		default:
			continue
		}
		inChat = append(inChat, task.ID)
	}
	if len(askedHere) > 1 && k.hub.IsNamed(incoming.Chat, loop.ApprovalsChat) {
		return 0, false, askedHere
	}
	if len(inChat) == 1 {
		return inChat[0], true, nil
	}
	return 0, false, nil
}

// whichApproval is Claw's answer to a plain message in Approvals while
// several tasks wait there: which ones, and that a reply to the question
// meant answers it.
func (k *Kernel) whichApproval(waiting []int64) string {
	names := make([]string, len(waiting))
	for i, taskID := range waiting {
		names[i] = k.engine.TaskNameOf(taskID)
	}
	return "Several approvals are waiting: " + strings.Join(names, ", ") +
		". Reply to the one you mean; this message was not passed to any of them."
}

// handleFeedback hands the owner's feedback that a task's message was
// unwanted to the modules that hear it.
func (k *Kernel) handleFeedback(ctx context.Context, incoming chat.Incoming) {
	taskID, _, err := k.core.TaskForRef(incoming.Channel, string(incoming.Ref))
	if err != nil {
		return
	}
	k.feedback(ctx, "", k.feedbackOn(taskID, contract.FeedbackDisliked, incoming.Chat.Name, ""))
}

// reply posts a short, silent answer to an event.
func (k *Kernel) reply(ctx context.Context, incoming chat.Incoming, text string) {
	if _, err := k.hub.Send(ctx, incoming.Chat, chat.Post{Kind: chat.KindNotice, Text: text, ReplyTo: incoming.Ref}); err != nil {
		k.logger.Warn("could not reply", "error", err)
	}
}
