// A forward and the owner's comment on it are one request. Telegram sends
// the comment as a message of its own, just before or just after the
// forwarded ones, so the adapter holds such a message back and at once
// asks Telegram for updates already waiting (a getUpdates that does not
// wait, receive.go). What it finds in the same chat or topic joins: the
// forwards and the owner's words go to the kernel as one event, whose
// Text is the owner's words and whose Forwarded is the rest. While a
// check brings more, it checks again; the first check that brings
// nothing lets what is held go. There is no timer: a plain message costs
// one extra call, not a wait.
//
// Only a message that could be part of such a request is held: a forward,
// or one the owner wrote that replies to nothing and is no command. A
// press, a reply, a command or a reaction is delivered at once, after
// whatever was being gathered.
//
// A forward that reaches Telegram only after the check came back empty
// (rare: the app sends both together) arrives on its own, as a forward
// without a comment, and the comment before it as a message of its own.

package telegram

import (
	"context"
	"strings"

	"blockclaw/internal/chat"
)

// held is what is being gathered: messages from one chat or topic.
type held struct {
	place string
	items []heldItem
}

// heldItem is one message held back, with the update it came in.
type heldItem struct {
	update int64
	event  chat.Event
}

// mayWait reports whether a message could be part of a forward with a
// comment, and so may be held back.
func mayWait(event chat.Event) bool {
	if event.Kind != chat.EventMessage {
		return false
	}
	return len(event.Forwarded) > 0 || (event.ReplyTo == "" && event.Command == "")
}

// deliver hands an event on, or holds it back to gather it with what may
// follow. Anything that does not join what is held lets it go first, so
// events reach the kernel in the order they came.
func (a *Adapter) deliver(ctx context.Context, in chan<- chat.Event, update int64, event chat.Event) error {
	waits := mayWait(event)
	if a.held != nil && (!waits || a.held.place != event.Chat) {
		if err := a.release(ctx, in); err != nil {
			return err
		}
	}
	if !waits {
		return a.emit(ctx, in, event)
	}
	if a.held == nil {
		a.held = &held{place: event.Chat}
	}
	a.held.items = append(a.held.items, heldItem{update: update, event: event})
	return nil
}

// release delivers what was held back: the owner's words and the forwards
// as one event when both came, else each message as it came. The offset
// moves past each update once its event is handled.
func (a *Adapter) release(ctx context.Context, in chan<- chat.Event) error {
	h := a.held
	a.held = nil
	if h == nil {
		return nil
	}
	var words, forwards []heldItem
	for _, item := range h.items {
		if len(item.event.Forwarded) > 0 {
			forwards = append(forwards, item)
		} else {
			words = append(words, item)
		}
	}
	if len(words) == 0 || len(forwards) == 0 {
		for _, item := range h.items {
			if err := a.emit(ctx, in, item.event); err != nil {
				return err
			}
			a.saveOffset(item.update + 1)
		}
		return nil
	}

	request := words[0].event
	var texts []string
	request.Files = nil
	for _, item := range words {
		if text := strings.TrimSpace(item.event.Text); text != "" {
			texts = append(texts, text)
		}
		request.Files = append(request.Files, item.event.Files...)
	}
	request.Text = strings.Join(texts, "\n\n")
	for _, item := range forwards {
		request.Forwarded = append(request.Forwarded, item.event.Forwarded...)
	}
	if err := a.emit(ctx, in, request); err != nil {
		return err
	}
	a.saveOffset(h.items[len(h.items)-1].update + 1)
	return nil
}
