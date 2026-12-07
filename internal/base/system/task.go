package system

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"blockclaw/internal/contract"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// One task, read back: what the owner asked, its result, its conversation
// and where its work folder is now. A long task is read in parts, by lines,
// as the files tool reads a long file.

// taskLines is how many lines one read returns when the call does not say,
// as the files tool's read.
const taskLines = 400

// outsideMark heads each result a tool returned in the conversation: what
// the task's tools read stays content read from outside.
const outsideMark = "(Content read from outside)"

func (s *System) task(args arguments) (contract.Result, error) {
	if args.Task <= 0 {
		return contract.ErrorResult("task needs the task's number, such as 41; tasks lists them"), nil
	}
	task, err := s.Core.Task(args.Task)
	if errors.Is(err, store.ErrNotFound) {
		return contract.ErrorResult(fmt.Sprintf("there is no task %d; tasks lists them", args.Task)), nil
	}
	if err != nil {
		return contract.Result{}, err
	}
	text, err := s.taskText(task)
	if err != nil {
		return contract.Result{}, err
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	offset, limit := max(args.Offset, 1), args.Limit
	if limit < 1 {
		limit = taskLines
	}
	if offset > len(lines) {
		return contract.ErrorResult(fmt.Sprintf("task %d reads as only %d lines", task.ID, len(lines))), nil
	}
	end := min(offset-1+limit, len(lines))
	head := fmt.Sprintf("Task %d (lines %d-%d of %d)", task.ID, offset, end, len(lines))
	if end < len(lines) {
		head += fmt.Sprintf("; read on with offset %d", end+1)
	}
	return contract.TextResult(head + "\n" + strings.Join(lines[offset-1:end], "\n")), nil
}

// taskText writes a task out whole.
func (s *System) taskText(task store.Task) (string, error) {
	var out strings.Builder
	chat := ""
	if found, err := s.Core.Chat(task.ChatID); err == nil {
		chat = found.Name
	}
	fmt.Fprintf(&out, "# Task %d\n%s, in the chat %s, created %s.", task.ID, task.Status, chat, task.Created.Format("Mon 2 Jan 2006 15:04"))
	if task.Label != "" {
		fmt.Fprintf(&out, " A run of %s %s.", task.Module, task.Label)
	}
	if task.Continues != 0 {
		fmt.Fprintf(&out, " It continues task %d.", task.Continues)
	}
	out.WriteString("\n" + s.folder(task.ID) + "\n")

	intent, err := s.Core.Intent(task.ID)
	if err != nil {
		return "", err
	}
	out.WriteString("\n# The owner's request\n")
	if len(intent) == 0 {
		out.WriteString("No words of the owner's.\n")
	}
	for _, line := range intent {
		out.WriteString("- " + strings.ReplaceAll(strings.TrimSpace(line), "\n", "\n  ") + "\n")
	}
	out.WriteString("\n# What it started with\n" + strings.TrimSpace(task.Goal) + "\n")

	out.WriteString("\n# The result\n")
	switch {
	case task.Result != "":
		out.WriteString(strings.TrimSpace(task.Result) + "\n")
	case task.Error != "":
		out.WriteString(strings.TrimSpace(task.Error) + "\n")
	default:
		fmt.Fprintf(&out, "None yet: the task is %s.\n", task.Status)
	}

	stored, err := s.Core.Messages(task.ID)
	if err != nil {
		return "", err
	}
	out.WriteString("\n# The conversation\n")
	// The first message is the task's opening: what it started with,
	// above, and the chat's context.
	if len(stored) <= 1 {
		out.WriteString("Nothing beyond what it started with.\n")
	}
	names := map[string]string{} // tool call id → tool name
	for i, raw := range stored {
		if i == 0 {
			continue
		}
		var message provider.Message
		if err := json.Unmarshal(raw, &message); err != nil {
			fmt.Fprintf(&out, "\n(A message that could not be read.)\n")
			continue
		}
		for _, block := range message.Blocks {
			out.WriteString(blockText(message.Role, block, names))
		}
	}
	return out.String(), nil
}

// blockText writes one part of a stored message for a reader.
func blockText(role provider.Role, block provider.Block, names map[string]string) string {
	switch block.Type {
	case provider.BlockText:
		if strings.TrimSpace(block.Text) == "" {
			return ""
		}
		who := "To the task"
		if role == provider.RoleAssistant {
			who = "The task wrote"
		}
		return "\n" + who + ":\n" + strings.TrimSpace(block.Text) + "\n"
	case provider.BlockToolUse:
		names[block.ToolID] = block.ToolName
		return fmt.Sprintf("\nCall %s %s\n", block.ToolName, strings.TrimSpace(string(block.Input)))
	case provider.BlockToolResult:
		what := "Result"
		if block.IsError {
			what = "Error"
		}
		var parts []string
		for _, inner := range block.Content {
			switch inner.Type {
			case provider.BlockText:
				parts = append(parts, strings.TrimSpace(inner.Text))
			case provider.BlockImage:
				parts = append(parts, "(an image)")
			}
		}
		return fmt.Sprintf("\n%s of %s %s\n%s\n", what, names[block.ToolID], outsideMark, strings.Join(parts, "\n"))
	case provider.BlockImage:
		return "\n(an image)\n"
	}
	return "" // the model's reasoning is its own
}

// folder says where a task's work folder is now: where the task left it,
// in the archive after retention moved it, or gone.
func (s *System) folder(taskID int64) string {
	if s.Layout.Home == "" {
		return ""
	}
	if _, err := os.Stat(s.Layout.TaskDir(taskID)); err == nil {
		return "Its work folder is " + s.Layout.TaskDir(taskID) + "."
	}
	archived := filepath.Join(s.Layout.ArchiveDir(), fmt.Sprint(taskID))
	if _, err := os.Stat(archived); err == nil {
		return "Its work folder was archived: it is " + archived + "."
	}
	return "Its work folder is no longer kept."
}
