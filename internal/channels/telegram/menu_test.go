package telegram

import (
	"context"
	"strings"
	"testing"

	"blockclaw/internal/chat"
)

func TestSetCommandsFillsTelegramsMenuByItsRules(t *testing.T) {
	r := newRig(t, nil)
	long := strings.Repeat("é", 300)
	err := r.adapter.SetCommands(context.Background(), []chat.CommandInfo{
		{Name: "status", Help: "what Claw is doing"},
		{Name: "issues.export", Help: "not a name Telegram shows"},
		{Name: "jobs", Help: long},
		{Name: "budget"},
	})
	if err != nil {
		t.Fatal(err)
	}
	checkMethods(t, r.bot, "setMyCommands")
	want := `[{"command":"status","description":"what Claw is doing"},` +
		`{"command":"jobs","description":"` + strings.Repeat("é", 255) + `…"},` +
		`{"command":"budget","description":"budget"}]`
	checkArgs(t, r.bot.callsTo("setMyCommands")[0], map[string]string{"commands": want})
}

func TestSetCommandsSaysWhyTelegramRefused(t *testing.T) {
	r := newRig(t, nil)
	r.bot.on("setMyCommands", func(int, apiCall) answer { return refuse(400, "Bad Request: BOT_COMMAND_INVALID") })
	err := r.adapter.SetCommands(context.Background(), []chat.CommandInfo{{Name: "status", Help: "what Claw is doing"}})
	if err == nil || !strings.Contains(err.Error(), "BOT_COMMAND_INVALID") {
		t.Errorf("SetCommands = %v, want Telegram's reason", err)
	}
}
