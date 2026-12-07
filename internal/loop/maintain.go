package loop

import (
	"context"
	"os"
	"strings"
	"time"

	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// compactAbove is the size of a chat summary, in characters, above which
// it is worth rewriting more compactly.
const compactAbove = 2400

// CompactChats rewrites the summaries of chats that have gone idle.
//
// A chat is compacted once it has been idle for longer than the prompt
// cache lives: by then its cached context is cold anyway, so the next task
// would pay to read the summary again whether it changed or not.
func (e *Engine) CompactChats(ctx context.Context, idleFor time.Duration) {
	chats, err := e.Core.Chats()
	if err != nil {
		e.Logger.Error("could not list chats for compaction", "error", err)
		return
	}
	now := e.Now()
	for _, chat := range chats {
		if ctx.Err() != nil {
			return
		}
		idle := !chat.LastActive.IsZero() && now.Sub(chat.LastActive) > idleFor
		changed := chat.CompactedAt.Before(chat.LastActive)
		if !idle || !changed || len(chat.Summary) < compactAbove || e.busy(chat.ID) {
			continue
		}
		e.compactChat(ctx, chat)
	}
}

// busy reports whether a task of the chat is running or queued. Its
// context starts from the summary, which therefore must not change now.
func (e *Engine) busy(chatID int64) bool {
	active, err := e.Core.TasksWithStatus(store.TaskRunning, store.TaskWaiting, store.TaskQueued)
	if err != nil {
		return true
	}
	for _, task := range active {
		if task.ChatID == chatID {
			return true
		}
	}
	return false
}

func (e *Engine) compactChat(ctx context.Context, chat store.Chat) {
	ctx = guard.WithOrigin(ctx, guard.Origin{ChatID: chat.ID, Chat: chat.Name})
	// The same role as every other helper around tasks, with that role's
	// effort from config.yaml.
	// Read at each use, like every helper's instructions, so an edit to the
	// file counts at once.
	instructions, err := os.ReadFile(e.Layout.Prompt("compact"))
	if err != nil {
		e.Logger.Warn("could not read the instructions for compacting a chat", "chat", chat.Name, "error", err)
		return
	}
	result, err := e.Model.Complete(ctx, e.Config().Assist.Role, provider.Request{
		System:   []provider.SystemBlock{{Text: string(instructions)}},
		Messages: []provider.Message{provider.UserText(chat.Summary)},
	})
	if err != nil {
		e.Logger.Warn("could not compact a chat summary", "chat", chat.Name, "error", err)
		return
	}
	e.Spent(ctx, store.PurposeSummary, e.Config().Assist.Role, result)

	rewritten := strings.TrimSpace(result.Text())
	// A rewrite that is empty or longer than the original is not a
	// compaction; keep what was there.
	if result.Stop != provider.StopEnd || rewritten == "" || len(rewritten) >= len(chat.Summary) {
		rewritten = chat.Summary
	}
	// A task that finished meanwhile appended a line the rewrite does not
	// have; the summary is then left as it is, for the next round.
	compacted, err := e.Core.CompactChatSummary(chat.ID, chat.Summary, rewritten, e.Now())
	if err != nil {
		e.Logger.Error("could not store a compacted summary", "chat", chat.Name, "error", err)
		return
	}
	if !compacted {
		return
	}
	e.Logger.Info("chat summary compacted", "chat", chat.Name, "from", len(chat.Summary), "to", len(rewritten))
}
