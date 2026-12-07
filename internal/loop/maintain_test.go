package loop

import (
	"context"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/config"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

func TestIdleChatsAreCompactedOnce(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	f.engine.Now = func() time.Time { return now }
	long := strings.Repeat("- 2026-11-20: drew another part of the ground floor plan.\n", 60)

	idle, _ := f.core.EnsureChat("telegram", "idle", "idle")
	f.core.AppendChatSummary(idle.ID, long)
	f.core.TouchChat(idle.ID, now.Add(-2*time.Hour))

	recent, _ := f.core.EnsureChat("telegram", "recent", "recent")
	f.core.AppendChatSummary(recent.ID, long)
	f.core.TouchChat(recent.ID, now.Add(-10*time.Minute))

	short, _ := f.core.EnsureChat("telegram", "short", "short")
	f.core.AppendChatSummary(short.ID, "- 2026-11-20: one line.")
	f.core.TouchChat(short.ID, now.Add(-2*time.Hour))

	busy, _ := f.core.EnsureChat("telegram", "busy", "busy")
	f.core.AppendChatSummary(busy.ID, long)
	f.core.TouchChat(busy.ID, now.Add(-2*time.Hour))
	f.core.CreateTask(store.Task{ChatID: busy.ID, Kind: store.KindChat, Goal: "g", Role: config.RoleDefault, Status: store.TaskQueued})

	f.model.answer = func(call modelCall) (provider.Response, error) {
		if len(call.request.Tools) != 0 || call.request.System[0].Text != "Shorten the summary." {
			t.Errorf("compaction request = %+v", call.request)
		}
		return say("- 2026-11-20: drew the ground floor plan in sixty sittings.")
	}
	f.engine.CompactChats(context.Background(), time.Hour)

	if got, _ := f.core.Chat(idle.ID); got.Summary != "- 2026-11-20: drew the ground floor plan in sixty sittings." || !got.CompactedAt.Equal(now) {
		t.Errorf("idle chat = %+v", got)
	}
	for _, untouched := range []store.Chat{recent, short, busy} {
		if got, _ := f.core.Chat(untouched.ID); !got.CompactedAt.IsZero() {
			t.Errorf("chat %s was compacted", got.Name)
		}
	}
	if len(f.model.calls()) != 1 {
		t.Fatalf("%d model calls, want one", len(f.model.calls()))
	}

	// Nothing happened in the chat since: it is not compacted again.
	f.engine.CompactChats(context.Background(), time.Hour)
	if len(f.model.calls()) != 1 {
		t.Error("an unchanged chat was compacted twice")
	}
}

func TestABadRewriteKeepsTheSummary(t *testing.T) {
	f := newFixture(t)
	long := strings.Repeat("- 2026-11-20: a line of history.\n", 100)
	chat, _ := f.core.EnsureChat("telegram", "idle", "idle")
	f.core.AppendChatSummary(chat.ID, long)
	f.core.TouchChat(chat.ID, time.Now().Add(-2*time.Hour))

	f.model.answer = func(modelCall) (provider.Response, error) { return say(long + long) }
	f.engine.CompactChats(context.Background(), time.Hour)
	if got, _ := f.core.Chat(chat.ID); got.Summary != strings.TrimSpace(long) && got.Summary != long {
		t.Error("a rewrite longer than the original replaced the summary")
	}
}
