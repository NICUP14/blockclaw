package chat

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"blockclaw/internal/config"
	"blockclaw/internal/store"
)

// Kind is the type of a message from the kernel. It decides whether the
// owner's phone buzzes, according to the notify block of config.yaml.
type Kind string

const (
	KindUpdate   Kind = "update"    // an interim note; always silent
	KindResult   Kind = "result"    // a task finished
	KindFailed   Kind = "failed"    // a task gave up
	KindNeedsYou Kind = "needs_you" // blocked on something only the owner can give
	KindNotice   Kind = "notice"    // a reply to a control command; silent
)

// Post is a message the kernel wants delivered to a chat.
type Post struct {
	Kind  Kind
	Text  string
	Files []string
	// Replies are short replies suggested under the message, written by
	// whoever wrote it, in the same step: "Done", "Snooze 1 hour". A press
	// sends the reply's text as the owner's reply to the message, an
	// ordinary message like one they typed. Nothing else stands behind it.
	Replies []string
	// Reverse undoes what the message's sender changed, newest change
	// first. The message then also offers UndoReply.
	Reverse []store.ToolCall
	// Request is Claw's copy of the owner's words the message answered
	// without a task. The message then also offers TaskReply. Words is
	// the owner's words alone, without the context lines Request holds.
	Request string
	Words   string
	// TaskID ties the message to a task, so a reply to it reaches that task.
	TaskID int64
	// ReplyTo makes the message an answer to an earlier one.
	ReplyTo Ref
	// Urgent makes the phone buzz whatever the notify settings say: the
	// agent marked its result urgent, or the module whose message, or
	// whose task's result, it is chose a level that buzzes.
	Urgent bool
	// Quiet keeps the phone still whatever the notify settings say, unless
	// Urgent: the module whose task's result it is chose so.
	Quiet bool
	// Fill names the secrets whose placeholders may be filled into Text
	// as it leaves (HubOptions.FillSecrets). The loop sets it once the
	// use of each has been checked; nothing else is ever filled.
	Fill []string
}

// The replies Claw adds itself. They send the kernel's commands, which
// act the same on every channel and involve no model. Their text, what the
// owner types for one on a channel without buttons, is the command as the
// channel writes it (Hub.CommandText), filled in when they are offered.
var (
	// UndoReply takes back what the message's sender changed.
	UndoReply = store.Reply{Label: "Undo", Command: UndoCommand}
	// TaskReply hands the owner's words a quick answer answered to a task.
	TaskReply = store.Reply{Label: "Handle as task", Command: TaskCommand}
)

// The commands Claw's own replies send, by name.
const (
	UndoCommand = "undo"
	TaskCommand = "task"
)

// CommandText is what the owner sends on a channel to give the named
// command: as its adapter writes a command (CommandWriter), else the name
// alone.
func (h *Hub) CommandText(channel, name string) string {
	if writer, ok := h.channels[channel].(CommandWriter); ok {
		return writer.CommandText(name)
	}
	return name
}

// Incoming is an event from the owner, with its chat already resolved.
type Incoming struct {
	Event
	Chat store.Chat
	// Context holds lines that go before the owner's words wherever they
	// count as what the owner asked: the replies Claw suggested under
	// the message they answer. They are Claw's words, never the
	// owner's. Empty when there are none, and for anything the owner
	// passed on rather than wrote.
	Context []string
	// Answering is Claw's message the owner's words answer, nil when
	// there is none.
	Answering *Answering
}

// Answering is Claw's message an owner's message answers: the one it
// replies to (or whose reply was pressed), else the one its chat is
// waiting on (an unanswered question first, then the latest message that
// offered replies).
type Answering struct {
	// Text is the message as the owner read it, for the task and the
	// quick pass to act on what it is about. It is never the owner's
	// words, and the classifier never sees it.
	Text string
	// TaskID is the task that sent it; 0 when none did.
	TaskID int64
	// Reverse undoes what the message's sender changed, newest change
	// first, and Request is the owner's words a quick answer answered,
	// Words those words alone. They come only with the /undo or /task that
	// acts on them, and only once: nothing is undone twice.
	Reverse []store.ToolCall
	Request string
	Words   string
}

// Handler receives the owner's events. It must return quickly: anything
// slow belongs in a task, so that control commands are never delayed.
type Handler interface {
	Handle(ctx context.Context, incoming Incoming)
}

// Hub is the kernel's side of the chat layer. It runs the adapters, turns
// their events into Incoming values, and delivers the kernel's messages
// while working around whatever a channel cannot do.
type Hub struct {
	channels map[string]Channel
	core     *store.Core
	config   func() config.Config
	// scratch is a folder in the workspace for text that had to be turned
	// into an attachment.
	scratch string
	logger  *slog.Logger
	// fill fills the secrets a message to the owner may carry; see
	// HubOptions.FillSecrets.
	fill func(text string, approved []string) string
	// failing is told when a channel keeps failing; see HubOptions.Failing.
	failing func(channel string, err error)

	// Restarting a channel whose Run returned; fields so tests need not wait.
	restartMin, restartMax, restartReset time.Duration

	mu       sync.Mutex
	statuses map[int64]*statusLine    // by task
	states   map[string]*channelState // by channel
	// namedChats is held while a named chat is looked up or opened, so
	// two posts at once never open it twice (named.go).
	namedChats sync.Mutex
}

// HubOptions configures a Hub.
type HubOptions struct {
	Channels []Channel
	Core     *store.Core
	Config   func() config.Config
	// ScratchDir is a folder in the workspace for long messages that are
	// sent as files.
	ScratchDir string
	Logger     *slog.Logger
	// FillSecrets fills the secrets a message to the owner may carry
	// (secrets.Store.FillForChat): those the post's Fill names. It runs on
	// the text as it leaves for the channel, never on anything stored or
	// shown to the agent.
	FillSecrets func(text string, approved []string) string
	// Failing is called once when a channel has failed several times in a
	// row, so the kernel can file an issue; the hub keeps restarting it.
	Failing func(channel string, err error)
}

// NewHub returns a hub over the given channels.
func NewHub(opts HubOptions) *Hub {
	hub := &Hub{
		channels: map[string]Channel{},
		core:     opts.Core,
		config:   opts.Config,
		scratch:  opts.ScratchDir,
		logger:   opts.Logger,
		fill:     opts.FillSecrets,
		failing:  opts.Failing,
		statuses: map[int64]*statusLine{},
		states:   map[string]*channelState{},

		restartMin: restartMin, restartMax: restartMax, restartReset: restartReset,
	}
	if hub.logger == nil {
		hub.logger = slog.Default()
	}
	for _, channel := range opts.Channels {
		hub.channels[channel.Name()] = channel
		hub.states[channel.Name()] = &channelState{}
	}
	return hub
}

// SetCommands shows the chat commands in the menu of every channel that
// has one. A channel that cannot take them is logged, never fatal: the
// commands work without the menu.
func (h *Hub) SetCommands(ctx context.Context, commands []CommandInfo) {
	for name, channel := range h.channels {
		menu, ok := channel.(CommandMenu)
		if !ok {
			continue
		}
		if err := menu.SetCommands(ctx, commands); err != nil {
			h.logger.Warn("could not set the command menu of a channel", "channel", name, "error", err)
		}
	}
}

// Channel returns the adapter with the given name.
func (h *Hub) Channel(name string) (Channel, bool) {
	channel, ok := h.channels[name]
	return channel, ok
}

// Run receives from every channel until ctx is cancelled and hands each
// event to the handler, one at a time and in order. A channel that stops
// is started again (channels.go); one broken channel never takes the
// others down.
func (h *Hub) Run(ctx context.Context, handler Handler) error {
	events := make(chan Event, 64)
	var adapters sync.WaitGroup
	for name, channel := range h.channels {
		adapters.Add(1)
		go func() {
			defer adapters.Done()
			h.keepRunning(ctx, name, channel, events)
		}()
	}

	for {
		select {
		case <-ctx.Done():
			// An event still in the buffer is not acknowledged: its
			// adapter hands it over again after the restart.
			adapters.Wait()
			return ctx.Err()
		case event := <-events:
			h.receive(ctx, handler, event)
			if event.Handled != nil && ctx.Err() == nil {
				event.Handled()
			}
		}
	}
}

func (h *Hub) receive(ctx context.Context, handler Handler, event Event) {
	chat, ok := h.chatOf(event)
	if !ok {
		return
	}
	if chat.Name == "" {
		chat.Name = "chat"
	}
	// A file over the channel's limit never arrived: say so at once.
	event.Files = h.received(ctx, chat, event, event.Files)
	if len(event.Forwarded) > 0 {
		forwarded := make([]Forwarded, 0, len(event.Forwarded))
		for _, forward := range event.Forwarded {
			forward.Files = h.received(ctx, chat, event, forward.Files)
			forwarded = append(forwarded, forward)
		}
		event.Forwarded = forwarded
	}
	if event.Kind == EventAction {
		pressed, ok := h.pressed(ctx, chat, event)
		if !ok {
			return
		}
		event = pressed
	}
	incoming := Incoming{Event: event, Chat: chat}
	// Only the owner's own words answer what Claw offered; what they
	// passed on alone answers nothing.
	if event.Kind == EventMessage && (event.Text != "" || len(event.Files) > 0) {
		h.answer(&incoming)
	}
	handler.Handle(ctx, incoming)
}

// chatOf is the chat an event happened in. An adapter that could not
// tell leaves it to the hub, which takes the chat of the message the
// event is about; an event about a message Claw does not know is
// dropped.
func (h *Hub) chatOf(event Event) (store.Chat, bool) {
	if event.Chat != "" {
		chat, err := h.core.EnsureChat(event.Channel, event.Chat, event.ChatName)
		if err != nil {
			h.logger.Error("could not record the chat of an event", "error", err)
			return store.Chat{}, false
		}
		return chat, true
	}
	chat, err := h.core.ChatOfMessage(event.Channel, string(event.Ref))
	if errors.Is(err, store.ErrNotFound) {
		h.logger.Info("dropped an event about a message Claw did not post", "channel", event.Channel, "kind", event.Kind)
		return store.Chat{}, false
	}
	if err != nil {
		h.logger.Error("could not look up the chat of an event", "error", err)
		return store.Chat{}, false
	}
	return chat, true
}

// received keeps the files that arrived, and tells the owner about each
// one over the channel's limit, which never did.
func (h *Hub) received(ctx context.Context, chat store.Chat, event Event, files []File) []File {
	var received []File
	for _, file := range files {
		if !file.TooLarge {
			received = append(received, file)
			continue
		}
		limit := h.channels[event.Channel].Caps().MaxReceiveFile
		h.Send(ctx, chat, Post{Kind: KindNotice, ReplyTo: event.Ref, Text: fmt.Sprintf(
			"**%s** (%s) is over this channel's limit of %s, so I did not receive it. Please share it another way, for example as a link.",
			file.Name, FormatSize(file.Size), FormatSize(limit))})
	}
	return received
}

// pressed turns the press of a suggested reply into what it stands for:
// the owner sending the reply's text as a reply to the message it was
// under. A reply offered in another chat is refused.
func (h *Hub) pressed(ctx context.Context, chat store.Chat, event Event) (Event, bool) {
	id, number, _ := strings.Cut(event.ActionID, ".")
	offer, err := h.core.Offer(id)
	if errors.Is(err, store.ErrNotFound) {
		// As for a typed reply (offerFor): a press can come before its
		// offer is written down, so it looks once more.
		time.Sleep(offerSettle)
		offer, err = h.core.Offer(id)
	}
	index, bad := strconv.Atoi(number)
	if err != nil || bad != nil || index < 0 || index >= len(offer.Replies) {
		h.logger.Warn("a pressed reply is not known", "id", event.ActionID, "error", err)
		h.Send(ctx, chat, Post{Kind: KindNotice, ReplyTo: event.Ref, Text: "That reply is no longer available: type it instead."})
		return Event{}, false
	}
	if offer.ChatID != chat.ID {
		h.logger.Warn("a reply was pressed in another chat than it was offered in", "id", event.ActionID, "offered", offer.ChatID, "pressed", chat.ID)
		return Event{}, false
	}
	reply := offer.Replies[index]
	event.Kind, event.Text, event.ReplyTo, event.ActionID = EventMessage, reply.Text, event.Ref, ""
	// A reply that stands for a command is that command; nothing else is.
	event.Command, event.Argument = reply.Command, ""
	return event, true
}

// answer adds to a message from the owner what it answers: the context
// lines of the offer it answers, and Claw's message. The offer closes:
// a later message no longer answers it, unless it replies to it. /undo and
// /task take what they act on instead; any other command leaves it open.
func (h *Hub) answer(incoming *Incoming) {
	offer, ok := h.offerFor(incoming.Chat, incoming.Event)
	if !ok {
		return
	}
	if len(offer.Replies) > 0 {
		incoming.Context = []string{suggested(offer.Replies)}
	}
	incoming.Answering = &Answering{Text: offer.Text, TaskID: offer.TaskID}
	switch incoming.Command {
	case UndoCommand:
		incoming.Answering.Reverse = h.takeReverse(offer)
	case TaskCommand:
		if offer.Request != "" {
			incoming.Answering.Reverse = h.takeReverse(offer)
			incoming.Answering.Request, incoming.Answering.Words = offer.Request, offer.Words
		}
	case "":
		if err := h.core.CloseOffer(offer.ID); err != nil {
			h.logger.Warn("could not close an answered offer", "error", err)
		}
	}
}

// suggested is the context line of an offer: the replies Claw
// suggested, as the owner saw them.
func suggested(replies []store.Reply) string {
	labels := make([]string, 0, len(replies))
	for _, reply := range replies {
		labels = append(labels, reply.Label)
	}
	return "Suggested replies: " + strings.Join(labels, " · ")
}

// Picked returns which of the offered replies the owner's words are, as
// a press sends one or as they typed it: the reply's text, with spacing
// and case aside. Words that are none of them pick nothing.
func Picked(replies []string, words string) (int, bool) {
	words = strings.Join(strings.Fields(words), " ")
	for i, reply := range replies {
		if words != "" && strings.EqualFold(strings.Join(strings.Fields(reply), " "), words) {
			return i, true
		}
	}
	return -1, false
}

// PickedSeveral returns which of the offered replies that are numbers the
// owner's words pick together, in the order offered: "1 and 3", "1, 3",
// "1 3" and "3,1" pick the replies 1 and 3. The words must be nothing but
// such numbers, each once, written as offered, and the separators between
// them: spaces, a comma, "&" or "+", and the word "and" (in English only:
// no other words count, in any language). Anything else, a number that is
// not offered ("10" when 1 to 3 are), any other word or character ("10
// euros", "yes 1"), a number given twice, or a separator with no number on
// one side, picks nothing: a number that means something else is never
// read as a pick.
func PickedSeveral(replies []string, words string) ([]int, bool) {
	words = strings.NewReplacer(",", " , ", "&", " & ", "+", " + ").Replace(words)
	var picked []int
	symbol, and := false, false // the separators since the last number
	for i, token := range strings.Fields(words) {
		switch {
		case token == "," || token == "&" || token == "+":
			if i == 0 || symbol || and {
				return nil, false
			}
			symbol = true
		case strings.EqualFold(token, "and"):
			if i == 0 || and {
				return nil, false
			}
			and = true
		default:
			at := slices.Index(replies, token)
			if at < 0 || !digits(token) || slices.Contains(picked, at) {
				return nil, false
			}
			picked = append(picked, at)
			symbol, and = false, false
		}
	}
	if len(picked) == 0 || symbol || and {
		return nil, false
	}
	slices.Sort(picked)
	return picked, true
}

// digits reports whether s is a number written in the digits 0 to 9.
func digits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// takeReverse takes the calls that undo an offer's message's changes.
func (h *Hub) takeReverse(offer store.Offer) []store.ToolCall {
	reverse, err := h.core.TakeReverse(offer.ID)
	if err != nil {
		h.logger.Error("could not take the calls that undo a message's changes", "error", err)
	}
	return reverse
}

// offerSettle is how long a reply or a press that finds no offer waits
// before it looks once more: the owner's choice, a quarter second.
const offerSettle = 250 * time.Millisecond

// offerFor is the offer a message from the owner answers: the one under
// the message it replies to, else the one its chat is waiting on.
func (h *Hub) offerFor(chat store.Chat, event Event) (store.Offer, bool) {
	if event.ReplyTo != "" {
		offer, err := h.core.OfferAt(chat.ID, string(event.ReplyTo))
		if errors.Is(err, store.ErrNotFound) {
			// A message's offer is written down once the channel has
			// said where the message went. A reply can come in that
			// moment, so a reply that finds nothing looks once more.
			time.Sleep(offerSettle)
			offer, err = h.core.OfferAt(chat.ID, string(event.ReplyTo))
		}
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				h.logger.Error("could not look up the replies a message answers", "error", err)
			}
			return store.Offer{}, false
		}
		return offer, true
	}
	open, err := h.core.OpenOffers(chat.ID)
	if err != nil {
		h.logger.Error("could not look up the replies a message answers", "error", err)
		return store.Offer{}, false
	}
	return h.waitingOn(open)
}

// waitingOn picks, from a chat's open offers, newest first, the one a
// message that replies to nothing answers: a question whose task still
// waits for the answer comes first, whatever was posted after it; else
// the newest offer that is not a question. A question whose task no
// longer waits is answered by nothing.
func (h *Hub) waitingOn(open []store.Offer) (store.Offer, bool) {
	for _, offer := range open {
		if offer.Question && h.waits(offer.TaskID) {
			return offer, true
		}
	}
	for _, offer := range open {
		if !offer.Question {
			return offer, true
		}
	}
	return store.Offer{}, false
}

// waits reports whether a task is waiting for the owner.
func (h *Hub) waits(taskID int64) bool {
	task, err := h.core.Task(taskID)
	return err == nil && task.Status == store.TaskWaiting
}

// CheckFiles reports the first file that the chat's channel cannot send:
// one that is missing, or one over the channel's size limit.
func (h *Hub) CheckFiles(chat store.Chat, files []string) error {
	channel, ok := h.channels[chat.Channel]
	if !ok {
		return fmt.Errorf("the chat channel %q is not configured", chat.Channel)
	}
	return CheckFiles(channel.Caps(), files)
}

// Room is how much more text the chat's channel takes in one message
// with the post, in the channel's own unit (Caps.Length): its MaxText
// less the post's text as it would be sent, with the replies written under
// it where the channel shows no buttons. It is negative when the post is
// over, and math.MaxInt for a channel without a limit.
func (h *Hub) Room(chat store.Chat, post Post) int {
	channel, ok := h.channels[chat.Channel]
	if !ok {
		return math.MaxInt
	}
	caps := channel.Caps()
	if caps.MaxText <= 0 {
		return math.MaxInt
	}
	text := strings.TrimSpace(post.Text)
	if offer := offered(post, func(name string) string { return h.CommandText(chat.Channel, name) }); offer != nil && len(offer.Replies) > 0 && !caps.Replies {
		text = strings.TrimSpace(text + "\n\n" + replyLine(offer.Replies))
	}
	return caps.MaxText - caps.Length(text)
}

// Send delivers a post to a chat and returns the ref of the message that
// carries its text.
//
// Text over the channel's limit is sent as a summary plus an attached file.
// A file over the channel's limit is not worked around: the error says so
// and the agent decides what to do instead. A named chat that no
// longer exists is opened again, once, and the post sent there.
func (h *Hub) Send(ctx context.Context, chat store.Chat, post Post) (Ref, error) {
	channel, ok := h.channels[chat.Channel]
	if !ok {
		return "", fmt.Errorf("the chat channel %q is not configured", chat.Channel)
	}
	caps := channel.Caps()
	if err := CheckFiles(caps, post.Files); err != nil {
		return "", err
	}

	out := Out{Chat: chat.Ref, Text: strings.TrimSpace(post.Text), Files: post.Files, ReplyTo: post.ReplyTo, Silent: !h.notifies(post)}
	offer := offered(post, func(name string) string { return h.CommandText(chat.Channel, name) })
	switch {
	case offer == nil || len(offer.Replies) == 0:
	case caps.Replies:
		for i, reply := range offer.Replies {
			out.Replies = append(out.Replies, Reply{ID: fmt.Sprintf("%s.%d", offer.ID, i), Label: reply.Label})
		}
	default:
		out.Text = strings.TrimSpace(out.Text + "\n\n" + replyLine(offer.Replies))
	}

	// The length that counts is the one that leaves, with its secrets
	// filled in; the text that spills into the file stays unfilled, since
	// the agent can read that file.
	if !fits(caps, h.filled(out.Text, post.Fill)) {
		attachment, err := h.textAsFile(out.Text, post.TaskID)
		if err != nil {
			return "", err
		}
		out.Text = h.cutToFit(caps, out.Text, post.Fill)
		out.Files = append(out.Files, attachment)
	}
	text := out.Text
	out.Text = h.filled(text, post.Fill)
	ref, err := channel.Send(ctx, out)
	sentIn := chat
	if errors.Is(err, ErrChatGone) {
		if moved, heading, ok := h.reopened(ctx, chat); ok {
			out.Chat, sentIn = moved.Ref, moved
			if heading != "" {
				out.Text = h.filled(Heading(heading, text), post.Fill)
			}
			ref, err = channel.Send(ctx, out)
		}
	}
	if errors.Is(err, ErrChatClosed) {
		if home, heading, ok := h.instead(chat); ok {
			out.Chat, sentIn = home.Ref, home
			out.Text = h.filled(Heading(heading, text), post.Fill)
			ref, err = channel.Send(ctx, out)
		}
	}
	if err != nil {
		return "", err
	}
	if post.TaskID != 0 {
		if err := h.core.PutRef(chat.Channel, string(ref), post.TaskID, refKind(post.Kind)); err != nil {
			h.logger.Error("could not record a message ref", "error", err)
		}
	}
	if offer != nil {
		offer.ChatID, offer.Ref = sentIn.ID, string(ref)
		h.putOffer(*offer)
	}
	return ref, nil
}

// putOffer keeps the offer a message made and closes those it replaces in
// its chat: a question closes every open offer, anything else the open
// ones that are not questions. An unanswered question stays the offer its
// chat waits on, ahead of a message posted after it, such as a reminder.
func (h *Hub) putOffer(offer store.Offer) {
	if err := h.core.PutOffer(offer); err != nil {
		h.logger.Error("could not record the replies offered under a message", "error", err)
		return
	}
	open, err := h.core.OpenOffers(offer.ChatID)
	if err != nil {
		h.logger.Error("could not look up the open offers of a chat", "error", err)
	}
	for _, old := range open {
		if old.ID != offer.ID && (offer.Question || !old.Question) {
			if err := h.core.CloseOffer(old.ID); err != nil {
				h.logger.Warn("could not close an offer", "error", err)
			}
		}
	}
}

// offered is the offer a post makes: the replies its writer wrote, then
// Claw's own, Undo and Handle as task, when the post carries what they
// act on, each with its command as the channel writes it (written). A
// question is an offer even without replies, so that its answer is the
// question's. Nil when it offers nothing.
func offered(post Post, written func(command string) string) *store.Offer {
	var replies []store.Reply
	seen := map[string]bool{}
	add := func(reply store.Reply) {
		if reply.Text == "" || seen[reply.Text] {
			return
		}
		seen[reply.Text] = true
		replies = append(replies, reply)
	}
	for _, text := range post.Replies {
		text = strings.Join(strings.Fields(text), " ")
		add(store.Reply{Label: text, Text: text})
	}
	own := func(reply store.Reply) {
		reply.Text = written(reply.Command)
		add(reply)
	}
	if len(post.Reverse) > 0 {
		own(UndoReply)
	}
	request := strings.TrimSpace(post.Request)
	if request != "" {
		own(TaskReply)
	}
	question := post.Kind == KindNeedsYou
	if len(replies) == 0 && !question {
		return nil
	}
	return &store.Offer{ID: randomID(), TaskID: post.TaskID, Text: strings.TrimSpace(post.Text),
		Replies: replies, Question: question, Reverse: post.Reverse, Request: request, Words: strings.TrimSpace(post.Words)}
}

// replyLine writes the replies for a channel that cannot show them as
// buttons: what to type for each.
func replyLine(replies []store.Reply) string {
	texts := make([]string, 0, len(replies))
	for _, reply := range replies {
		texts = append(texts, reply.Text)
	}
	return "Reply: " + strings.Join(texts, " · ")
}

func refKind(kind Kind) string {
	switch kind {
	case KindResult, KindFailed:
		return store.RefResult
	case KindNeedsYou:
		return store.RefQuestion
	}
	return store.RefReport
}

// notifies applies the notify block of config.yaml to a post, unless its
// sender decided (Urgent, Quiet).
func (h *Hub) notifies(post Post) bool {
	switch {
	case post.Urgent:
		return true
	case post.Quiet:
		return false
	}
	policy := h.config().Notify
	switch post.Kind {
	case KindResult:
		return policy.Result
	case KindFailed:
		return policy.Failed
	case KindNeedsYou:
		return policy.NeedsYou
	}
	return false
}

func randomID() string {
	var raw [9]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprint(time.Now().UnixNano())
	}
	return hex.EncodeToString(raw[:])
}

// textAsFile saves a message that is too long for the channel as a
// markdown file to attach.
func (h *Hub) textAsFile(text string, taskID int64) (string, error) {
	if h.scratch == "" {
		return "", errors.New("the message is too long for the channel and there is no folder to save it in")
	}
	if err := os.MkdirAll(h.scratch, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(h.scratch, fmt.Sprintf("message-%d-%s.md", taskID, randomID()[:6]))
	return path, os.WriteFile(path, []byte(text+"\n"), 0o644)
}

// filled is text with the secrets meant for the owner filled in.
func (h *Hub) filled(text string, approved []string) string {
	if h.fill == nil || len(approved) == 0 {
		return text
	}
	return h.fill(text, approved)
}

// fits reports whether text is within the channel's limit.
func fits(caps Caps, text string) bool {
	return caps.MaxText <= 0 || caps.Length(text) <= caps.MaxText
}

// cutToFit cuts text so that it fits the channel once its secrets are
// filled in. A filled secret can be longer than its placeholder, so the
// cut is made shorter by the difference until it fits.
func (h *Hub) cutToFit(caps Caps, text string, approved []string) string {
	limit := caps.MaxText
	for {
		cut := cutForChannel(text, limit, caps)
		over := caps.Length(h.filled(cut, approved)) - caps.MaxText
		if over <= 0 || limit <= over {
			return cut
		}
		limit -= over
	}
}

// cutForChannel shortens text to fit a limit in the channel's unit, ending
// at a paragraph or line where one is near, and says that the rest is
// attached. It cuts between characters, so it never splits one that the
// channel counts as two units.
func cutForChannel(text string, limit int, caps Caps) string {
	const note = "\n\n… (the full text is in the attached file)"
	budget := limit - caps.Length(note)
	if budget <= 0 || caps.Length(text) <= budget {
		return text
	}
	end, used := 0, 0
	for end < len(text) {
		r, size := utf8.DecodeRuneInString(text[end:])
		width := 1
		if caps.TextUnits != nil {
			width = caps.TextUnits(r)
		}
		if used+width > budget {
			break
		}
		used += width
		end += size
	}
	head := text[:end]
	for _, separator := range []string{"\n\n", "\n", ". "} {
		if cut := strings.LastIndex(head, separator); cut > len(head)/2 {
			head = head[:cut]
			break
		}
	}
	return strings.TrimRight(head, " \n") + note
}
