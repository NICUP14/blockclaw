package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"blockclaw/internal/chat"
)

// ErrTokenRejected is the cause of the error Run returns when Telegram does
// not accept the bot token. Retrying cannot help: the token must be replaced.
var ErrTokenRejected = errors.New("telegram rejected the bot token")

// watchedUpdates are the kinds of update the adapter asks Telegram for.
// Reactions are only delivered when they are named here.
var watchedUpdates = []string{"message", "callback_query", "message_reaction"}

// The two reactions that stand for something: agreeing and disliking.
const (
	thumbsUp   = "👍"
	thumbsDown = "👎"
)

// Run receives updates by long polling and sends an event to in for
// everything the owner does. It returns ctx.Err() when ctx is cancelled and
// an error wrapping ErrTokenRejected when the token is refused. Anything
// else, such as the network being down, is logged and retried for as long
// as it takes.
//
// An update is marked as handled, in State, once the kernel has taken its
// event in (chat.Event.Handled), so a restart continues with the first
// update the kernel has not handled, even one that was on its way, or
// one held back to be gathered (gather.go).
func (a *Adapter) Run(ctx context.Context, in chan<- chat.Event) error {
	offset := a.loadOffset()
	delay := a.backoffMin
	a.held = nil
	for {
		// While something is held, ask only for what is already there.
		wait := a.pollTimeout
		if a.held != nil {
			wait = 0
		}
		updates, err := a.poll(ctx, offset, wait)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case refused(err, http.StatusUnauthorized, http.StatusNotFound):
			return fmt.Errorf("%w (%v); put a valid token in place and restart", ErrTokenRejected, err)
		case err != nil:
			// What is held does not wait for the network to come back.
			if err := a.releaseAll(ctx, in, offset); err != nil {
				return err
			}
			a.log.Error("telegram: polling failed, will retry", "error", err, "retry_in", delay.String())
			if err := a.sleep(ctx, delay); err != nil {
				return err
			}
			delay = min(delay*2, a.backoffMax)
			if errors.Is(err, context.DeadlineExceeded) {
				// The poll may have hung on a connection that is dead, as
				// one is when the route under it goes away. HTTP/2 keeps
				// such a connection after a timeout and would send every
				// retry down it. Its timed-out request is cleaned up by
				// now, after the wait, so the connection counts as idle
				// and closing idle ones lets the retry dial afresh.
				a.client.CloseIdleConnections()
			}
			continue
		}
		delay = a.backoffMin
		if len(updates) == 0 {
			// The check found nothing more: what is held is complete.
			if err := a.releaseAll(ctx, in, offset); err != nil {
				return err
			}
			continue
		}

		for _, u := range updates {
			if err := a.handle(ctx, u, in); err != nil {
				return err
			}
			offset = u.UpdateID + 1
			if a.held == nil {
				a.saveOffset(offset)
			}
		}
	}
}

// releaseAll delivers what is held, if anything, and marks every update
// before offset as handled.
func (a *Adapter) releaseAll(ctx context.Context, in chan<- chat.Event, offset int64) error {
	if a.held == nil {
		return nil
	}
	if err := a.release(ctx, in); err != nil {
		return err
	}
	a.saveOffset(offset)
	return nil
}

// poll asks for the updates from offset on, waiting up to wait for the
// first one; a wait of 0 returns at once with what is already there.
// Telegram counts the wait in whole seconds.
func (a *Adapter) poll(ctx context.Context, offset int64, wait time.Duration) ([]update, error) {
	seconds := int((wait + time.Second - 1) / time.Second)
	args := params{
		"timeout":         seconds,
		"allowed_updates": watchedUpdates,
	}
	if offset > 0 {
		args["offset"] = offset
	}
	var batch []json.RawMessage
	if err := a.callWithin(ctx, time.Duration(seconds)*time.Second+pollSlack, "getUpdates", args, &batch); err != nil {
		return nil, err
	}

	updates := make([]update, 0, len(batch))
	for _, raw := range batch {
		var u update
		if err := json.Unmarshal(raw, &u); err != nil {
			// One update the adapter cannot read must not block all that
			// follow it: keep its id so that the offset moves past it.
			var skipped struct {
				UpdateID int64 `json:"update_id"`
			}
			if json.Unmarshal(raw, &skipped) != nil {
				continue
			}
			a.log.Error("telegram: skipping an update that cannot be read", "update_id", skipped.UpdateID, "error", err)
			u = update{UpdateID: skipped.UpdateID}
		}
		updates = append(updates, u)
	}
	return updates, nil
}

// handle turns one update into at most one event, and delivers it or
// holds it back to gather it (gather.go). The only error it returns is
// ctx ending, in which case the update counts as not handled.
func (a *Adapter) handle(ctx context.Context, u update, in chan<- chat.Event) error {
	var (
		event chat.Event
		ok    bool
		err   error
	)
	switch {
	case u.Message != nil:
		event, ok, err = a.messageEvent(ctx, u.Message)
	case u.CallbackQuery != nil:
		event, ok, err = a.pressEvent(ctx, u.CallbackQuery)
	case u.MessageReaction != nil:
		event, ok = a.reactionEvent(u.MessageReaction)
	}
	if err != nil || !ok {
		return err
	}
	return a.deliver(ctx, in, u.UpdateID, event)
}

// fromOwner reports whether an update comes from the owner. The sender is
// checked by user id alone; a chat id says nothing about who wrote.
// Anything else is logged with the sender's and the chat's id and nothing
// of its content.
func (a *Adapter) fromOwner(kind string, sender *user, chatID int64) bool {
	var senderID int64
	if sender != nil {
		senderID = sender.ID
	}
	switch {
	case sender == nil || !a.owners[sender.ID]:
		a.log.Warn("telegram: dropped an update that is not from the owner",
			"kind", kind, "sender_id", senderID, "chat_id", chatID)
		return false
	}
	return true
}

// emit hands an event to the hub and waits until the kernel has taken it
// in, so that the caller marks the update as handled only then.
func (a *Adapter) emit(ctx context.Context, in chan<- chat.Event, event chat.Event) error {
	event.Channel = a.Name()
	handled := make(chan struct{})
	var once sync.Once
	event.Handled = func() { once.Do(func() { close(handled) }) }
	select {
	case in <- event:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-handled:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// --- messages -----------------------------------------------------------------

// messageEvent is the event a message from the owner stands for. ok is
// false for anything else.
func (a *Adapter) messageEvent(ctx context.Context, m *message) (event chat.Event, ok bool, err error) {
	if !a.fromOwner("message", m.From, m.Chat.ID) {
		return chat.Event{}, false, nil
	}
	a.rememberHome(m.Chat)
	if a.noteTopicChange(m) {
		return chat.Event{}, false, nil
	}

	files, err := a.receiveFiles(ctx, m)
	if err != nil {
		return chat.Event{}, false, err
	}
	text := m.Text
	if text == "" {
		text = m.Caption
	}
	if text == "" && len(files) == 0 {
		// A sticker, a pinned-message notice and the like: nothing the
		// kernel has a word for.
		return chat.Event{}, false, nil
	}

	event = chat.Event{
		Kind:     chat.EventMessage,
		Chat:     formatPlace(placeOf(m)),
		ChatName: a.placeName(m),
		Ref:      formatRef(m.Chat.ID, m.MessageID),
		Text:     text,
		Files:    files,
		Time:     time.Unix(m.Date, 0),
	}
	if m.ForwardOrigin != nil {
		// The owner passed it on; the words are someone else's, and
		// never a command.
		event.Text, event.Files = "", nil
		event.Forwarded = []chat.Forwarded{{Text: chat.QuoteForwarded(originName(m.ForwardOrigin), text), Files: files}}
	} else {
		event.Command, event.Argument = command(text)
	}
	if answered := answeredMessage(m); answered != nil {
		event.ReplyTo = formatRef(m.Chat.ID, answered.MessageID)
	}
	return event, true, nil
}

// command reads a command the Telegram way: "/name" at the start of a
// message, with what follows as its argument. Group chats add the bot's
// name ("/status@mybot"), which is dropped. Whether Claw has a command
// of that name is the kernel's business.
func command(text string) (name, argument string) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") {
		return "", ""
	}
	head, rest, _ := strings.Cut(text[1:], " ")
	if newline := strings.IndexAny(head, "\r\n"); newline >= 0 {
		rest, head = head[newline:]+" "+rest, head[:newline]
	}
	head, _, _ = strings.Cut(head, "@")
	if head == "" {
		return "", ""
	}
	return strings.ToLower(head), strings.TrimSpace(rest)
}

// originName says who a forwarded message first came from, as Telegram
// shows it: a person's name and user name, or a group's or channel's
// title with the signature of the one who posted.
func originName(o *messageOrigin) string {
	var name string
	switch {
	case o.SenderUser != nil:
		name = strings.TrimSpace(o.SenderUser.FirstName + " " + o.SenderUser.LastName)
		if o.SenderUser.Username != "" {
			name = strings.TrimSpace(name + " (@" + o.SenderUser.Username + ")")
		}
	case o.SenderUserName != "":
		name = o.SenderUserName
	case o.SenderChat != nil:
		name = o.SenderChat.Title
	case o.Chat != nil:
		name = o.Chat.Title
	}
	if o.AuthorSignature != "" {
		name = strings.TrimSpace(name + " (" + o.AuthorSignature + ")")
	}
	if name == "" {
		name = "an unknown sender"
	}
	return name
}

// placeOf returns the chat and topic a message was posted in.
func placeOf(m *message) place {
	if m.IsTopicMessage {
		return place{ChatID: m.Chat.ID, ThreadID: m.MessageThreadID}
	}
	return place{ChatID: m.Chat.ID}
}

// answeredMessage returns the message m replies to, or nil.
//
// Inside a forum topic Telegram marks every message as a reply to the
// service message that created the topic. That is how topics work under
// the hood, not the owner answering anything, so it does not count.
func answeredMessage(m *message) *message {
	target := m.ReplyToMessage
	if target == nil || target.ForumTopicCreated != nil {
		return nil
	}
	if m.IsTopicMessage && target.MessageID == m.MessageThreadID {
		return nil
	}
	return target
}

// noteTopicChange remembers the name from a service message about a topic
// being created or renamed, and reports whether m was such a message.
func (a *Adapter) noteTopicChange(m *message) bool {
	change := m.ForumTopicCreated
	if change == nil {
		change = m.ForumTopicEdited
	}
	if change == nil {
		return false
	}
	// A rename that only changes the icon carries no name; rememberTopic
	// ignores it.
	a.rememberTopic(place{ChatID: m.Chat.ID, ThreadID: m.MessageThreadID}, change.Name)
	return true
}

// placeName returns the human name of the chat or topic a message was posted in:
// the topic's name when it is known, else the chat's title, else "direct"
// for a conversation with the bot, which has no title.
func (a *Adapter) placeName(m *message) string {
	if topic := placeOf(m); topic.ThreadID != 0 {
		// The remembered name wins: it follows renames, while the creation
		// message quoted below keeps the first name forever.
		if name := a.topicName(topic); name != "" {
			return name
		}
		if created := m.ReplyToMessage; created != nil && created.ForumTopicCreated != nil && created.ForumTopicCreated.Name != "" {
			a.rememberTopic(topic, created.ForumTopicCreated.Name)
			return created.ForumTopicCreated.Name
		}
	}
	return chatName(m.Chat)
}

func chatName(c chatInfo) string {
	if c.Title != "" {
		return c.Title
	}
	return "direct"
}

// --- suggested replies --------------------------------------------------------

// pressEvent is the event a press of a suggested reply stands for.
func (a *Adapter) pressEvent(ctx context.Context, q *callbackQuery) (chat.Event, bool, error) {
	var chatID int64
	if q.Message != nil {
		chatID = q.Message.Chat.ID
	}
	if !a.fromOwner("action", q.From, chatID) {
		return chat.Event{}, false, nil
	}

	// Telegram shows a spinner on the button until the press is answered,
	// so it is answered first and whatever comes of the press.
	if err := a.call(ctx, "answerCallbackQuery", params{"callback_query_id": q.ID}, nil); err != nil {
		if ctx.Err() != nil {
			return chat.Event{}, false, ctx.Err()
		}
		a.log.Warn("telegram: could not acknowledge a button press", "error", err)
	}
	if q.Message == nil || q.Data == "" {
		return chat.Event{}, false, nil
	}
	// A press is the owner's reply to the message: its buttons have done
	// their part, so they go, and the message shows it was answered.
	removal := params{"chat_id": q.Message.Chat.ID, "message_id": q.Message.MessageID, "reply_markup": params{"inline_keyboard": [][]params{}}}
	if err := a.call(ctx, "editMessageReplyMarkup", removal, nil); err != nil {
		if ctx.Err() != nil {
			return chat.Event{}, false, ctx.Err()
		}
		a.log.Warn("telegram: could not remove the buttons of a pressed message", "error", err)
	}
	return chat.Event{
		Kind:     chat.EventAction,
		Chat:     formatPlace(placeOf(q.Message)),
		ChatName: a.placeName(q.Message),
		Ref:      formatRef(q.Message.Chat.ID, q.Message.MessageID),
		ActionID: q.Data,
		// A press carries no time of its own.
		Time: time.Now(),
	}, true, nil
}

// --- reactions ----------------------------------------------------------------

// reactionEvent is what a thumb the owner put on a message stands for: 👍
// is their reply "yes" to it, 👎 their feedback that it was wrong.
// Telegram does not say which topic the message is in, so the event names
// no chat and the hub finds it from the message.
func (a *Adapter) reactionEvent(r *reactionUpdate) (chat.Event, bool) {
	if !a.fromOwner("reaction", r.User, r.Chat.ID) {
		return chat.Event{}, false
	}
	ref := formatRef(r.Chat.ID, r.MessageID)
	event := chat.Event{Ref: ref, Time: time.Unix(r.Date, 0)}
	switch thumbAdded(r.OldReaction, r.NewReaction) {
	case thumbsUp:
		event.Kind, event.Text, event.ReplyTo = chat.EventMessage, "yes", ref
	case thumbsDown:
		event.Kind = chat.EventFeedback
	default:
		return chat.Event{}, false
	}
	return event, true
}

// thumbAdded returns the thumb, up or down, the owner has just put on a
// message, and "" for any other change, such as a reaction taken back or
// another one added beside a thumb already there.
func thumbAdded(before, after []reaction) string {
	had := map[string]bool{}
	for _, r := range before {
		had[r.Emoji] = true
	}
	for _, r := range after {
		if (r.Emoji == thumbsUp || r.Emoji == thumbsDown) && !had[r.Emoji] {
			return r.Emoji
		}
	}
	return ""
}
