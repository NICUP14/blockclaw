package chat

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
)

// A channel whose Run returns is started again, with growing pauses; the
// kernel hears once when it keeps failing, and the health report says what
// is wrong until it has run long enough to count as recovered.
func TestAChannelThatStopsIsStartedAgain(t *testing.T) {
	f := newHubFixture(t)
	f.hub.restartMin, f.hub.restartMax, f.hub.restartReset = time.Millisecond, 4*time.Millisecond, 200*time.Millisecond
	var mu sync.Mutex
	var reported []string
	f.hub.failing = func(channel string, err error) {
		mu.Lock()
		defer mu.Unlock()
		reported = append(reported, channel+": "+err.Error())
	}
	f.channel.FailRun(errors.New("the token was rejected"))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.hub.Run(ctx, &recordingHandler{got: make(chan Incoming, 4)}) }()

	waitFor(t, func() bool { return f.channel.Runs() >= 5 })
	health, ok := f.hub.ChannelHealth("telegram")
	if !ok || health.Healthy() || health.Failures < 4 || !strings.Contains(health.String(), "the token was rejected") {
		t.Errorf("health of a failing channel = %+v (%s)", health, health)
	}
	mu.Lock()
	if len(reported) != 1 || reported[0] != "telegram: the token was rejected" {
		t.Errorf("reported = %v, want one report", reported)
	}
	mu.Unlock()

	// The token is fixed: the next start keeps running, and once it has
	// run long enough the failures are forgotten.
	f.channel.FailRun(nil)
	waitFor(t, func() bool { health, _ := f.hub.ChannelHealth("telegram"); return health.Running })
	waitFor(t, func() bool { health, _ := f.hub.ChannelHealth("telegram"); return health.Healthy() })
	if health, _ := f.hub.ChannelHealth("telegram"); health.String() != "running" {
		t.Errorf("health of a recovered channel = %s", health)
	}

	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Run returned %v", err)
	}
	if _, ok := f.hub.ChannelHealth("nonexistent"); ok {
		t.Error("ChannelHealth knows a channel the hub does not have")
	}
}

// An event is acknowledged once it has been handled, and not when Claw
// stops before handling it, so the adapter hands it over again later.
func TestEventsAreAcknowledgedOnceHandled(t *testing.T) {
	f := newHubFixture(t)
	handler := &recordingHandler{got: make(chan Incoming, 4)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.hub.Run(ctx, handler) }()

	handled := make(chan struct{}, 1)
	f.channel.Emit(Event{Kind: EventMessage, Chat: "chat:7", Ref: "m1", Text: "hi", Handled: func() { handled <- struct{}{} }})
	<-handler.got
	select {
	case <-handled:
	case <-time.After(5 * time.Second):
		t.Fatal("the event was handled but never acknowledged")
	}
	cancel()
	<-done
}

// Length is counted in the channel's own unit, after the secrets are
// filled in, and the cut never splits a character.
func TestALongMessageFitsInTheChannelsOwnUnit(t *testing.T) {
	f := newHubFixture(t)
	f.channel.Limits.MaxText = 100
	f.channel.Limits.TextUnits = utf16.RuneLen
	f.hub.fill = func(text string, _ []string) string {
		return strings.ReplaceAll(text, "${secret:link}", "http://"+strings.Repeat("x", 40)+".example/view")
	}
	ctx := context.Background()

	// 60 emoji are 60 characters but 120 units.
	emoji := strings.Repeat("😀", 60)
	if _, err := f.hub.Send(ctx, f.chat, Post{Kind: KindResult, Text: emoji}); err != nil {
		t.Fatal(err)
	}
	// 70 characters, which the filled link makes longer than 100.
	link := "See ${secret:link} " + strings.Repeat("a", 51)
	if _, err := f.hub.Send(ctx, f.chat, Post{Kind: KindResult, Text: link, Fill: []string{"link"}}); err != nil {
		t.Fatal(err)
	}
	for i, out := range f.channel.Sent() {
		if units := f.channel.Limits.Length(out.Text); units > 100 {
			t.Errorf("message %d is %d units long, over the limit of 100: %q", i, units, out.Text)
		}
		if strings.ContainsRune(out.Text, '�') {
			t.Errorf("message %d has a broken character: %q", i, out.Text)
		}
		if len(out.Files) != 1 {
			t.Errorf("message %d was cut but its full text is not attached: %+v", i, out)
		}
	}
}

// After a restart a task goes on editing its status message, and sends a
// new one only when that message cannot be edited any more.
func TestTheStatusMessageSurvivesARestart(t *testing.T) {
	f := newHubFixture(t)
	task := f.task(t)
	ctx := context.Background()
	f.hub.Status(ctx, f.chat, task.ID, "Working · step 1", true)
	waitFor(t, func() bool { saved, _ := f.core.Get(statusRefKey(task.ID)); return saved != "" })

	restarted := NewHub(HubOptions{Channels: []Channel{f.channel}, Core: f.core, Config: f.hub.config})
	restarted.Status(ctx, f.chat, task.ID, "Working · step 2", true)
	waitFor(t, func() bool { return len(f.channel.Edits()) == 1 })
	if sent := f.channel.Sent(); len(sent) != 1 {
		t.Errorf("the restarted kernel posted %d status messages, want it to edit the first", len(sent))
	}
	if edit := f.channel.Edits()[0]; edit.Ref != "telegram-msg-1" || edit.Out.Text != "Working · step 2" {
		t.Errorf("edit = %+v", edit)
	}

	// The message was deleted in the meantime: a new one replaces it.
	other := f.task(t)
	f.hub.Status(ctx, f.chat, other.ID, "Queued", true)
	waitFor(t, func() bool { saved, _ := f.core.Get(statusRefKey(other.ID)); return saved != "" })
	f.channel.FailEdit(errors.New("message to edit not found"))
	again := NewHub(HubOptions{Channels: []Channel{f.channel}, Core: f.core, Config: f.hub.config})
	again.EndStatus(ctx, f.chat, other.ID, "Done")
	if sent := f.channel.Sent(); len(sent) != 3 || sent[2].Text != "Done" {
		t.Errorf("sent = %+v, want a new message with the final status", sent)
	}
}
