// Commands: what the owner gives in chat, as their channel writes a
// command, or runs as `claw <command>` on the host. The kernel knows a
// command only by its name; the adapter reads and writes its syntax. They
// are transport controls, not behaviour: no model is involved. The kernel
// answers the few that are about itself and routes every other one to the
// module that declares it (contract.Commander).

package kernel

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"blockclaw/internal/abilities"
	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	"blockclaw/internal/store"
)

// chatCommand is one chat command: what a menu says of it, and how it is
// answered.
type chatCommand struct {
	help string
	run  func(k *Kernel, ctx context.Context, incoming chat.Incoming, argument string)
}

// kernelChatCommands are the chat commands the kernel answers itself.
// undo and task are Claw's own suggested replies (chat.UndoReply,
// chat.TaskReply).
var kernelChatCommands = map[string]chatCommand{
	"stop": {help: "stop the task at work in this chat", run: func(k *Kernel, ctx context.Context, incoming chat.Incoming, _ string) {
		k.reply(ctx, incoming, k.stopCommand(ctx, incoming))
	}},
	"status": {help: "what Claw is doing", run: func(k *Kernel, ctx context.Context, incoming chat.Incoming, _ string) {
		k.reply(ctx, incoming, k.StatusText())
	}},
	"budget": {help: "this month's spending", run: func(k *Kernel, ctx context.Context, incoming chat.Incoming, _ string) {
		report, err := k.budget.Report()
		if err != nil {
			report = "The budget could not be read: " + err.Error()
		}
		k.reply(ctx, incoming, report)
	}},
	"abilities": {help: "the abilities and how they are", run: func(k *Kernel, ctx context.Context, incoming chat.Incoming, _ string) {
		k.reply(ctx, incoming, k.abilities.ListText())
	}},
	chat.UndoCommand: {help: "take back what the message you reply to changed", run: func(k *Kernel, ctx context.Context, incoming chat.Incoming, _ string) {
		k.undoCommand(ctx, incoming)
	}},
	chat.TaskCommand: {help: "hand what the message you reply to answered to a full task", run: func(k *Kernel, ctx context.Context, incoming chat.Incoming, _ string) {
		k.taskCommand(ctx, incoming)
	}},
}

// kernelControlCommands are the command-line commands the kernel answers
// itself; abilities.* are handled by the ability system.
var kernelControlCommands = []string{"status", "health"}

// moduleCommands returns the commands of the modules in use, by name.
func (k *Kernel) moduleCommands() map[string]contract.Command {
	commands := map[string]contract.Command{}
	for _, commander := range implementing[contract.Commander](k) {
		for _, command := range commander.Commands() {
			commands[command.Name] = command
		}
	}
	return commands
}

// chatCommands is the one table every chat command is routed from: the
// kernel's own, and each chat command of the modules in use.
func (k *Kernel) chatCommands() map[string]chatCommand {
	table := map[string]chatCommand{}
	for name, command := range kernelChatCommands {
		table[name] = command
	}
	for name, command := range k.moduleCommands() {
		if command.Chat {
			table[name] = chatCommand{help: command.Help, run: moduleChatCommand(command)}
		}
	}
	return table
}

// moduleChatCommand answers a module's chat command with what it returns.
func moduleChatCommand(command contract.Command) func(k *Kernel, ctx context.Context, incoming chat.Incoming, argument string) {
	return func(k *Kernel, ctx context.Context, incoming chat.Incoming, argument string) {
		answer, err := command.Run(ctx, contract.CommandRequest{Argument: argument, Chat: incoming.Chat.Name, Task: k.taskAbout(incoming),
			ReplyTo:     string(incoming.ReplyTo),
			CommandText: func(command string) string { return k.hub.CommandText(incoming.Channel, command) }})
		if err != nil {
			answer = strings.TrimSpace(answer + "\n" + "That did not work: " + err.Error())
		}
		k.reply(ctx, incoming, answer)
	}
}

// commandMenu is the chat commands as a channel's menu shows them, by
// name.
func (k *Kernel) commandMenu() []chat.CommandInfo {
	table := k.chatCommands()
	menu := make([]chat.CommandInfo, 0, len(table))
	for name, command := range table {
		menu = append(menu, chat.CommandInfo{Name: name, Help: command.help})
	}
	slices.SortFunc(menu, func(a, b chat.CommandInfo) int { return strings.Compare(a.Name, b.Name) })
	return menu
}

// showCommands hands the chat layer the command menu when it differs from
// the one it has: at start, and when a module is switched on or off.
func (k *Kernel) showCommands(ctx context.Context) {
	k.menuMu.Lock()
	defer k.menuMu.Unlock()
	menu := k.commandMenu()
	if slices.Equal(menu, k.menu) {
		return
	}
	k.hub.SetCommands(ctx, menu)
	k.menu = menu
}

// handleCommand answers a message the channel took for a command, and
// reports whether it was one: a name nobody registered is an ordinary
// message. A command of a module that is switched off gets told so.
func (k *Kernel) handleCommand(ctx context.Context, incoming chat.Incoming) bool {
	if command, ok := k.chatCommands()[incoming.Command]; ok {
		command.run(k, ctx, incoming, incoming.Argument)
		return true
	}
	if off := k.switchedOff(k.hub.CommandText(incoming.Channel, incoming.Command), incoming.Command); off != "" {
		k.reply(ctx, incoming, off)
		return true
	}
	return false
}

// switchedOff says that a command belongs to a module switched off in
// config.yaml, from the names its entry in the module table lists; "" for
// any other name. written is the command as the owner gave it.
func (k *Kernel) switchedOff(written, name string) string {
	for _, declared := range moduleTable {
		if slices.Contains(declared.Commands, name) && !k.config.Enabled(declared.Name) {
			return fmt.Sprintf("%s belongs to %s, which is switched off in %s (features).", written, declared.Name, k.layout.ConfigFile())
		}
	}
	return ""
}

// checkCommands refuses two commands of the same name: which one answered
// would depend on the order of a map.
func (k *Kernel) checkCommands() error {
	taken := map[string]string{}
	for name := range kernelChatCommands {
		taken[name] = "the kernel"
	}
	for _, name := range kernelControlCommands {
		taken[name] = "the kernel"
	}
	declared := map[string][]string{}
	for _, module := range moduleTable {
		declared[module.Name] = module.Commands
	}
	for _, m := range k.modules {
		commander, ok := m.builtin.(contract.Commander)
		if !ok {
			continue
		}
		for _, command := range commander.Commands() {
			if owner, exists := taken[command.Name]; exists {
				return fmt.Errorf("the %s module's command %q is already %s's", m.name, command.Name, owner)
			}
			if !slices.Contains(declared[m.name], command.Name) {
				return fmt.Errorf("the %s module's command %q is not listed in its entry in the module table (contract.Module.Commands)", m.name, command.Name)
			}
			if strings.HasPrefix(command.Name, "abilities.") {
				return fmt.Errorf("the %s module's command %q is in the ability system's name space", m.name, command.Name)
			}
			taken[command.Name] = "the " + m.name + " module"
		}
	}
	return nil
}

// taskAbout is the task a chat command is about: the one whose message the
// owner replied to, else the chat's most recent finished one.
func (k *Kernel) taskAbout(incoming chat.Incoming) contract.TaskInfo {
	var taskID int64
	if incoming.ReplyTo != "" {
		taskID, _, _ = k.core.TaskForRef(incoming.Channel, string(incoming.ReplyTo))
	}
	if taskID == 0 {
		if last, err := k.core.LastFinishedTask(incoming.Chat.ID); err == nil {
			taskID = last.ID
		}
	}
	task, err := k.core.Task(taskID)
	if taskID == 0 || err != nil {
		return contract.TaskInfo{}
	}
	return contract.TaskInfo{ID: task.ID, Goal: task.Goal, Name: k.engine.TaskName(task)}
}

// stopCommand stops the task whose message was replied to, or else every
// task of the chat.
func (k *Kernel) stopCommand(ctx context.Context, incoming chat.Incoming) string {
	if incoming.ReplyTo != "" {
		if taskID, _, err := k.core.TaskForRef(incoming.Channel, string(incoming.ReplyTo)); err == nil {
			if k.engine.Stop(ctx, taskID) {
				return fmt.Sprintf("Stopping %s and its workers.", k.engine.TaskNameOf(taskID))
			}
			return fmt.Sprintf("%s is not running.", k.engine.TaskNameOf(taskID))
		}
	}
	switch stopped := k.engine.StopChat(ctx, incoming.Chat.ID); stopped {
	case 0:
		return "Nothing is running in this chat."
	case 1:
		return "Stopping the task in this chat."
	default:
		return fmt.Sprintf("Stopping %d tasks in this chat.", stopped)
	}
}

// StatusText is the answer to /status and `claw status`: the tasks, as
// the engine renders them, every box, as the ability system renders it,
// and a last line that counts both.
func (k *Kernel) StatusText() string {
	parts := []string{k.engine.StatusText()}
	if boxes := k.abilities.StatusText(); boxes != "" {
		parts = append(parts, boxes)
	}
	return strings.Join(append(parts, k.statusCount()), "\n\n")
}

// statusCount is the status in one line, such as
// "1 running · 1 queued · 4 of 6 boxes ready · 1 degraded".
func (k *Kernel) statusCount() string {
	tasks := map[store.TaskStatus]int{}
	for _, view := range k.engine.Snapshot() {
		tasks[view.Status]++
	}
	running := 0
	for status, count := range tasks {
		if status != store.TaskQueued && status != store.TaskWaiting {
			running += count
		}
	}
	parts := []string{fmt.Sprintf("%d running", running)}
	add := func(count int, what string) {
		if count > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", count, what))
		}
	}
	add(tasks[store.TaskWaiting], "waiting for you")
	add(tasks[store.TaskQueued], "queued")
	boxes, remote := map[string]int{}, 0
	total := 0
	for _, box := range k.abilities.BoxStates() {
		if box.Remote {
			remote++
			continue
		}
		total++
		boxes[box.State]++
	}
	parts = append(parts, fmt.Sprintf("%d of %d boxes ready", boxes[abilities.BoxReady], total))
	add(boxes[abilities.BoxBuilding], abilities.BoxBuilding)
	add(boxes[abilities.BoxDegraded], abilities.BoxDegraded)
	add(boxes[abilities.BoxNotReady], abilities.BoxNotReady)
	if remote == 1 {
		add(remote, "remote server degraded")
	} else {
		add(remote, "remote servers degraded")
	}
	return strings.Join(parts, " · ")
}
