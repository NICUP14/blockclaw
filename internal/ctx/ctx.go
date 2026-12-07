// Package ctx builds what a model is shown.
//
// The builder, not the provider, owns caching: it always lays a request
// out in the same order, so that the beginning stays byte-identical across
// tasks and can be served from the provider's cache.
//
//  1. Fixed prefix: the tools (the core tools, one per box that holds
//     abilities, one per built-in in use), the base prompt, in a main
//     task the skills of the modules in use (in a fixed order), and the
//     overview: the skills in no box and the secrets. It changes only
//     when something is installed or removed, or a module is switched on or
//     off. A task keeps the one it started with; a change reaches it as an
//     appended line, never as an edit.
//  2. Chat block: the chat's rolling summary and what the modules
//     want every task of the chat to know and that rarely changes, such
//     as the owner's profile. It changes when a task in the chat ends.
//  3. Volatile block: the date, what the modules recall for the request,
//     and what they say is coming up. It is written once, when a task
//     starts.
//  4. The turns of the task itself, which only ever grow.
//
// Nothing dynamic goes into the fixed prefix, and nothing already sent is
// ever edited: providers tie a model's reasoning to the exact conversation
// that produced it.
package ctx

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// RecallLimit is how many recalled items a task starts with, from each
// module.
const RecallLimit = 8

// Builder assembles requests.
type Builder struct {
	// PromptPath is the base system prompt, prompts/system.md.
	PromptPath string
	// Guidance returns the skills of the modules in use, each with the
	// module's actions, in a fixed order (contract.Guide): it follows the
	// base prompt in a main task's fixed prefix, and changes only when a
	// module is switched on or off. Workers do without. It may be nil.
	Guidance func() string
	// Overview returns what the prefix holds of the ability system
	// beside the tools: the skills in no box and the secrets.
	Overview func() string
	// Tools returns every tool the model is given, as they are now: the
	// core tools, then one per box and one per built-in.
	Tools func() []provider.ToolDef
	// The three below come from the modules (contract.Background,
	// contract.Recaller and contract.Contextual); each may be nil.

	// Background returns what every task of a chat should know and that
	// rarely changes, such as the owner's profile. It is cached.
	Background func(chat string) string
	// Recall returns what the modules bring up for a text, each module's
	// under its own heading, best first.
	Recall func(query string, limit int) []contract.Recalled
	// Fresh returns what every task should know that changes over time,
	// such as the coming reminders. It is written anew for each task.
	Fresh func(chat string) string
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Prefix is the fixed part of a request. A task takes one when it starts
// and keeps it, so its conversation never changes under it; a worker
// takes its own when it starts.
type Prefix struct {
	System []provider.SystemBlock
	Tools  []provider.ToolDef
}

// Prefix reads the tools, the base prompt, the modules' skills (not for a
// worker) and the overview as they are now.
func (b *Builder) Prefix(worker bool) (Prefix, error) {
	prompt, err := os.ReadFile(b.PromptPath)
	if err != nil {
		return Prefix{}, fmt.Errorf("reading the base prompt: %w", err)
	}
	text := strings.TrimSpace(string(prompt))
	if b.Guidance != nil && !worker {
		if guidance := strings.TrimSpace(b.Guidance()); guidance != "" {
			text += "\n\n" + guidance
		}
	}
	// The cache marker closes the fixed prefix: tools, prompt, skills and
	// overview are cached together. An empty block is never sent.
	system := []provider.SystemBlock{{Text: text, Cache: true}}
	if overview := strings.TrimSpace(b.Overview()); overview != "" {
		system[0].Cache = false
		system = append(system, provider.SystemBlock{Text: overview, Cache: true})
	}
	return Prefix{Tools: b.Tools(), System: system}, nil
}

// Hash identifies the exact content of a prefix. Two tasks with the same
// hash share a cache entry; a task whose stored hash differs from the
// current one knows its conversation was started under another prefix.
func (p Prefix) Hash() string {
	hash := sha256.New()
	for _, tool := range p.Tools {
		fmt.Fprintf(hash, "tool\x00%s\x00%s\x00%s\n", tool.Name, tool.Description, tool.Schema)
	}
	for _, block := range p.System {
		fmt.Fprintf(hash, "system\x00%s\n", block.Text)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// Opening describes the start of a context.
type Opening struct {
	Chat   store.Chat
	TaskID int64
	// Goal is the owner's message, what a module started the task with
	// (such as a job's prompt) or a worker's brief.
	Goal string
	// Module names the module that started the task, if one did, and
	// Label what the task is a run of, as the module named it.
	Module, Label string
	// Role is the model role the task runs on, so that a task on the fast
	// role knows to hand what needs real thought to a worker.
	Role string
	// Worker marks a sub-agent's context: it gets the brief and, of the
	// volatile block, only the date and its task line; not the chat,
	// recalled memory or the modules' fresh context, to stay small.
	Worker bool
	// InDir and OutDir are the task's folders for received files and results.
	InDir, OutDir string
	// Files are the attachments the owner sent with the message.
	Files []string
	// Continues says which earlier task the owner's message replies to,
	// when this task continues one; "" otherwise.
	Continues string
	// Recall holds the recalled items picked for this task by the fast
	// model. When nil, the modules recall for the goal instead.
	Recall []contract.Recalled
}

// Open builds the first message of a context: the chat block (cached),
// the volatile block, then the goal. A worker's has no chat block, and
// its volatile block holds only the date and the task line.
func (b *Builder) Open(opening Opening) provider.Message {
	var blocks []provider.Block
	if !opening.Worker {
		blocks = append(blocks, provider.Block{Type: provider.BlockText, Text: b.chatBlock(opening.Chat), Cache: true})
	}
	blocks = append(blocks, provider.Text(b.volatileBlock(opening)))
	blocks = append(blocks, provider.Text(goalText(opening)))
	return provider.Message{Role: provider.RoleUser, Blocks: blocks}
}

// Resume builds the first message of a context that replaces an earlier
// one of the same task which had grown too large: the same opening, plus a
// summary of the work done so far.
func (b *Builder) Resume(opening Opening, summary string) provider.Message {
	message := b.Open(opening)
	message.Blocks = append(message.Blocks, provider.Text(
		"# Work so far\nThe earlier part of this task was summarised to keep the context small. "+
			"Continue from here; files mentioned below still exist.\n\n"+strings.TrimSpace(summary)))
	return message
}

func (b *Builder) chatBlock(chat store.Chat) string {
	var text strings.Builder
	fmt.Fprintf(&text, "# Chat: %s\n", orDefault(chat.Name, "chat"))
	text.WriteString(orDefault(strings.TrimSpace(chat.Summary), "No earlier work in this chat."))
	if background := call(b.Background, chat.Name); background != "" {
		text.WriteString("\n\n" + background)
	}
	return text.String()
}

// Known is what a helper going over a message in a chat should know: the
// background and the fresh context of the modules. Tasks get the same,
// spread over their chat and volatile blocks.
func (b *Builder) Known(chat string) string {
	var parts []string
	for _, part := range []string{call(b.Background, chat), call(b.Fresh, chat)} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, "\n\n")
}

// call returns what an optional source has for a chat, trimmed.
func call(source func(chat string) string, chat string) string {
	if source == nil {
		return ""
	}
	return strings.TrimSpace(source(chat))
}

func (b *Builder) volatileBlock(opening Opening) string {
	now := time.Now()
	if b.Now != nil {
		now = b.Now()
	}
	var text strings.Builder
	fmt.Fprintf(&text, "# Now\n%s\n", now.Format("Monday 2 January 2006, 15:04 (MST)"))
	if opening.TaskID != 0 {
		fmt.Fprintf(&text, "This is task %d.", opening.TaskID)
		if opening.Role != "" {
			fmt.Fprintf(&text, " You run on the %s role.", opening.Role)
		}
		if opening.InDir != "" {
			fmt.Fprintf(&text, " Files the owner sends are in %s; its results folder is %s.", opening.InDir, opening.OutDir)
		}
		text.WriteString("\n")
	}

	if !opening.Worker {
		recalled := opening.Recall
		if recalled == nil && b.Recall != nil {
			recalled = b.Recall(opening.Goal, RecallLimit)
		}
		// Each module's items under its own heading: the context names no
		// module itself.
		for _, group := range recalled {
			if len(group.Items) == 0 {
				continue
			}
			fmt.Fprintf(&text, "\n# %s\n", group.Heading)
			for _, item := range group.Items {
				fmt.Fprintf(&text, "- %s\n", item)
			}
		}
		if fresh := call(b.Fresh, opening.Chat.Name); fresh != "" {
			text.WriteString("\n" + fresh + "\n")
		}
	}
	return strings.TrimRight(text.String(), "\n")
}

func goalText(opening Opening) string {
	var text strings.Builder
	switch {
	case opening.Worker:
		text.WriteString("# Your brief\nYou are a worker on one part of a larger task.\n\n")
	case opening.Module != "":
		fmt.Fprintf(&text, "# Started by %s: %s\n", opening.Module, opening.Label)
	default:
		text.WriteString("# The owner's message\n")
	}
	text.WriteString(strings.TrimSpace(opening.Goal))
	if len(opening.Files) > 0 {
		text.WriteString("\n\nAttached files:\n- " + strings.Join(opening.Files, "\n- "))
	}
	if opening.Continues != "" {
		text.WriteString("\n\n# The earlier task\n" + strings.TrimSpace(opening.Continues))
	}
	return text.String()
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// Request lays out one model call: the fixed prefix, then the messages.
// The tail marker lets each step of a tool loop re-read the previous
// steps from the cache.
func (b *Builder) Request(prefix Prefix, messages []provider.Message) provider.Request {
	return provider.Request{
		System:    prefix.System,
		Tools:     prefix.Tools,
		Messages:  messages,
		CacheTail: true,
	}
}

// TurnTokens estimates the size of a context's turns: everything after
// its opening message. This is what the recent-turns cap applies to.
func TurnTokens(messages []provider.Message) int {
	if len(messages) <= 1 {
		return 0
	}
	return provider.EstimateMessages(messages[1:])
}
