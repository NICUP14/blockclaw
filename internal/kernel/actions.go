package kernel

import (
	"context"
	"fmt"
	"strings"

	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/loop"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// This file holds what the suggested replies need from the kernel: the
// owner's words with the context the chat layer gave them, and undo and
// task, which act the same on every channel and involve no model. Which
// message a reply answers, and what it offered, is the chat layer's.

// ownerWords is a message from the owner as it counts for what they asked:
// the context lines it came with, then their words. The lines are
// Claw's, written by the chat layer; only the words are the owner's.
func (k *Kernel) ownerWords(incoming chat.Incoming) string {
	if len(incoming.Context) == 0 {
		return incoming.Text
	}
	lines := make([]string, 0, len(incoming.Context)+1)
	for _, line := range incoming.Context {
		lines = append(lines, textutil.Flatten(k.redactor.Redact(line)))
	}
	return strings.Join(append(lines, "The owner wrote: "+incoming.Text), "\n")
}

// answering is Claw's message the owner's words answer, secrets
// scrubbed, for the task and the quick pass to act on; "" when there is
// none.
func (k *Kernel) answering(incoming chat.Incoming) string {
	if incoming.Answering == nil {
		return ""
	}
	return k.redactor.Redact(incoming.Answering.Text)
}

// undoCommand answers the undo command: it runs the calls that undo what the message
// it answers changed, as the owner's decision, and tells the modules the
// owner took it back. The chat layer hands the calls over once.
func (k *Kernel) undoCommand(ctx context.Context, incoming chat.Incoming) {
	answering := incoming.Answering
	if answering == nil || len(answering.Reverse) == 0 {
		k.reply(ctx, incoming, fmt.Sprintf("There is nothing to undo here: reply %s to a message that changed something, once.",
			k.hub.CommandText(incoming.Channel, chat.UndoCommand)))
		return
	}
	ran := k.runForOwner(ctx, incoming.Chat, incoming.Ref, "The owner asked to undo what Claw's message changed", answering.Reverse)
	if len(ran.Said) > 0 {
		k.feedback(ctx, "", k.feedbackOn(answering.TaskID, contract.FeedbackUndo, incoming.Chat.Name, strings.Join(ran.Said, "\n")))
	}
}

// taskCommand answers the task command under a quick answer: it takes back what the
// answer changed, so the task starts from where the owner was, and starts
// a task with the owner's words, as Claw copied them when they typed.
func (k *Kernel) taskCommand(ctx context.Context, incoming chat.Incoming) {
	answering := incoming.Answering
	if answering == nil || answering.Request == "" {
		k.reply(ctx, incoming, fmt.Sprintf("Only a quick answer can be handled as a task, once: reply %s to one.",
			k.hub.CommandText(incoming.Channel, chat.TaskCommand)))
		return
	}
	if len(answering.Reverse) > 0 {
		ran := k.callsForOwner(ctx, incoming.Chat, "The owner asked to handle their message as a task, so what the quick answer changed is taken back", answering.Reverse)
		if ran.Failed != "" {
			k.reply(ctx, incoming, "What the quick answer changed could not all be taken back: "+textutil.FirstLine(ran.Failed, 300))
		}
	}
	if _, err := k.engine.Submit(ctx, loop.Submission{Chat: incoming.Chat, Text: answering.Request, Words: answering.Words}); err != nil {
		k.reply(ctx, incoming, "I could not start on that: "+err.Error())
	}
}

// Ran is what a run of calls for the owner did.
type Ran struct {
	// Lines holds the first line of each call's answer, and Said each
	// answer cut to undoneChars, secrets scrubbed.
	Lines, Said []string
	// Reverse undoes all of it, newest change first.
	Reverse []contract.Call
	// Failed is set when a call did not work; the calls after it are not run.
	Failed string
}

// undoneChars bounds what the modules hear of one call an undo ran.
const undoneChars = 1000

// callsForOwner runs calls the owner decided on themselves, outside any
// task: the calls that undo a change, which the tools that made it
// returned. Each goes through the allowlist, the guard and the audit log,
// recorded as decided by the owner, without the classifier; why says
// what the owner did.
func (k *Kernel) callsForOwner(ctx context.Context, chat store.Chat, why string, calls []contract.Call) Ran {
	ctx = guard.WithOrigin(ctx, guard.Origin{ChatID: chat.ID, Chat: chat.Name, Intent: []string{why}, OwnerDecided: true})
	var ran Ran
	for _, call := range calls {
		result, err := k.abilities.CallReverse(ctx, call)
		switch {
		case err != nil:
			ran.Failed = err.Error()
		case result.IsError:
			ran.Failed = result.Text()
		}
		if ran.Failed != "" {
			break
		}
		ran.Lines = append(ran.Lines, textutil.FirstLine(result.Text(), 200))
		ran.Said = append(ran.Said, k.redactor.Redact(textutil.Clip(result.Text(), undoneChars)))
		ran.Reverse = append(append([]contract.Call(nil), result.Reverse...), ran.Reverse...)
	}
	return ran
}

// runForOwner runs calls the owner decided on and answers with what
// happened, offering to undo it.
func (k *Kernel) runForOwner(ctx context.Context, in store.Chat, replyTo chat.Ref, why string, calls []contract.Call) Ran {
	ran := k.callsForOwner(ctx, in, why, calls)
	text := strings.Join(ran.Lines, "\n")
	if ran.Failed != "" {
		text = strings.TrimSpace(text + "\nThat did not work: " + textutil.FirstLine(ran.Failed, 300))
	}
	post := chat.Post{Kind: chat.KindNotice, Text: text, ReplyTo: replyTo, Reverse: ran.Reverse}
	if _, err := k.hub.Send(ctx, in, post); err != nil {
		k.logger.Warn("could not reply", "error", err)
	}
	return ran
}
