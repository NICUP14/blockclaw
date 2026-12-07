package chat

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Fake is an in-memory Channel for tests. It records what the kernel
// sends and lets a test play the owner.
type Fake struct {
	ChannelName string
	Limits      Caps
	// EditEvery is what EditInterval reports.
	EditEvery time.Duration
	// FailSend makes every Send fail with this error.
	FailSend error
	// SendGate, when set, holds every Send until it is closed, as a slow
	// network would.
	SendGate chan struct{}
	// FailOpen makes every OpenChat fail with this error, as a
	// channel that cannot open chats would.
	FailOpen error

	mu     sync.Mutex
	sent   []Out
	edits  []FakeEdit
	next   int
	events chan Event
	opened []string
	menus  [][]CommandInfo
	gone   map[string]bool
	closed map[string]bool
	runs   int
	// failRun makes Run return this error at once; failEdit makes Edit
	// fail. Set them with FailRun and FailEdit.
	failRun, failEdit error
}

// FakeEdit is one recorded Edit.
type FakeEdit struct {
	Ref Ref
	Out Out
}

// NewFake returns a fake channel that can do everything. Wrapped in a
// type that embeds only Channel, it can do no more than send.
func NewFake(name string) *Fake {
	return &Fake{
		ChannelName: name,
		Limits:      Caps{Replies: true, MaxText: 4096, MaxSendFile: 50_000_000, MaxReceiveFile: 20_000_000},
		EditEvery:   3 * time.Second,
		events:      make(chan Event, 64),
	}
}

// Name implements Channel.
func (f *Fake) Name() string { return f.ChannelName }

// Caps implements Channel.
func (f *Fake) Caps() Caps { return f.Limits }

// Run implements Channel: it forwards events queued with Emit.
func (f *Fake) Run(ctx context.Context, in chan<- Event) error {
	f.mu.Lock()
	f.runs++
	failure := f.failRun
	f.mu.Unlock()
	if failure != nil {
		return failure
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event := <-f.events:
			event.Channel = f.ChannelName
			select {
			case in <- event:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

// Emit queues an event as if the owner had caused it.
func (f *Fake) Emit(event Event) { f.events <- event }

// Send implements Channel.
func (f *Fake) Send(_ context.Context, m Out) (Ref, error) {
	if f.SendGate != nil {
		<-f.SendGate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailSend != nil {
		return "", f.FailSend
	}
	if f.gone[m.Chat] {
		return "", fmt.Errorf("fake: %w", ErrChatGone)
	}
	if f.closed[m.Chat] {
		return "", fmt.Errorf("fake: %w", ErrChatClosed)
	}
	f.sent = append(f.sent, m)
	f.next++
	return Ref(fmt.Sprintf("%s-msg-%d", f.ChannelName, f.next)), nil
}

// EditInterval implements Editor.
func (f *Fake) EditInterval() time.Duration { return f.EditEvery }

// Edit implements Editor.
func (f *Fake) Edit(_ context.Context, r Ref, m Out) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failEdit != nil {
		return f.failEdit
	}
	f.edits = append(f.edits, FakeEdit{Ref: r, Out: m})
	return nil
}

// FailRun makes every later Run return err at once; nil lets it run.
func (f *Fake) FailRun(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failRun = err
}

// FailEdit makes every later Edit fail with err; nil lets it work.
func (f *Fake) FailEdit(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failEdit = err
}

// Runs counts the times Run was started.
func (f *Fake) Runs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs
}

// OpenChat implements ChatOpener. Each chat it opens has a chat id of
// its own, even when one of the same name was opened before.
func (f *Fake) OpenChat(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailOpen != nil {
		return "", f.FailOpen
	}
	times := 0
	for _, opened := range f.opened {
		if opened == name {
			times++
		}
	}
	f.opened = append(f.opened, name)
	if times == 0 {
		return "chat-" + name, nil
	}
	return fmt.Sprintf("chat-%s-%d", name, times+1), nil
}

// Delete makes a chat gone, as a chat the owner deleted: every later
// Send to it fails with ErrChatGone.
func (f *Fake) Delete(chat string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gone == nil {
		f.gone = map[string]bool{}
	}
	f.gone[chat] = true
}

// Close makes Claw unable to post in a chat, as a closed topic: every
// later Send to it fails with ErrChatClosed.
func (f *Fake) Close(chat string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed == nil {
		f.closed = map[string]bool{}
	}
	f.closed[chat] = true
}

// Sent returns everything sent so far.
func (f *Fake) Sent() []Out {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Out(nil), f.sent...)
}

// Edits returns every edit so far.
func (f *Fake) Edits() []FakeEdit {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FakeEdit(nil), f.edits...)
}

// CommandText implements CommandWriter: the fake writes a command as
// "/name", as the tests type one.
func (f *Fake) CommandText(name string) string { return "/" + name }

// SetCommands implements CommandMenu.
func (f *Fake) SetCommands(_ context.Context, commands []CommandInfo) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.menus = append(f.menus, append([]CommandInfo(nil), commands...))
	return nil
}

// Menus returns every command list the channel was given, oldest first.
func (f *Fake) Menus() [][]CommandInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]CommandInfo(nil), f.menus...)
}

// Opened returns the names of the chats that were opened.
func (f *Fake) Opened() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.opened...)
}
