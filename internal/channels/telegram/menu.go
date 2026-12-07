package telegram

import (
	"context"
	"fmt"
	"regexp"
	"unicode/utf8"

	"blockclaw/internal/chat"
)

// The Bot API's rules for the command menu (setMyCommands).
const (
	maxCommands    = 100 // commands in one menu
	maxDescription = 256 // characters of a command's description
)

// commandName is what Telegram accepts as a command's name: lowercase
// letters, digits and underscores, 1 to 32 of them.
var commandName = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

var (
	_ chat.CommandMenu   = (*Adapter)(nil)
	_ chat.CommandWriter = (*Adapter)(nil)
)

// CommandText writes a command the Telegram way, "/name", as the owner
// types it and as command reads it.
func (a *Adapter) CommandText(name string) string { return "/" + name }

// SetCommands shows the commands in the menu Telegram opens from "/".
// They are set for the default scope, so the menu is there in every chat
// with the bot, the owner's group included. A command Telegram cannot
// show is left out of the menu, and still works when typed.
func (a *Adapter) SetCommands(ctx context.Context, commands []chat.CommandInfo) error {
	menu := make([]params, 0, len(commands))
	for _, command := range commands {
		if !commandName.MatchString(command.Name) {
			a.log.Info("telegram: a command is left out of the menu: Telegram allows only a-z, 0-9 and _ in a name", "command", command.Name)
			continue
		}
		if len(menu) == maxCommands {
			a.log.Info("telegram: the menu holds at most 100 commands; the rest are left out", "first_left_out", command.Name)
			break
		}
		description := command.Help
		if description == "" {
			description = command.Name
		}
		if utf8.RuneCountInString(description) > maxDescription {
			description = string([]rune(description)[:maxDescription-1]) + "…"
		}
		menu = append(menu, params{"command": command.Name, "description": description})
	}
	if err := a.call(ctx, "setMyCommands", params{"commands": menu}, nil); err != nil {
		return fmt.Errorf("telegram setMyCommands: %w", err)
	}
	return nil
}
