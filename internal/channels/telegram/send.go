package telegram

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"blockclaw/internal/chat"
)

// Errors of OpenChat that the owner can fix, and nobody else.
var (
	// ErrNoHomeChat means the owner has not written to the bot yet, so
	// there is no chat to create a topic in.
	ErrNoHomeChat = errors.New("telegram: cannot open a topic: the home chat is not known yet, because the owner has not written to the bot")
	// ErrHomeNotForum means the chat the owner uses has no topics.
	ErrHomeNotForum = errors.New("telegram: cannot open a topic: the home chat is not a forum (a group with topics turned on)")
)

// photoExtensions are the files Telegram shows as a picture in the chat.
// Any other file, and a picture over maxSendPhoto, arrives as a document.
var photoExtensions = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".webp": true}

// post is one message on its way out, apart from the file it may carry.
type post struct {
	to place
	// text is in the neutral markdown subset. It becomes the message text
	// or, on a file, the caption.
	text    string
	replies []chat.Reply
	replyTo chat.Ref
	silent  bool
}

// Send posts a message and returns the ref of the part that carries its
// text, or of the first file when there is no text.
//
// One file with a short text goes out as a single message, the text being
// the file's caption. Otherwise the text is sent first and each file after
// it, silently, so that one result makes the phone buzz once.
func (a *Adapter) Send(ctx context.Context, m chat.Out) (chat.Ref, error) {
	to, err := parsePlace(m.Chat)
	if err != nil {
		return "", err
	}
	if m.Text == "" && len(m.Files) == 0 {
		return "", errors.New("telegram: nothing to send: the message has neither text nor files")
	}
	if err := chat.CheckFiles(a.Caps(), m.Files); err != nil {
		return "", err
	}

	lead := post{to: to, text: m.Text, replies: m.Replies, replyTo: m.ReplyTo, silent: m.Silent}
	rest := m.Files
	var ref chat.Ref
	switch {
	case len(m.Files) == 1 && fitsCaption(m.Text):
		ref, err := a.sendFile(ctx, lead, m.Files[0])
		return ref, placeGone(err)
	case m.Text != "":
		ref, err = a.sendText(ctx, lead)
	default:
		// Files only: the first one stands in for the text and carries
		// the replies, the reply and the notification.
		ref, err = a.sendFile(ctx, lead, m.Files[0])
		rest = m.Files[1:]
	}
	if err != nil {
		return "", placeGone(err)
	}

	follow := post{to: to, silent: true}
	for _, path := range rest {
		if _, err := a.sendFile(ctx, follow, path); err != nil {
			return ref, fmt.Errorf("the message was sent, but not the file %s: %w", filepath.Base(path), err)
		}
	}
	return ref, nil
}

// placeGone marks Telegram refusing a message because its topic was
// deleted, so the hub can open the chat again, or because the bot may not
// post there (a closed topic, a right it lacks), so the hub posts in the
// home chat instead.
func placeGone(err error) error {
	switch {
	case refusedBecause(err, "message thread not found") || refusedBecause(err, "topic_deleted"):
		return fmt.Errorf("%w: %w", chat.ErrChatGone, err)
	case refusedBecause(err, "topic_closed") || refusedBecause(err, "not enough rights to send"):
		return fmt.Errorf("%w: %w", chat.ErrChatClosed, err)
	}
	return err
}

// Edit replaces the text and the replies of a message sent earlier. Files
// cannot be changed and are ignored. Editing a message to what it already
// says is not an error.
func (a *Adapter) Edit(ctx context.Context, r chat.Ref, m chat.Out) error {
	chatID, messageID, err := parseRef(r)
	if err != nil {
		return err
	}
	if m.Text == "" {
		return errors.New("telegram: a message cannot be edited to have no text")
	}
	keyboard, err := inlineKeyboard(m.Replies)
	if err != nil {
		return err
	}
	html := toHTML(m.Text)
	args := params{
		"chat_id":              chatID,
		"message_id":           messageID,
		"text":                 html,
		"parse_mode":           "HTML",
		"link_preview_options": params{"is_disabled": true},
	}
	// Without replies the keyboard is left out, and Telegram then removes
	// the buttons the message had: exactly what such an edit asks for.
	if keyboard != nil {
		args["reply_markup"] = keyboard
	}

	err = a.call(ctx, "editMessageText", args, nil)
	if refusedBecause(err, "no text in the message") {
		// The message is a file: what Send put there is its caption.
		delete(args, "text")
		delete(args, "link_preview_options")
		args["caption"] = html
		err = a.call(ctx, "editMessageCaption", args, nil)
	}
	if refusedBecause(err, "message is not modified") {
		return nil
	}
	return err
}

// OpenChat creates a forum topic in the home chat and returns its place
// id (formatPlace). It fails with ErrNoHomeChat or ErrHomeNotForum when there is no forum
// to create it in.
func (a *Adapter) OpenChat(ctx context.Context, name string) (string, error) {
	home := a.currentHome()
	switch {
	case home.ChatID == 0:
		return "", ErrNoHomeChat
	case !home.Forum:
		return "", ErrHomeNotForum
	}
	var topic forumTopic
	if err := a.call(ctx, "createForumTopic", params{"chat_id": home.ChatID, "name": name}, &topic); err != nil {
		return "", err
	}
	if topic.MessageThreadID == 0 {
		return "", errors.New("telegram createForumTopic: the answer names no topic")
	}
	created := place{ChatID: home.ChatID, ThreadID: topic.MessageThreadID}
	// Telegram does not send the bot an update about its own topic, so
	// the name is remembered here.
	a.rememberTopic(created, name)
	return formatPlace(created), nil
}

// sendText posts p as a text message.
func (a *Adapter) sendText(ctx context.Context, p post) (chat.Ref, error) {
	args, err := p.args()
	if err != nil {
		return "", err
	}
	args["text"] = toHTML(p.text)
	args["parse_mode"] = "HTML"
	// A preview card under every link would bury the message.
	args["link_preview_options"] = params{"is_disabled": true}

	var sent message
	if err := a.call(ctx, "sendMessage", args, &sent); err != nil {
		return "", err
	}
	return formatRef(p.to.ChatID, sent.MessageID), nil
}

// sendFile posts a file, with p's text as its caption.
func (a *Adapter) sendFile(ctx context.Context, p post, path string) (chat.Ref, error) {
	args, err := p.args()
	if err != nil {
		return "", err
	}
	if p.text != "" {
		args["caption"] = toHTML(p.text)
		args["parse_mode"] = "HTML"
	}

	method, field := "sendDocument", "document"
	if sendsAsPhoto(path) {
		method, field = "sendPhoto", "photo"
	}
	var sent message
	err = a.upload(ctx, method, args, field, path, &sent)
	if method == "sendPhoto" && refused(err, http.StatusBadRequest) {
		// Telegram refuses pictures it cannot show in a chat, such as a
		// very tall screenshot. The same file is fine as a document.
		err = a.upload(ctx, "sendDocument", args, "document", path, &sent)
	}
	if err != nil {
		return "", err
	}
	return formatRef(p.to.ChatID, sent.MessageID), nil
}

// args returns the call arguments every kind of outgoing message shares.
func (p post) args() (params, error) {
	args := params{"chat_id": p.to.ChatID}
	if p.to.ThreadID != 0 {
		args["message_thread_id"] = p.to.ThreadID
	}
	if p.silent {
		args["disable_notification"] = true
	}
	if p.replyTo != "" {
		chatID, messageID, err := parseRef(p.replyTo)
		if err != nil {
			return nil, err
		}
		// The answer still goes out when the message it replies to has
		// been deleted in the meantime.
		reply := params{"message_id": messageID, "allow_sending_without_reply": true}
		if chatID != p.to.ChatID {
			reply["chat_id"] = chatID
		}
		args["reply_parameters"] = reply
	}
	keyboard, err := inlineKeyboard(p.replies)
	if err != nil {
		return nil, err
	}
	if keyboard != nil {
		args["reply_markup"] = keyboard
	}
	return args, nil
}

// inlineKeyboard lays replies out as buttons, one per row, which reads well
// on a phone whatever the labels' length. It returns nil without replies.
func inlineKeyboard(replies []chat.Reply) (params, error) {
	if len(replies) == 0 {
		return nil, nil
	}
	rows := make([][]params, 0, len(replies))
	for _, reply := range replies {
		if reply.Label == "" {
			return nil, fmt.Errorf("telegram: reply %q has no label", reply.ID)
		}
		if reply.ID == "" || len(reply.ID) > maxActionID {
			return nil, fmt.Errorf("telegram: the id of reply %q must be 1 to %d bytes long, it has %d",
				reply.Label, maxActionID, len(reply.ID))
		}
		rows = append(rows, []params{{"text": reply.Label, "callback_data": reply.ID}})
	}
	return params{"inline_keyboard": rows}, nil
}

// fitsCaption reports whether text is short enough to be a file's caption.
// Telegram counts in UTF-16 units, so an emoji weighs two. The markdown is
// measured as written: rendering never makes it longer.
func fitsCaption(text string) bool {
	return len(utf16.Encode([]rune(text))) <= maxCaption
}

// sendsAsPhoto reports whether a file should be shown as a picture.
func sendsAsPhoto(path string) bool {
	if !photoExtensions[strings.ToLower(filepath.Ext(path))] {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Size() <= maxSendPhoto
}
