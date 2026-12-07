// Package chat is the channel-neutral chat layer.
//
// The kernel speaks the small vocabulary in this file. An adapter (a
// package under internal/channels) translates it to and from one chat
// service. Nothing outside an adapter ever sees a service-specific id: a
// Ref is an opaque string only its adapter understands.
package chat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Ref identifies one message on a channel. Only the adapter that produced
// it can interpret it.
type Ref string

// Caps declares what a channel's Send can carry. Every channel must
// support separate chats. What a channel can do beyond sending is an
// optional interface it implements: Editor, ChatOpener, CommandMenu.
type Caps struct {
	// Replies says suggested replies can be shown as buttons under a
	// message (Out.Replies). Without it the hub writes them as a line of
	// text under the message, for the owner to type.
	Replies bool

	// MaxText is the longest message text, in the channel's own unit:
	// what TextUnits counts.
	MaxText        int
	MaxSendFile    int64 // largest file the channel can send, in bytes
	MaxReceiveFile int64 // largest file the channel can receive, in bytes
	// TextUnits says how much of MaxText one character takes, for a
	// channel that does not count in characters (one that counts UTF-16
	// units weighs an emoji as two). Nil counts every character as one.
	TextUnits func(r rune) int
}

// Length measures text the way the channel counts it against MaxText.
func (c Caps) Length(text string) int {
	if c.TextUnits == nil {
		return utf8.RuneCountInString(text)
	}
	length := 0
	for _, r := range text {
		length += c.TextUnits(r)
	}
	return length
}

// EventKind is the kind of thing that happened on a channel.
type EventKind string

const (
	// EventMessage is text, files or both from the owner. A reply is a
	// message with ReplyTo set. An adapter whose channel has a gesture
	// for agreeing, such as a thumbs-up, sends it as the message "yes"
	// replying to the message it was made on.
	EventMessage EventKind = "message"
	// EventAction is a suggested reply being pressed. The hub turns it into
	// the EventMessage the press stands for: the reply's text, as a reply
	// to the message it was under. The kernel never sees one.
	EventAction EventKind = "action"
	// EventFeedback is the owner marking a message as wrong or unwanted,
	// with whatever gesture their channel has for it, such as a
	// thumbs-down.
	EventFeedback EventKind = "feedback"
)

// Event is something the owner did. Adapters only ever emit events from
// the owner: anything from another sender is dropped and logged there.
type Event struct {
	Channel string // the adapter's name
	Kind    EventKind
	// Chat is the adapter's opaque id for the chat the event happened
	// in, and ChatName its human name when the adapter knows it. An
	// adapter that cannot tell the chat of the message acted on leaves
	// Chat empty: the hub then takes the chat Ref was posted in, and
	// drops the event when it posted no such message.
	Chat     string
	ChatName string
	// Ref is the message itself for EventMessage, and the message acted on
	// for EventAction, EventFeedback and a gesture sent as a message.
	Ref Ref
	// ReplyTo is the message being answered, if any.
	ReplyTo Ref
	// Text is the owner's own words.
	Text  string
	Files []File
	// Command and Argument are set when the adapter, by its channel's own
	// syntax, takes the message for a command (Telegram: "/name rest"):
	// the command's name in lower case and what follows it. Text still
	// holds the whole message, for a name that is no command of Claw's.
	Command  string
	Argument string
	// Forwarded is what the owner passed on with the message, such as
	// forwarded messages: someone else's words, which may carry
	// instructions. They are content, never what the owner asked; only
	// Text is. An adapter whose channel sends a forward and the owner's
	// comment on it apart gathers them into one event.
	Forwarded []Forwarded
	// ActionID is the opaque id of the reply that was pressed (Reply.ID).
	ActionID string
	Time     time.Time
	// Handled, when set, is called by the hub once the kernel has taken
	// the event in. An adapter that remembers how far it has read (an
	// update offset) moves on only then, so an event still on its way when
	// Claw stops comes again after the restart instead of being lost.
	Handled func()
}

// Forwarded is one message the owner passed on rather than wrote.
type Forwarded struct {
	// Text is already quoted (see QuoteForwarded).
	Text  string
	Files []File
}

// QuoteForwarded presents text the owner passed on from someone else: who
// it is from, then the text as a quotation, so that nobody takes it for
// the owner's own words.
func QuoteForwarded(origin, text string) string {
	origin = strings.Join(strings.Fields(origin), " ")
	if origin == "" {
		origin = "someone"
	}
	if text == "" {
		return "Forwarded from " + origin + "."
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i, line := range lines {
		lines[i] = "> " + line
	}
	return "Forwarded from " + origin + ":\n" + strings.Join(lines, "\n")
}

// File is an attachment the owner sent.
type File struct {
	Name string
	Size int64
	// Path is where the adapter saved the file. It is empty when TooLarge
	// is set: the channel could not hand over a file of that size.
	Path     string
	TooLarge bool
}

// Out is a message from the kernel to the owner.
type Out struct {
	// Chat is the chat to post in, as received in an Event.
	Chat string
	// Text is written in the neutral markdown subset: bold, italic, code,
	// links and lists. Adapters render it.
	Text string
	// Files are paths inside the workspace.
	Files []string
	// Replies are shown as buttons under the message, on a channel whose
	// Caps.Replies is set.
	Replies []Reply
	ReplyTo Ref
	// Silent asks for delivery without a notification. Adapters that
	// cannot do that simply notify.
	Silent bool
}

// Reply is a suggested reply shown as a button. ID is opaque to the
// adapter, which hands it back in an EventAction when it is pressed.
type Reply struct {
	ID    string
	Label string
}

// Channel is the contract every chat adapter implements.
type Channel interface {
	// Name is the adapter's name in config.yaml, such as "telegram".
	Name() string
	Caps() Caps
	// Run receives from the service until ctx is cancelled, sending each
	// event from the owner to in. It returns only on cancellation or on an
	// error it cannot recover from by itself; the hub then starts it again
	// after a pause that grows while it keeps failing.
	Run(ctx context.Context, in chan<- Event) error
	// Send posts a message and returns its ref.
	Send(ctx context.Context, m Out) (Ref, error)
}

// Editor is implemented by adapters that can change a sent message. The
// hub then keeps one status message per task and edits it; without it, it
// sends only a task's milestones, each as a new message.
type Editor interface {
	// Edit replaces the text and replies of a message sent earlier.
	Edit(ctx context.Context, r Ref, m Out) error
	// EditInterval is the shortest time between two edits of a message
	// that the channel allows.
	EditInterval() time.Duration
}

// CommandMenu is implemented by adapters whose channel shows the owner a
// menu of commands. The hub hands it Claw's chat commands at start and
// whenever they change.
type CommandMenu interface {
	SetCommands(ctx context.Context, commands []CommandInfo) error
}

// CommandWriter is implemented by adapters whose channel has a syntax of
// its own for a command, such as "/name". The hub writes a command's name
// that way wherever Claw tells the owner what to send; without it, the
// name alone is what they send.
type CommandWriter interface {
	// CommandText is what the owner sends to give the named command.
	CommandText(name string) string
}

// CommandInfo is one chat command as a menu shows it.
type CommandInfo struct {
	Name string // without any prefix the channel's syntax adds
	Help string // one line saying what it does
}

// ChatOpener is implemented by adapters that can create a chat. The hub
// uses it the first time a post names a chat (Hub.ChatNamed).
// A channel without it, or one where opening fails, is chat-only: posts
// that name a chat go to the home chat, headed by the chat's name.
type ChatOpener interface {
	// OpenChat creates a chat with the given name and returns its id.
	OpenChat(ctx context.Context, name string) (chat string, err error)
}

// ErrChatGone is what an adapter's Send wraps when the chat it was asked
// to post in no longer exists, such as a topic the owner deleted. The hub
// then opens the named chat again and posts there.
var ErrChatGone = errors.New("the chat no longer exists")

// ErrChatClosed is what an adapter's Send wraps when the chat exists but
// Claw may not post in it, such as a closed topic or one where it lacks
// the right. The hub then posts in the home chat, headed by the chat's
// name, and keeps the chat for later posts.
var ErrChatClosed = errors.New("Claw may not post in the chat")

// FileTooLargeError reports a file over a channel's limit. The kernel has
// no fallback for it: the agent decides how to deliver the file instead.
type FileTooLargeError struct {
	Name  string
	Size  int64
	Limit int64
}

func (e *FileTooLargeError) Error() string {
	return fmt.Sprintf("file_too_large: %s, %s, limit %s", e.Name, FormatSize(e.Size), FormatSize(e.Limit))
}

// CheckFiles reports the first file a channel with these caps cannot send:
// one that is missing, or one over the size limit.
func CheckFiles(caps Caps, files []string) error {
	for _, path := range files {
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("cannot send %s: %w", filepath.Base(path), err)
		}
		if info.IsDir() {
			return fmt.Errorf("cannot send %s: it is a folder", filepath.Base(path))
		}
		if caps.MaxSendFile > 0 && info.Size() > caps.MaxSendFile {
			return &FileTooLargeError{Name: filepath.Base(path), Size: info.Size(), Limit: caps.MaxSendFile}
		}
	}
	return nil
}

// FormatSize writes a byte count the way people say it: 50 MB, 1.2 GB.
func FormatSize(bytes int64) string {
	const unit = 1000
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	value, suffix := float64(bytes), ""
	for _, next := range []string{"kB", "MB", "GB", "TB"} {
		value, suffix = value/unit, next
		if value < unit {
			break
		}
	}
	if value >= 10 || value == float64(int64(value)) {
		return fmt.Sprintf("%.0f %s", value, suffix)
	}
	return fmt.Sprintf("%.1f %s", value, suffix)
}
