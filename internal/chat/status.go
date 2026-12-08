// The one status message per task: posted when the task is queued, edited
// as it works (no more often than its channel allows), and closed with its
// totals when it ends. Its ref is kept in the store, so after a restart
// the task goes on editing the same message instead of posting another.

package chat

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"blockclaw/internal/store"
)

// statusRefKey is where the hub keeps the ref of a task's status message.
func statusRefKey(taskID int64) string { return fmt.Sprintf("status-ref:%d", taskID) }

// statusLine is the one status message of a task.
type statusLine struct {
	chat    store.Chat
	ref     Ref
	sent    string    // the text currently shown
	pending string    // newer text waiting for the interval to pass
	last    time.Time // when the message was last sent or edited
	timer   *time.Timer
	// restored is set when ref came from the store after a restart: the
	// message may since have been deleted, and then a new one is sent.
	restored bool
	// sending is held while the message is sent or edited. The first
	// update of a task often follows its first status within milliseconds:
	// without this, it would be sent before the channel had answered with
	// the first message's ref, and the status would be posted twice.
	sending sync.Mutex
}

// lineFor returns a task's status line, restoring the ref of its message
// from the store the first time after a restart. h.mu must be held.
func (h *Hub) lineFor(chat store.Chat, taskID int64) *statusLine {
	if line, ok := h.statuses[taskID]; ok {
		return line
	}
	line := &statusLine{chat: chat}
	if saved, err := h.core.Get(statusRefKey(taskID)); err != nil {
		h.logger.Warn("could not read the ref of a status message", "task", taskID, "error", err)
	} else if saved != "" {
		line.ref, line.restored = Ref(saved), true
	}
	h.statuses[taskID] = line
	return line
}

// Status shows what a task is doing, in the one status message the kernel
// keeps editing for it. Updates that come faster than the channel allows
// are coalesced: the latest text wins.
//
// On a channel that cannot edit messages, only milestones are sent, each
// as a new silent message.
func (h *Hub) Status(ctx context.Context, chat store.Chat, taskID int64, text string, milestone bool) {
	channel, ok := h.channels[chat.Channel]
	if !ok {
		return
	}
	editor, edits := channel.(Editor)
	if !edits {
		if milestone {
			if _, err := h.Send(ctx, chat, Post{Kind: KindUpdate, Text: text, TaskID: taskID}); err != nil {
				h.logger.Warn("could not send a status milestone", "task", taskID, "error", err)
			}
		}
		return
	}

	h.mu.Lock()
	line := h.lineFor(chat, taskID)
	line.pending = text
	wait := editor.EditInterval() - time.Since(line.last)
	if line.timer == nil {
		if wait < 0 || milestone {
			wait = 0
		}
		line.timer = time.AfterFunc(wait, func() { h.flushStatus(context.WithoutCancel(ctx), channel, editor, taskID) })
	}
	h.mu.Unlock()
}

// flushStatus sends the pending text of a task's status line: the first
// time as a new message, from then on as an edit of it.
func (h *Hub) flushStatus(ctx context.Context, channel Channel, editor Editor, taskID int64) {
	h.mu.Lock()
	line, ok := h.statuses[taskID]
	h.mu.Unlock()
	if !ok {
		return
	}
	// One send or edit at a time; a later one sees the ref of the first.
	line.sending.Lock()
	defer line.sending.Unlock()

	h.mu.Lock()
	line.timer = nil
	text, ref, restored := line.pending, line.ref, line.restored
	if text == line.sent {
		h.mu.Unlock()
		return
	}
	line.sent, line.last, line.restored = text, time.Now(), false
	h.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out := Out{Chat: line.chat.Ref, Text: fitStatus(channel.Caps(), text), Silent: true}
	if ref != "" {
		err := editor.Edit(ctx, ref, out)
		if err == nil {
			return
		}
		if !restored {
			h.logger.Warn("could not edit a status message", "task", taskID, "error", err)
			return
		}
		// The message from before the restart is gone or cannot be
		// changed any more: start a new one.
		h.logger.Info("the status message from before the restart cannot be edited; sending a new one", "task", taskID, "error", err)
	}
	sent, err := channel.Send(ctx, out)
	if err != nil {
		h.logger.Warn("could not send a status message", "task", taskID, "error", err)
		return
	}
	h.mu.Lock()
	line.ref = sent
	h.mu.Unlock()
	if err := h.core.PutRef(line.chat.Channel, string(sent), taskID, store.RefStatus); err != nil {
		h.logger.Error("could not record a status ref", "error", err)
	}
	if err := h.core.Set(statusRefKey(taskID), string(sent)); err != nil {
		h.logger.Error("could not record a status ref", "error", err)
	}
}

// EndStatus writes a task's final status text right away and forgets the
// line, so a later task starts a new message.
func (h *Hub) EndStatus(ctx context.Context, chat store.Chat, taskID int64, text string) {
	channel, ok := h.channels[chat.Channel]
	if !ok {
		return
	}
	editor, edits := channel.(Editor)
	if !edits {
		h.Status(ctx, chat, taskID, text, true)
		return
	}
	h.mu.Lock()
	line := h.lineFor(chat, taskID)
	if line.ref == "" && line.pending == "" {
		// The task never had a status message (a job's run has none), and
		// its end is no reason to start one.
		delete(h.statuses, taskID)
		h.mu.Unlock()
		return
	}
	if line.timer != nil {
		line.timer.Stop()
		line.timer = nil
	}
	line.pending = text
	h.mu.Unlock()

	h.flushStatus(context.WithoutCancel(ctx), channel, editor, taskID)
	h.mu.Lock()
	delete(h.statuses, taskID)
	h.mu.Unlock()
	if err := h.core.Set(statusRefKey(taskID), ""); err != nil {
		h.logger.Warn("could not forget the ref of a status message", "task", taskID, "error", err)
	}
}

// fitStatus makes a status line fit one message of the channel (its own
// limit, Caps.MaxText), which a status cannot spill over: past it, its
// first line, the task's request, is shortened and ends in "…", so what
// the task is doing, below it, still shows.
func fitStatus(caps Caps, text string) string {
	if fits(caps, text) {
		return text
	}
	first, rest, more := strings.Cut(text, "\n")
	over := caps.Length(text) - caps.MaxText + caps.Length("…")
	runes := []rune(first)
	for over > 0 && len(runes) > 0 {
		over -= caps.Length(string(runes[len(runes)-1]))
		runes = runes[:len(runes)-1]
	}
	text = string(runes) + "…"
	if more {
		text += "\n" + rest
	}
	return text
}
