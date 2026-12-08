// Package contract is what an ability is, independent of how it is
// implemented: the tools it offers, what a call returns, and the shapes the
// kernel passes around (a call written down, a button, a problem worth an
// issue). It also holds the module contract (module.go): how a built-in
// feature is plugged into the kernel.
//
// The ability system (package abilities) implements it; the agent loop and
// the modules depend only on it. That keeps both independent of the
// machinery behind abilities: manifests, MCP sessions, installing,
// supervision.
package contract

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// Tool is one operation of an ability.
type Tool struct {
	// Name is the tool's name inside its ability, such as "search".
	// The model refers to it as "ability.tool".
	Name        string
	Description string
	// Schema is the JSON Schema of the arguments: an object schema.
	Schema json.RawMessage
	Effect guard.Effect
	// Timeout, when set, is how long one call of a built-in tool may run,
	// for a tool that takes longer than supervisor.tool_timeout by its
	// nature, such as an install that builds an instance. Zero means the
	// default.
	Timeout time.Duration
}

// Resource is a piece of data an ability offers for reading.
type Resource struct {
	URI         string
	Name        string
	Description string
	MIMEType    string
}

// Result is what a tool call produced.
type Result struct {
	// Blocks holds text and image blocks only.
	Blocks []provider.Block
	// IsError marks a failure the tool itself reported, as opposed to a
	// failure to reach the tool at all.
	IsError bool
	// Reverse, set by a tool that changed something, holds the calls that
	// undo the change, to be run in order. The kernel offers them as an
	// Undo button; a tool that cannot undo leaves it empty.
	Reverse []Call
	// Blocked is set when the guard did not allow the call and the
	// owner's words could change that: nothing was done. The kernel then
	// asks the owner in the task's chat, quoting the action, and the
	// task waits for the answer instead of ending.
	Blocked *Blocked
	// AllowedAs is the call quoted as guard.Guard.Quote writes it, set
	// when the guard allowed it (Allowed). A block of the same quoted
	// call that waits for the agent's plan then waits no more.
	AllowedAs string
	// Note is the classifier's doubt about the call, for the task's model
	// that made it; WithNote shows it. A module or the kernel never reads
	// it: their calls' results stay as the tool returned them.
	Note string
	// Refusal marks the message of a call the guard did not allow
	// (BlockResult): the kernel's words about the agent's own call, not
	// text read from outside, so the input guard does not cut it.
	Refusal bool
}

// Blocked is a call the classifier did not allow, as the owner is asked
// about it.
type Blocked struct {
	// Action is the call quoted for the owner: the tool and its
	// arguments, redacted and whole, placeholders as written.
	Action string
	// Reason is why it was blocked.
	Reason string
	// Tool names the tool as the agent called it (ability.tool, or a
	// core tool), and About is its one-line description, so the owner
	// reads what the action does as well as how it was called.
	Tool, About string
	// OwnerOnly marks a call only the owner decides (guard.DeciderOwner,
	// guard.Verdict.OwnerOnly): it is asked about at once, on its own.
	OwnerOnly bool
	// Quoted is the call as the guard quotes it (guard.Guard.Quote) when
	// Action shows it to the owner in other words: their answer is
	// recorded against the call the guard judges.
	Quoted string
}

// Describing returns the result with the blocked tool's name and one-line
// description, for the question to the owner. A result that is not
// blocked is returned as it is.
func (r Result) Describing(tool, about string) Result {
	if r.Blocked != nil {
		blocked := *r.Blocked
		blocked.Tool, blocked.About = tool, about
		r.Blocked = &blocked
	}
	return r
}

// Refused is the result of a call the guard did not allow, quoted as
// guard.Guard.Quote writes it.
func Refused(quoted string, verdict guard.Verdict) Result {
	return BlockResult(fmt.Sprintf("Blocked: %s was not allowed. %s", quoted, verdict.Reason), quoted, verdict)
}

// notAskable ends the message of a block no answer of the owner's lifts
// (a rule, a target, a read-only job, a worker's secret): a fact, so the
// agent knows no question is coming; system.md says how to go on.
const notAskable = "The owner is not asked about this block."

// BlockResult is the result of a blocked action, with the message the
// agent reads. A block the owner's words can lift, the owner's or the
// classifier's (guard.Verdict.Askable), is marked, so the task asks them,
// quoting the action; a refusal says they will not be asked.
// The classifier's note, when it wrote one, is kept for the task's model
// (WithNote).
func BlockResult(message, quoted string, verdict guard.Verdict) Result {
	if !verdict.Askable() {
		if !strings.HasSuffix(message, ".") {
			message += "."
		}
		result := ErrorResult(message + " " + notAskable)
		result.Note, result.Refusal = strings.TrimSpace(verdict.Note), true
		return result
	}
	result := ErrorResult(message)
	result.Blocked = &Blocked{Action: quoted, Reason: verdict.Reason, OwnerOnly: verdict.OwnerOnly()}
	result.Note, result.Refusal = strings.TrimSpace(verdict.Note), true
	return result
}

// Allowed is the result of a call the guard allowed, quoted as
// guard.Guard.Quote writes it, with the classifier's note kept for the
// task's model (WithNote).
func Allowed(result Result, quoted string, verdict guard.Verdict) Result {
	result.AllowedAs, result.Note = quoted, strings.TrimSpace(verdict.Note)
	return result
}

// noticed leads the classifier's note, as the agent reads it.
const noticed = "A quick check noticed: "

// WithNote returns the result with the classifier's note shown: after an
// allowed call's result, below a blocked call's reason. Only a task's
// model is shown one, for its own calls (the loop calls this); a call a
// module or the kernel makes on its own gets its result unchanged. The
// check is a smaller model that sees the owner's words and the agent's,
// never what a tool returned: its note is a doubt for the agent's model to
// judge, and changes nothing about the call.
func (r Result) WithNote() Result {
	if r.Note == "" {
		return r
	}
	shown := noticed + r.Note
	if !r.IsError {
		shown = "# Check by the kernel\n" + shown
	}
	r.Blocks = append(slices.Clip(r.Blocks), provider.Text(shown))
	r.Note = ""
	return r
}

// Call is a tool call written down to be run later, as "ability.tool"
// with its arguments. It is stored as is (in offers and job files), so its
// type lives with the store.
type Call = store.ToolCall

// TextResult returns a successful result holding one piece of text.
func TextResult(text string) Result {
	return Result{Blocks: []provider.Block{provider.Text(text)}}
}

// ErrorResult returns a failed result with a message for the model.
func ErrorResult(message string) Result {
	return Result{Blocks: []provider.Block{provider.Text(message)}, IsError: true}
}

// Text joins the result's text blocks, one per line.
func (r Result) Text() string {
	return provider.Message{Blocks: r.Blocks}.Text()
}

// Builtin is an ability that runs inside the kernel.
//
// It is the in-process form of the MCP contract: a name, a one-line
// description, a list of tools and a way to call them. That is what lets an
// external MCP with the same name replace a built-in without the rest of
// the kernel noticing.
type Builtin interface {
	// Name is the ability's name in the catalog, such as "memory".
	Name() string
	// Description is its one line in the catalog.
	Description() string
	Tools() []Tool
	// Call runs one tool. args has already been validated against the
	// tool's schema. Who is calling can be read with guard.OriginFrom(ctx).
	//
	// A problem the model can act on (nothing found, a bad path) is
	// returned as ErrorResult with a nil error. A returned error means the
	// ability itself is broken.
	Call(ctx context.Context, tool string, args json.RawMessage) (Result, error)
}

// Box is a box as the model is given it: one tool,
// named after the box, with the description from its contract. The
// tools of the abilities in it are read from its catalog.
type Box struct {
	Name        string
	Description string
}

// CatalogAction is the action of a box's tool that reads its catalog.
const CatalogAction = "catalog"
