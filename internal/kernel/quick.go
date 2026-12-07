package kernel

import (
	"context"
	"strings"
	"time"

	"blockclaw/internal/abilities"
	"blockclaw/internal/assist"
	"blockclaw/internal/chat"
	"blockclaw/internal/guard"
	"blockclaw/internal/loop"
)

// Every message from the owner passes the fast model first (package
// assist, message.go). It takes note of what the modules' guidance says,
// with their tools, and either answers the message itself or hands it to a task with what the task
// should recall and the role it runs on. It runs beside the chat handler, never in front of it, so
// /stop and /status are never held up. The replies come back ready to
// post; the kernel only posts them.

// quickRecall is how many recalled items each module may offer the fast
// model to pick from; a module bounds their size itself.
const quickRecall = 300

// passMessage runs the fast model over a message, as the owner. replyingTo
// is Claw's message the owner's words answer, if any: context for the
// pass, never the owner's words.
func (k *Kernel) passMessage(ctx context.Context, incoming chat.Incoming, canAnswer bool, replyingTo string) (assist.MessageOutcome, error) {
	origin := guard.Origin{ChatID: incoming.Chat.ID, Chat: incoming.Chat.Name, Intent: []string{k.ownerWords(incoming)}}
	outcome, err := k.assistant.Message(guard.WithOrigin(ctx, origin), k.abilities, assist.MessageInput{
		Message:    k.ownerWords(incoming),
		ReplyingTo: replyingTo,
		CanAnswer:  canAnswer,
		Now:        time.Now(),
		Chat:       incoming.Chat.Name,
		Known:      k.builder.Known(incoming.Chat.Name),
		Recalled:   k.recall(incoming.Text, quickRecall),
		Guide:      k.quickGuidance(),
		Installed:  k.installed(),
	})
	if err != nil {
		k.logger.Warn("the quick pass did not finish", "error", err)
	}
	return outcome, err
}

// quick answers a new message, or starts a task for it on the role the
// pass chose. continues is the earlier task the message replies to, too
// long finished to reopen (taskToContinue); 0 for none.
func (k *Kernel) quick(ctx context.Context, incoming chat.Incoming, continues int64) {
	outcome, err := k.passMessage(ctx, incoming, true, k.answering(incoming))
	if err == nil && outcome.Answer != nil {
		// Handing the message to a task after all (/task) starts from the
		// owner's words as Claw received them.
		k.post(ctx, incoming, chat.KindResult, *outcome.Answer, k.ownerWords(incoming), incoming.Text)
		return
	}
	k.noteChanges(ctx, incoming, outcome)
	if _, err := k.engine.Submit(ctx, loop.Submission{Chat: incoming.Chat, Text: k.ownerWords(incoming), ReplyingTo: k.answering(incoming),
		Words: incoming.Text, Files: incoming.Files, Recall: outcome.Recall, Role: outcome.Role, Continues: continues}); err != nil {
		k.reply(ctx, incoming, "I could not start on that: "+err.Error())
	}
}

// takeNote runs the pass over a message that belongs to a task anyway:
// nothing is answered, but what it says is remembered. replyingTo is what
// the message answers (passMessage).
func (k *Kernel) takeNote(ctx context.Context, incoming chat.Incoming, replyingTo string) {
	outcome, _ := k.passMessage(ctx, incoming, false, replyingTo)
	k.noteChanges(ctx, incoming, outcome)
}

// noteChanges tells the owner, quietly, what was changed on the way to a
// task, with a way to undo it.
func (k *Kernel) noteChanges(ctx context.Context, incoming chat.Incoming, outcome assist.MessageOutcome) {
	if outcome.Noted != nil {
		k.post(ctx, incoming, chat.KindNotice, *outcome.Noted, "", "")
	}
}

// post sends a reply of the pass in answer to the message, with what it
// offers: the pass's replies, Undo for its changes, and, for an answer
// given without a task, handling the request as a task after all: request
// is the owner's words with their context lines, words those words alone.
func (k *Kernel) post(ctx context.Context, incoming chat.Incoming, kind chat.Kind, reply assist.Reply, request, words string) {
	post := chat.Post{Kind: kind, Text: reply.Text, Replies: reply.Replies, Reverse: reply.Reverse, Request: request, Words: words, ReplyTo: incoming.Ref}
	if _, err := k.hub.Send(ctx, incoming.Chat, post); err != nil {
		k.logger.Warn("could not post the quick pass's reply", "error", err)
	}
}

// inBackground runs work beside the chat handler. Run waits for it before
// the kernel shuts down.
func (k *Kernel) inBackground(work func()) {
	k.side.Add(1)
	go func() {
		defer k.side.Done()
		work()
	}()
}

var _ assist.Tools = (*abilities.Service)(nil)

// installed lists the boxes and built-ins in use with the same
// descriptions their tools carry in every task, for the quick pass.
func (k *Kernel) installed() string {
	var lines []string
	for _, box := range k.abilities.Boxes() {
		lines = append(lines, "- "+box.Name+": "+strings.TrimSpace(box.Description))
	}
	for _, builtin := range k.abilities.Builtins() {
		lines = append(lines, "- "+builtin.Name()+": "+strings.TrimSpace(builtin.Description()))
	}
	return strings.Join(lines, "\n")
}
