package chat

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/config"
	"blockclaw/internal/store"
)

type hubFixture struct {
	hub     *Hub
	channel *Fake
	core    *store.Core
	config  config.Config
	chat    store.Chat
	scratch string
}

func newHubFixture(t *testing.T) *hubFixture {
	t.Helper()
	dir := t.TempDir()
	core, err := store.OpenCore(filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { core.Close() })

	f := &hubFixture{channel: NewFake("telegram"), core: core, config: config.Default(), scratch: filepath.Join(dir, "scratch")}
	f.config.Channels = map[string]config.Channel{"telegram": {Token: "t", Settings: map[string]any{"owner_ids": []any{1}}}}
	f.hub = NewHub(HubOptions{
		Channels:   []Channel{f.channel},
		Core:       core,
		Config:     func() config.Config { return f.config },
		ScratchDir: f.scratch,
	})
	f.chat, _ = core.EnsureChat("telegram", "chat:7", "villa")
	return f
}

func (f *hubFixture) task(t *testing.T) store.Task {
	t.Helper()
	task, err := f.core.CreateTask(store.Task{ChatID: f.chat.ID, Kind: store.KindChat, Goal: "g", Role: "default"})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// waitingTask is a task waiting for the owner's answer.
func (f *hubFixture) waitingTask(t *testing.T) store.Task {
	t.Helper()
	task := f.task(t)
	task.Status = store.TaskWaiting
	if err := f.core.SaveTask(task); err != nil {
		t.Fatal(err)
	}
	return task
}

func TestNotifyPolicyDecidesWhatBuzzes(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	tests := []struct {
		post       Post
		wantSilent bool
	}{
		{Post{Kind: KindUpdate, Text: "working"}, true},
		{Post{Kind: KindNotice, Text: "status"}, true},
		{Post{Kind: KindResult, Text: "done"}, false},
		{Post{Kind: KindFailed, Text: "gave up"}, false},
		{Post{Kind: KindNeedsYou, Text: "which one?"}, false},
		// The sender decided: a module's level, the agent's urgent mark.
		{Post{Kind: KindResult, Text: "nothing much", Quiet: true}, true},
		{Post{Kind: KindUpdate, Text: "the offer arrived", Urgent: true}, false},
		{Post{Kind: KindResult, Text: "urgent mail", Quiet: true, Urgent: true}, false},
	}
	for _, tt := range tests {
		if _, err := f.hub.Send(ctx, f.chat, tt.post); err != nil {
			t.Fatal(err)
		}
		sent := f.channel.Sent()
		if got := sent[len(sent)-1].Silent; got != tt.wantSilent {
			t.Errorf("%s (urgent=%v, quiet=%v): silent = %v, want %v", tt.post.Kind, tt.post.Urgent, tt.post.Quiet, got, tt.wantSilent)
		}
	}

	// The policy is configuration: switching results off makes them silent.
	f.config.Notify.Result = false
	f.hub.Send(ctx, f.chat, Post{Kind: KindResult, Text: "done"})
	f.hub.Send(ctx, f.chat, Post{Kind: KindResult, Text: "routine", Urgent: true})
	sent := f.channel.Sent()
	if !sent[len(sent)-2].Silent || sent[len(sent)-1].Silent {
		t.Error("changing the notify block did not change what buzzes")
	}
}

func TestSendRecordsRefsAndTheRepliesOffered(t *testing.T) {
	f := newHubFixture(t)
	task := f.task(t)

	undo := []store.ToolCall{{Tool: "reminders.cancel", Args: json.RawMessage(`{"id":4}`)}}
	ref, err := f.hub.Send(context.Background(), f.chat, Post{
		Kind: KindResult, Text: "Here is the plan.", TaskID: task.ID,
		Replies: []string{"Go ahead", " ", "Go  ahead", "Tomorrow instead"}, Reverse: undo,
	})
	if err != nil {
		t.Fatal(err)
	}
	out := f.channel.Sent()[0]
	var labels []string
	for _, reply := range out.Replies {
		labels = append(labels, reply.Label)
		if len(reply.ID) > 64 {
			t.Errorf("reply id %q is longer than a channel may carry", reply.ID)
		}
	}
	if out.Chat != "chat:7" || out.Text != "Here is the plan." || strings.Join(labels, " · ") != "Go ahead · Tomorrow instead · Undo" {
		t.Errorf("sent = %+v", out)
	}

	// The message is tied to its task, and its offer to the message.
	taskID, kind, err := f.core.TaskForRef("telegram", string(ref))
	if err != nil || taskID != task.ID || kind != store.RefResult {
		t.Errorf("ref = %d, %q, %v", taskID, kind, err)
	}
	offer, err := f.core.OfferAt(f.chat.ID, string(ref))
	if err != nil || offer.Text != "Here is the plan." || offer.TaskID != task.ID || len(offer.Reverse) != 1 ||
		offer.Replies[2] != (store.Reply{Label: "Undo", Text: "/undo", Command: UndoCommand}) || offer.Request != "" {
		t.Errorf("offer = %+v, %v", offer, err)
	}
}

func TestAPostWithoutRepliesOffersNothing(t *testing.T) {
	f := newHubFixture(t)
	ref, _ := f.hub.Send(context.Background(), f.chat, Post{Kind: KindNotice, Text: "Stopping."})
	if out := f.channel.Sent()[0]; len(out.Replies) != 0 {
		t.Errorf("sent = %+v", out)
	}
	if _, err := f.core.OfferAt(f.chat.ID, string(ref)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("an offer was stored for a message without replies: %v", err)
	}
}

func TestAChannelWithoutButtonsShowsTheRepliesAsALine(t *testing.T) {
	f := newHubFixture(t)
	f.channel.Limits.Replies = false
	ref, err := f.hub.Send(context.Background(), f.chat, Post{Kind: KindResult, Text: "Reminder set for Friday.",
		Replies: []string{"Earlier"}, Reverse: []store.ToolCall{{Tool: "reminders.cancel"}}, Request: "remind me on Friday"})
	if err != nil {
		t.Fatal(err)
	}
	out := f.channel.Sent()[0]
	if out.Text != "Reminder set for Friday.\n\nReply: Earlier · /undo · /task" || len(out.Replies) != 0 {
		t.Errorf("sent = %+v", out)
	}
	// What is kept is the message the owner read, not the line.
	if offer, _ := f.core.OfferAt(f.chat.ID, string(ref)); offer.Text != "Reminder set for Friday." || offer.Request != "remind me on Friday" {
		t.Errorf("offer = %+v", offer)
	}
}

// The hub writes a command as the channel's adapter does; a channel with
// no syntax of its own has the owner send the name alone.
func TestCommandsAreWrittenAsTheChannelWritesThem(t *testing.T) {
	f := newHubFixture(t)
	if got := f.hub.CommandText("telegram", UndoCommand); got != "/undo" {
		t.Errorf("CommandText = %q, want the fake's /undo", got)
	}
	plain := NewHub(HubOptions{Channels: []Channel{chatOnly{NewFake("plain")}}, Core: f.core, Config: func() config.Config { return f.config }})
	if got := plain.CommandText("plain", UndoCommand); got != "undo" {
		t.Errorf("CommandText without a syntax = %q, want undo", got)
	}
}

// Room is what the channel's limit leaves of one message with a post, as
// the post would be sent: with the replies written under it where the
// channel shows no buttons.
func TestRoomIsWhatOneMessageOfTheChannelLeaves(t *testing.T) {
	f := newHubFixture(t)
	f.channel.Limits.MaxText = 100
	post := Post{Kind: KindNeedsYou, Text: strings.Repeat("x", 60), Replies: []string{"Yes", "No"}}
	if room := f.hub.Room(f.chat, post); room != 40 {
		t.Errorf("Room = %d, want 40", room)
	}
	f.channel.Limits.Replies = false
	if room := f.hub.Room(f.chat, post); room != 40-len([]rune("\n\nReply: Yes · No")) {
		t.Errorf("Room without buttons = %d, want the reply line counted", room)
	}
	f.channel.Limits.MaxText = 0
	if room := f.hub.Room(f.chat, post); room != math.MaxInt {
		t.Errorf("Room without a limit = %d", room)
	}
}

func TestALongMessageIsCutAndSentWholeAsAFile(t *testing.T) {
	f := newHubFixture(t)
	f.channel.Limits.MaxText = 200
	task := f.task(t)
	long := "First paragraph of the answer.\n\n" + strings.Repeat("More detail follows here. ", 30)

	_, err := f.hub.Send(context.Background(), f.chat, Post{Kind: KindResult, Text: long, TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	out := f.channel.Sent()[0]
	if len([]rune(out.Text)) > 200 || !strings.HasPrefix(out.Text, "First paragraph") || !strings.HasSuffix(out.Text, "(the full text is in the attached file)") {
		t.Errorf("text is %d characters: %q", len([]rune(out.Text)), out.Text)
	}
	if len(out.Files) != 1 || !strings.HasSuffix(out.Files[0], ".md") {
		t.Fatalf("files = %v, want the full text attached as .md", out.Files)
	}
	if full, _ := os.ReadFile(out.Files[0]); !strings.Contains(string(full), "More detail follows here.") {
		t.Errorf("the attachment lacks the full text: %q", full)
	}
}

func TestOversizedFilesAreNotWorkedAround(t *testing.T) {
	f := newHubFixture(t)
	f.channel.Limits.MaxSendFile = 100
	big := filepath.Join(t.TempDir(), "plan.las")
	os.WriteFile(big, make([]byte, 1500), 0o644)

	_, err := f.hub.Send(context.Background(), f.chat, Post{Kind: KindResult, Text: "the scan", Files: []string{big}})
	var tooLarge *FileTooLargeError
	if !errors.As(err, &tooLarge) || err.Error() != "file_too_large: plan.las, 1.5 kB, limit 100 B" {
		t.Errorf("err = %v", err)
	}
	if len(f.channel.Sent()) != 0 {
		t.Error("the message was sent although its file is too large")
	}
}

func TestStatusIsOneMessageThatKeepsBeingEdited(t *testing.T) {
	f := newHubFixture(t)
	task := f.task(t)
	ctx := context.Background()

	f.hub.Status(ctx, f.chat, task.ID, "Understood: draw the plan", true)
	waitFor(t, func() bool { return len(f.channel.Sent()) == 1 })
	if out := f.channel.Sent()[0]; !out.Silent || out.Text != "Understood: draw the plan" {
		t.Errorf("first status = %+v", out)
	}

	// A burst of updates is coalesced into the latest text.
	for _, text := range []string{"step 1", "step 2", "step 3"} {
		f.hub.Status(ctx, f.chat, task.ID, text, false)
	}
	f.hub.EndStatus(ctx, f.chat, task.ID, "Done in 3 steps")

	if sent := f.channel.Sent(); len(sent) != 1 {
		t.Errorf("%d status messages were sent, want one that is edited", len(sent))
	}
	edits := f.channel.Edits()
	if len(edits) == 0 || edits[len(edits)-1].Out.Text != "Done in 3 steps" || !edits[len(edits)-1].Out.Silent {
		t.Errorf("edits = %+v", edits)
	}
	if len(edits) > 2 {
		t.Errorf("%d edits for a burst of updates; they should be coalesced", len(edits))
	}
	if _, kind, err := f.core.TaskForRef("telegram", string(edits[0].Ref)); err != nil || kind != store.RefStatus {
		t.Errorf("status ref kind = %q, %v", kind, err)
	}
}

func TestStatusWithoutEditingSendsOnlyMilestones(t *testing.T) {
	f := newHubFixture(t)
	f.hub = NewHub(HubOptions{Channels: []Channel{chatOnly{f.channel}}, Core: f.core, Config: func() config.Config { return f.config }})
	task := f.task(t)
	ctx := context.Background()

	f.hub.Status(ctx, f.chat, task.ID, "started", true)
	f.hub.Status(ctx, f.chat, task.ID, "step 1", false)
	f.hub.Status(ctx, f.chat, task.ID, "step 2", false)
	f.hub.EndStatus(ctx, f.chat, task.ID, "done")

	var texts []string
	for _, out := range f.channel.Sent() {
		texts = append(texts, out.Text)
	}
	if got := strings.Join(texts, "|"); got != "started|done" {
		t.Errorf("messages = %s, want only the milestones", got)
	}
	if len(f.channel.Edits()) != 0 {
		t.Error("a channel that cannot edit was asked to")
	}
}

type recordingHandler struct{ got chan Incoming }

func (r *recordingHandler) Handle(_ context.Context, incoming Incoming) { r.got <- incoming }

func TestRunResolvesChatsAndAnswersOversizedFiles(t *testing.T) {
	f := newHubFixture(t)
	handler := &recordingHandler{got: make(chan Incoming, 4)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.hub.Run(ctx, handler) }()

	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:9", ChatName: "office", Ref: "m1", Text: "here is the scan",
		Files: []File{{Name: "small.pdf", Size: 10, Path: "/home/claw/.claw/inbox/small.pdf"}, {Name: "huge.las", Size: 1_200_000_000, TooLarge: true}}})

	incoming := <-handler.got
	if incoming.Chat.Name != "office" || incoming.Chat.ID == 0 || incoming.Channel != "telegram" {
		t.Errorf("chat = %+v", incoming.Chat)
	}
	if len(incoming.Files) != 1 || incoming.Files[0].Name != "small.pdf" {
		t.Errorf("files = %+v, want only the one that arrived", incoming.Files)
	}
	sent := f.channel.Sent()
	if len(sent) != 1 || !strings.Contains(sent[0].Text, "**huge.las** (1.2 GB) is over this channel's limit of 20 MB") || sent[0].ReplyTo != "m1" {
		t.Errorf("reply about the oversized file = %+v", sent)
	}

	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Run returned %v", err)
	}
}

func TestChatsForMessagesWithoutANamedChat(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()

	if _, err := f.hub.HomeChat(); err == nil {
		t.Error("a home chat exists before the owner ever wrote")
	}
	f.hub.RememberHome(f.chat)
	if home, err := f.hub.HomeChat(); err != nil || home.ID != f.chat.ID {
		t.Errorf("HomeChat = %+v, %v", home, err)
	}

	// A chat the owner already has is found by its name.
	if chat, own, err := f.hub.ChatNamed(ctx, "villa"); err != nil || !own || chat.ID != f.chat.ID {
		t.Errorf("ChatNamed(villa) = %+v, %v, %v", chat, own, err)
	}

	f.hub.Notify(ctx, KindNeedsYou, "the web box keeps failing")
	sent := f.channel.Sent()
	if last := sent[len(sent)-1]; last.Chat != "chat:7" || last.Silent {
		t.Errorf("notice = %+v, want a notifying message in the home chat", last)
	}
}

// chatOnly is a channel that can only send: neither edit nor open chats.
type chatOnly struct{ Channel }

func TestANamedChatIsOpenedOnceAndReused(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	f.hub.RememberHome(f.chat)

	for _, text := range []string{"Call the bank", "Pay the rent"} {
		if _, err := f.hub.SendNamed(ctx, "Reminders", Post{Kind: KindUpdate, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	if opened := f.channel.Opened(); len(opened) != 1 || opened[0] != "Reminders" {
		t.Errorf("chats opened = %v, want Reminders once", opened)
	}
	// The key is the name, however it is written.
	if chat, own, _ := f.hub.ChatNamed(ctx, " reminders "); !own || chat.Ref != "chat-Reminders" || len(f.channel.Opened()) != 1 {
		t.Errorf("ChatNamed(reminders) = %+v, %v; opened %v", chat, own, f.channel.Opened())
	}
	for _, out := range f.channel.Sent() {
		if out.Chat != "chat-Reminders" || strings.HasPrefix(out.Text, "**") {
			t.Errorf("sent %+v, want it in the chat without a heading", out)
		}
	}
}

func TestARenamedChatKeepsGettingItsPosts(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	f.hub.RememberHome(f.chat)
	if _, err := f.hub.SendNamed(ctx, "Reminders", Post{Kind: KindUpdate, Text: "first"}); err != nil {
		t.Fatal(err)
	}
	// The owner renames the topic; their next message there carries the new name.
	if _, err := f.core.EnsureChat("telegram", "chat-Reminders", "To do"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.hub.SendNamed(ctx, "Reminders", Post{Kind: KindUpdate, Text: "second"}); err != nil {
		t.Fatal(err)
	}
	sent := f.channel.Sent()
	if last := sent[len(sent)-1]; last.Chat != "chat-Reminders" || len(f.channel.Opened()) != 1 {
		t.Errorf("after the rename: sent %+v, opened %v; want the same chat", last, f.channel.Opened())
	}
}

func TestADeletedChatIsOpenedAgainOnce(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	f.hub.RememberHome(f.chat)
	if _, err := f.hub.SendNamed(ctx, "Digest", Post{Kind: KindUpdate, Text: "Monday"}); err != nil {
		t.Fatal(err)
	}
	old, _, _ := f.hub.ChatNamed(ctx, "Digest")
	f.channel.Delete("chat-Digest")

	if _, err := f.hub.SendNamed(ctx, "Digest", Post{Kind: KindUpdate, Text: "Tuesday"}); err != nil {
		t.Fatalf("SendNamed after the delete: %v", err)
	}
	sent := f.channel.Sent()
	if last := sent[len(sent)-1]; last.Chat != "chat-Digest-2" || last.Text != "Tuesday" {
		t.Errorf("after the delete: sent %+v, want it in the reopened chat", last)
	}
	// Later posts go to the new chat at once, and a task that still holds
	// the old chat follows it there: the chat is opened again only once.
	if _, err := f.hub.SendNamed(ctx, "Digest", Post{Kind: KindUpdate, Text: "Wednesday"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.hub.Send(ctx, old, Post{Kind: KindUpdate, Text: "still working"}); err != nil {
		t.Fatal(err)
	}
	sent = f.channel.Sent()
	for _, out := range sent[len(sent)-2:] {
		if out.Chat != "chat-Digest-2" {
			t.Errorf("sent %+v, want it in the reopened chat", out)
		}
	}
	if opened := f.channel.Opened(); len(opened) != 2 {
		t.Errorf("chats opened = %v, want Digest twice", opened)
	}
	// A chat that is no named chat is not reopened.
	f.channel.Delete("chat:7")
	if _, err := f.hub.Send(ctx, f.chat, Post{Kind: KindUpdate, Text: "hello"}); !errors.Is(err, ErrChatGone) {
		t.Errorf("posting in a deleted chat that is no named chat: %v", err)
	}
}

// A chat Claw may not post in (a closed topic) is kept: the post goes
// to the home chat under the chat's name, and the next post tries the
// chat again.
func TestAPostToAClosedChatGoesToTheHomeChatUnderItsName(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	f.hub.RememberHome(f.chat)
	if _, err := f.hub.SendNamed(ctx, "Digest", Post{Kind: KindUpdate, Text: "Monday"}); err != nil {
		t.Fatal(err)
	}
	f.channel.Close("chat-Digest")
	if _, err := f.hub.SendNamed(ctx, "Digest", Post{Kind: KindUpdate, Text: "Tuesday"}); err != nil {
		t.Fatalf("SendNamed to a closed chat: %v", err)
	}
	sent := f.channel.Sent()
	if last := sent[len(sent)-1]; last.Chat != f.chat.Ref || last.Text != "**Digest**\nTuesday" {
		t.Errorf("sent %+v, want it in the home chat under the chat's name", last)
	}
	if again, _, _ := f.hub.ChatNamed(ctx, "Digest"); again.Ref != "chat-Digest" {
		t.Errorf("the chat became %+v, want it kept", again)
	}
	if opened := f.channel.Opened(); len(opened) != 1 {
		t.Errorf("chats opened = %v, want none opened again", opened)
	}
	// When the home chat is the closed chat itself, the refusal stands.
	home, _, _ := f.hub.ChatNamed(ctx, "Digest")
	f.hub.RememberHome(home)
	if _, err := f.hub.Send(ctx, home, Post{Kind: KindUpdate, Text: "Wednesday"}); !errors.Is(err, ErrChatClosed) {
		t.Errorf("posting in a closed home chat: %v", err)
	}
}

func TestAChatOnlyChannelGetsNamedPostsInTheHomeChatUnderTheirName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *hubFixture) Channel
	}{
		{"no chats at all", func(f *hubFixture) Channel { return chatOnly{f.channel} }},
		{"opening fails", func(f *hubFixture) Channel { f.channel.FailOpen = errors.New("not a forum"); return f.channel }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHubFixture(t)
			ctx := context.Background()
			f.hub = NewHub(HubOptions{Channels: []Channel{tc.setup(f)}, Core: f.core, Config: func() config.Config { return f.config }})
			f.hub.RememberHome(f.chat)

			chat, own, err := f.hub.ChatNamed(ctx, "Reminders")
			if err != nil || own || chat.ID != f.chat.ID {
				t.Errorf("ChatNamed = %+v, own %v, %v; want the home chat standing in", chat, own, err)
			}
			if _, err := f.hub.SendNamed(ctx, "Reminders", Post{Kind: KindUpdate, Text: "Call the bank"}); err != nil {
				t.Fatal(err)
			}
			sent := f.channel.Sent()
			if len(sent) != 1 || sent[0].Chat != "chat:7" || sent[0].Text != "**Reminders**\nCall the bank" {
				t.Errorf("sent %+v, want the post in the home chat headed by the chat's name", sent)
			}
		})
	}
}

func TestFormatSize(t *testing.T) {
	for bytes, want := range map[int64]string{0: "0 B", 999: "999 B", 1500: "1.5 kB", 50_000_000: "50 MB", 1_200_000_000: "1.2 GB", 20_000_000: "20 MB"} {
		if got := FormatSize(bytes); got != want {
			t.Errorf("FormatSize(%d) = %q, want %q", bytes, got, want)
		}
	}
}

// waitFor polls until the condition holds, failing the test after a second.
func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("the condition was not met in time")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// run starts the hub with a handler that records what reaches the kernel.
func (f *hubFixture) run(t *testing.T) *recordingHandler {
	t.Helper()
	handler := &recordingHandler{got: make(chan Incoming, 8)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.hub.Run(ctx, handler) }()
	t.Cleanup(func() { cancel(); <-done })
	return handler
}

func (r *recordingHandler) next(t *testing.T) Incoming {
	t.Helper()
	select {
	case incoming := <-r.got:
		return incoming
	case <-time.After(10 * time.Second):
		t.Fatal("nothing reached the kernel")
	}
	return Incoming{}
}

func TestAPressIsTheOwnerSendingTheReplyAsAReplyToTheMessage(t *testing.T) {
	f := newHubFixture(t)
	ref, _ := f.hub.Send(context.Background(), f.chat, Post{Kind: KindUpdate, Text: "⏰ Call Ana", Replies: []string{"Done", "Tomorrow"}})
	handler := f.run(t)

	f.channel.Emit(Event{Kind: EventAction, Chat: "chat:7", Ref: ref, ActionID: f.channel.Sent()[0].Replies[1].ID})
	pressed := handler.next(t)
	if pressed.Kind != EventMessage || pressed.Text != "Tomorrow" || pressed.ReplyTo != ref || pressed.ActionID != "" {
		t.Errorf("the press reached the kernel as %+v", pressed.Event)
	}
	if pressed.Answering == nil || pressed.Answering.Text != "⏰ Call Ana" || strings.Join(pressed.Context, "\n") != "Suggested replies: Done · Tomorrow" {
		t.Errorf("the press answers %+v, with the context %q", pressed.Answering, pressed.Context)
	}

	// Typed as a reply, the same text is the same message.
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m5", ReplyTo: ref, Text: "Tomorrow"})
	typed := handler.next(t)
	if typed.Text != pressed.Text || typed.ReplyTo != pressed.ReplyTo || typed.Answering == nil || typed.Answering.Text != pressed.Answering.Text ||
		strings.Join(typed.Context, "\n") != strings.Join(pressed.Context, "\n") {
		t.Errorf("typed %+v, pressed %+v", typed, pressed)
	}
}

func TestAPressInAnotherChatIsRefused(t *testing.T) {
	f := newHubFixture(t)
	ref, _ := f.hub.Send(context.Background(), f.chat, Post{Kind: KindUpdate, Text: "⏰ Call Ana", Replies: []string{"Done"}})
	handler := f.run(t)

	f.channel.Emit(Event{Kind: EventAction, Chat: "chat:8", Ref: ref, ActionID: f.channel.Sent()[0].Replies[0].ID})
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:8", Ref: "m2", Text: "hello"})
	if got := handler.next(t); got.Text != "hello" {
		t.Errorf("a press in another chat reached the kernel: %+v", got.Event)
	}
}

func TestAnUnknownPressIsAnsweredAndGoesNoFurther(t *testing.T) {
	f := newHubFixture(t)
	handler := f.run(t)
	f.channel.Emit(Event{Kind: EventAction, Chat: "chat:7", Ref: "m1", ActionID: "0a1b2c3d4e5f60718293"})
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m2", Text: "hello"})
	if got := handler.next(t); got.Text != "hello" {
		t.Errorf("an unknown press reached the kernel: %+v", got.Event)
	}
	if sent := f.channel.Sent(); len(sent) != 1 || !strings.Contains(sent[0].Text, "no longer available") || sent[0].ReplyTo != "m1" {
		t.Errorf("sent = %+v", sent)
	}
}

func TestAFreshMessageAnswersTheChatsLatestOfferAndAForwardNone(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	f.hub.Send(ctx, f.chat, Post{Kind: KindUpdate, Text: "⏰ Call Ana", Replies: []string{"Done"}})
	f.hub.Send(ctx, f.chat, Post{Kind: KindResult, Text: "The quote is saved.", Replies: []string{"Share it"}})
	handler := f.run(t)

	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m1", Text: "share it"})
	if got := handler.next(t); got.Answering == nil || got.Answering.Text != "The quote is saved." || strings.Join(got.Context, "\n") != "Suggested replies: Share it" {
		t.Errorf("a fresh message answers %+v (%q), want the newest offer", got.Answering, got.Context)
	}
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m2", Forwarded: []Forwarded{{Text: "Forwarded from Ana:\n> done"}}})
	if got := handler.next(t); got.Answering != nil || got.Context != nil {
		t.Errorf("a forward answers %+v (%q)", got.Answering, got.Context)
	}
	// A reply to a message without replies answers nothing, even with one open.
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m3", ReplyTo: "m1", Text: "and this"})
	if got := handler.next(t); got.Answering != nil || got.Context != nil {
		t.Errorf("a reply to a message without replies answers %+v", got.Answering)
	}
}

func TestAnAnsweredOfferClosesButACommandLeavesItOpen(t *testing.T) {
	f := newHubFixture(t)
	ref, _ := f.hub.Send(context.Background(), f.chat, Post{Kind: KindUpdate, Text: "⏰ Call Ana", Replies: []string{"Done"}})
	handler := f.run(t)

	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m1", Text: "/status", Command: "status"})
	if got := handler.next(t); got.Answering == nil {
		t.Error("a command does not carry the open offer")
	}
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m2", Text: "Done"})
	if got := handler.next(t); got.Answering == nil || got.Answering.Text != "⏰ Call Ana" {
		t.Errorf("after a command, the answer carries %+v", got.Answering)
	}
	// Answered, it is no longer what a fresh message answers, but a reply
	// to its message still is.
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m3", Text: "thanks"})
	if got := handler.next(t); got.Answering != nil {
		t.Errorf("an answered offer was answered again: %+v", got.Answering)
	}
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m4", ReplyTo: ref, Text: "Done"})
	if got := handler.next(t); got.Answering == nil {
		t.Error("a reply to an answered offer's message does not carry it")
	}
}

func TestAWaitingQuestionIsAnsweredAheadOfALaterMessage(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	task := f.waitingTask(t)
	f.hub.Send(ctx, f.chat, Post{Kind: KindNeedsYou, Text: "Send it to Ana now?", Replies: []string{"Yes", "No"}, TaskID: task.ID})
	f.hub.Send(ctx, f.chat, Post{Kind: KindUpdate, Text: "⏰ Call Ana", Replies: []string{"Done"}})
	handler := f.run(t)

	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m1", Text: "yes"})
	got := handler.next(t)
	if got.Answering == nil || got.Answering.Text != "Send it to Ana now?" || got.Answering.TaskID != task.ID ||
		strings.Join(got.Context, "\n") != "Suggested replies: Yes · No" {
		t.Errorf("a yes answers %+v (%q), want the question", got.Answering, got.Context)
	}
	// Answered, the question gives way to the reminder posted after it.
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m2", Text: "Done"})
	if got := handler.next(t); got.Answering == nil || got.Answering.Text != "⏰ Call Ana" {
		t.Errorf("after the question, a message answers %+v", got.Answering)
	}
}

func TestAQuestionWithoutRepliesIsStillTheOneAnswered(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	task := f.waitingTask(t)
	f.hub.Send(ctx, f.chat, Post{Kind: KindUpdate, Text: "⏰ Call Ana", Replies: []string{"Done"}})
	f.hub.Send(ctx, f.chat, Post{Kind: KindNeedsYou, Text: "Which file?", TaskID: task.ID})
	if out := f.channel.Sent()[1]; len(out.Replies) != 0 || strings.Contains(out.Text, "Reply:") {
		t.Errorf("a question without replies was sent as %+v", out)
	}
	handler := f.run(t)

	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m1", Text: "the second one"})
	if got := handler.next(t); got.Answering == nil || got.Answering.Text != "Which file?" || got.Context != nil {
		t.Errorf("the answer answers %+v (%q), want the question and no context lines", got.Answering, got.Context)
	}
}

func TestAQuestionNoLongerWaitedOnIsAnsweredByNothing(t *testing.T) {
	f := newHubFixture(t)
	task := f.task(t)
	f.hub.Send(context.Background(), f.chat, Post{Kind: KindNeedsYou, Text: "Send it to Ana now?", Replies: []string{"Yes", "No"}, TaskID: task.ID})
	handler := f.run(t)

	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m1", Text: "yes"})
	if got := handler.next(t); got.Answering != nil {
		t.Errorf("a question whose task went on is answered: %+v", got.Answering)
	}
}

// A channel that names only the message an event is about (a reaction in
// a topic) leaves the chat to the hub, which takes the message's own.
func TestAnEventWithoutAChatIsPlacedWhereItsMessageWasPosted(t *testing.T) {
	f := newHubFixture(t)
	task := f.waitingTask(t)
	villa, err := f.core.EnsureChat("telegram", "chat:7:3", "villa")
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := f.hub.Send(context.Background(), villa, Post{Kind: KindNeedsYou, Text: "Send it to Ana now?", Replies: []string{"Yes", "No"}, TaskID: task.ID})
	handler := f.run(t)

	f.channel.Emit(Event{Kind: EventMessage, Ref: ref, ReplyTo: ref, Text: "yes"})
	got := handler.next(t)
	if got.Chat.ID != villa.ID || got.Answering == nil || got.Answering.Text != "Send it to Ana now?" {
		t.Errorf("the event is in %+v answering %+v, want the question's chat and the question", got.Chat, got.Answering)
	}
	// About a message Claw never posted, it goes nowhere.
	f.channel.Emit(Event{Kind: EventFeedback, Ref: "someone-else"})
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m2", Text: "hello"})
	if got := handler.next(t); got.Kind != EventMessage || got.Text != "hello" {
		t.Errorf("an event about an unknown message reached the kernel: %+v", got.Event)
	}
}

// Only the adapter says what is a command: text that looks like one is
// the owner's words, and takes nothing.
func TestTheHubTakesNoTextForACommand(t *testing.T) {
	f := newHubFixture(t)
	undo := []store.ToolCall{{Tool: "reminders.cancel", Args: json.RawMessage(`{"id":4}`)}}
	ref, _ := f.hub.Send(context.Background(), f.chat, Post{Kind: KindResult, Text: "Reminder set.", Reverse: undo})
	handler := f.run(t)

	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m1", ReplyTo: ref, Text: "/undo"})
	if got := handler.next(t); got.Command != "" || got.Answering == nil || len(got.Answering.Reverse) != 0 {
		t.Errorf("text alone was taken for a command: %+v, %+v", got.Event, got.Answering)
	}
}

func TestUndoTakesTheReverseCallsOnce(t *testing.T) {
	f := newHubFixture(t)
	task := f.task(t)
	undo := []store.ToolCall{{Tool: "reminders.cancel", Args: json.RawMessage(`{"id":4}`)}}
	ref, _ := f.hub.Send(context.Background(), f.chat, Post{Kind: KindResult, Text: "Reminder set.", Reverse: undo, TaskID: task.ID})
	handler := f.run(t)

	f.channel.Emit(Event{Kind: EventAction, Chat: "chat:7", Ref: ref, ActionID: f.channel.Sent()[0].Replies[0].ID})
	got := handler.next(t)
	if got.Command != "undo" || got.Answering == nil || len(got.Answering.Reverse) != 1 || got.Answering.TaskID != task.ID {
		t.Errorf("the press of Undo carries %+v", got.Answering)
	}
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m2", ReplyTo: ref, Text: "/undo", Command: "undo"})
	if got := handler.next(t); got.Answering == nil || len(got.Answering.Reverse) != 0 {
		t.Errorf("a second /undo carries %+v", got.Answering)
	}
}

func TestHandleAsTaskTakesTheRequestAndWhatTheAnswerChanged(t *testing.T) {
	f := newHubFixture(t)
	undo := []store.ToolCall{{Tool: "reminders.cancel", Args: json.RawMessage(`{"id":4}`)}}
	ref, _ := f.hub.Send(context.Background(), f.chat, Post{Kind: KindResult, Text: "Reminder set.", Reverse: undo, Request: "check the portal on friday"})
	handler := f.run(t)

	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m1", ReplyTo: ref, Text: "/task", Command: "task"})
	got := handler.next(t)
	if got.Answering == nil || got.Answering.Request != "check the portal on friday" || len(got.Answering.Reverse) != 1 {
		t.Errorf("/task carries %+v", got.Answering)
	}
	// Under a message that answered nothing, /task takes nothing.
	other, _ := f.hub.Send(context.Background(), f.chat, Post{Kind: KindResult, Text: "Saved.", Reverse: undo})
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m2", ReplyTo: other, Text: "/task", Command: "task"})
	if got := handler.next(t); got.Answering == nil || got.Answering.Request != "" || len(got.Answering.Reverse) != 0 {
		t.Errorf("/task under a result carries %+v", got.Answering)
	}
	if offer, _ := f.core.OfferAt(f.chat.ID, string(other)); len(offer.Reverse) != 1 {
		t.Error("/task under a result took what its Undo acts on")
	}
}

// A secret meant for the owner is filled in only as the message leaves for
// the channel, and only when the post names it: what is kept and what the
// agent can read keep the placeholder.
func TestSecretsForTheOwnerAreFilledOnlyOnTheWayOut(t *testing.T) {
	f := newHubFixture(t)
	f.hub.fill = func(text string, approved []string) string {
		if len(approved) != 1 || approved[0] != "link" {
			return text
		}
		return strings.ReplaceAll(text, "${secret:link}", "http://box.example/view")
	}
	ctx := context.Background()
	if _, err := f.hub.Send(ctx, f.chat, Post{Kind: KindNeedsYou, Text: "Sign in at ${secret:link}", Fill: []string{"link"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.hub.Send(ctx, f.chat, Post{Kind: KindNeedsYou, Text: "Unchecked ${secret:link}"}); err != nil {
		t.Fatal(err)
	}
	// Long enough to be cut, with the placeholder past the cut: the file
	// the rest spills into is in the workspace, so it keeps the placeholder.
	long := strings.Repeat("word ", 1000) + "${secret:link}"
	if _, err := f.hub.Send(ctx, f.chat, Post{Kind: KindResult, Text: long, Fill: []string{"link"}}); err != nil {
		t.Fatal(err)
	}
	sent := f.channel.Sent()
	if len(sent) != 3 || sent[0].Text != "Sign in at http://box.example/view" || sent[1].Text != "Unchecked ${secret:link}" {
		t.Fatalf("sent = %+v", sent)
	}
	if len(sent[2].Files) != 1 {
		t.Fatalf("the long text was not attached: %+v", sent[2])
	}
	spilled, err := os.ReadFile(sent[2].Files[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(spilled), "http://box.example/view") || !strings.Contains(string(spilled), "${secret:link}") {
		t.Errorf("the spilled file holds the value:\n%s", spilled)
	}
}

// The first update of a task often follows its first status within
// milliseconds. Until the channel has answered with the first message's
// ref, a second update must wait for it and edit that message, not post
// the status a second time.
func TestAQuickSecondUpdateEditsTheFirstMessage(t *testing.T) {
	f := newHubFixture(t)
	task := f.task(t)
	ctx := context.Background()
	gate := make(chan struct{})
	f.channel.SendGate = gate

	f.hub.Status(ctx, f.chat, task.ID, "On it: draw the plan\nStarting…", true)
	time.Sleep(50 * time.Millisecond) // the first message is on its way
	f.hub.Status(ctx, f.chat, task.ID, "On it: draw the plan\nWorking · step 1", true)
	time.Sleep(50 * time.Millisecond)
	close(gate)

	// Both updates have reached the channel, one way or another.
	waitFor(t, func() bool { return len(f.channel.Sent())+len(f.channel.Edits()) >= 2 })
	if sent := f.channel.Sent(); len(sent) != 1 {
		t.Fatalf("the status was posted %d times, want once and then edited", len(sent))
	}
	if edits := f.channel.Edits(); !strings.HasSuffix(edits[len(edits)-1].Out.Text, "step 1") {
		t.Errorf("the message was not edited to the latest text: %+v", edits)
	}
}

// A message's offer is written down once the channel has said where the
// message went, so a reply can come in just before it. A reply that finds
// no offer looks once more a quarter second later.
func TestAReplyThatComesJustBeforeItsOfferIsWrittenStillFindsIt(t *testing.T) {
	f := newHubFixture(t)
	handler := f.run(t)

	go func() {
		time.Sleep(offerSettle / 3)
		if err := f.core.PutOffer(store.Offer{ID: "late", ChatID: f.chat.ID, Ref: "sent-1", Text: "⏰ Call Ana",
			Replies: []store.Reply{{Label: "Done", Text: "Done"}}, Created: time.Now()}); err != nil {
			t.Error(err)
		}
	}()
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m1", ReplyTo: "sent-1", Text: "Done"})
	if got := handler.next(t); got.Answering == nil || got.Answering.Text != "⏰ Call Ana" || strings.Join(got.Context, "\n") != "Suggested replies: Done" {
		t.Errorf("the reply answers %+v (%q), want the offer written just after it came", got.Answering, got.Context)
	}
}

// A press can come just before the offer of its message is written down,
// as a typed reply can: it looks once more a quarter second later.
func TestAPressThatComesJustBeforeItsOfferIsWrittenStillWorks(t *testing.T) {
	f := newHubFixture(t)
	handler := f.run(t)

	go func() {
		time.Sleep(offerSettle / 3)
		if err := f.core.PutOffer(store.Offer{ID: "early", ChatID: f.chat.ID, Ref: "sent-2", Text: "⏰ Call Ana",
			Replies: []store.Reply{{Label: "Done", Text: "Done"}}, Created: time.Now()}); err != nil {
			t.Error(err)
		}
	}()
	f.channel.Emit(Event{Kind: EventAction, Chat: "chat:7", Ref: "sent-2", ActionID: "early.0"})
	if got := handler.next(t); got.Text != "Done" || got.ReplyTo != "sent-2" || got.Answering == nil {
		t.Errorf("the press became %+v (answering %+v), want the reply Done to sent-2", got.Event, got.Answering)
	}
	if sent := f.channel.Sent(); len(sent) != 0 {
		t.Errorf("the press was answered as unknown: %+v", sent)
	}
}

func TestTheOwnersWordsPickAnOfferedReplyOnlyWhenTheyAreIt(t *testing.T) {
	replies := []string{"All", "1", "2", "None"}
	for words, want := range map[string]int{"2": 2, " all ": 0, "NONE": 3, "yes": -1, "2 and 1": -1, "": -1} {
		if got, ok := Picked(replies, words); got != want || ok != (want >= 0) {
			t.Errorf("Picked(%q) = %d, %v, want %d", words, got, ok, want)
		}
	}
}

func TestSeveralOfferedNumbersArePickedOnlyWhenTheWordsAreNothingButThem(t *testing.T) {
	replies := []string{"All", "1", "2", "3", "None"}
	for words, want := range map[string][]int{
		"1 and 3": {1, 3}, "1, 3": {1, 3}, "1 3": {1, 3}, "3,1": {1, 3}, "1 & 3": {1, 3}, "1+3": {1, 3},
		"1, 2, and 3": {1, 2, 3}, "2 AND 3": {2, 3}, "2": {2},
		"10": nil, "1 and 10": nil, "10 euros": nil, "yes 1": nil, "1 but not today": nil, "1 1": nil, "3, 1, 3": nil,
		"": nil, ",": nil, "and": nil, "1,": nil, "and 1": nil, "1,,3": nil, "1 and and 3": nil, "01": nil,
		"1 und 3": nil, "1 y 3": nil, "1. 3": nil, "All and 1": nil, "1 and None": nil, "1and3": nil,
	} {
		got, ok := PickedSeveral(replies, words)
		if ok != (want != nil) || !slices.Equal(got, want) {
			t.Errorf("PickedSeveral(%q) = %v, %v, want %v", words, got, ok, want)
		}
	}
}
