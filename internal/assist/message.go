package assist

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"blockclaw/internal/config"
	"blockclaw/internal/contract"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// Going over a message. Every message from the owner is read by the fast
// model, which may call a few allowlisted tools (by default those the
// modules in use name) and then either answers the message itself or
// hands it to a full task, on the fast role when the request is short and
// clear and only needs a few tool calls, on the default role otherwise. In
// every case it has by then taken note of what the modules' guidance says
// to note without being asked (contract.Guide.Quick), and picked the
// recalled lines the task should start with.
//
// The owner does not have to ask for any of it. Every change it makes is
// reversible: the reply it returns, ready to post, says what changed and
// offers to undo it. It reads only the owner's message and what
// Claw already knows: no message, page or file from outside reaches it.

// Tools is what the pass may call: the allowlist (assist.tools, or what
// the modules in use name).
type Tools interface {
	// DescribeAllowed lists the allowed tools with their arguments.
	DescribeAllowed() string
	CallAllowed(ctx context.Context, call contract.Call) (contract.Result, error)
}

// MessageInput is what the pass is given.
type MessageInput struct {
	// Message is the owner's words, after the context lines the chat layer
	// gave them, if any, such as the replies Claw suggested.
	Message string
	// ReplyingTo, when set, is Claw's message the owner's words answer:
	// context for what a short reply such as "Done" is about, never the
	// owner's request.
	ReplyingTo string
	// CanAnswer is false when the message already belongs to a task (a
	// reply, or one with attachments): the pass then only takes note.
	CanAnswer bool
	Now       time.Time
	Chat      string
	// Known is background the pass should know: the owner's profile and
	// preferences, what is coming up.
	Known string
	// Recalled is what the modules recalled for the message, each under
	// its own heading; the pass may pick items for the task.
	Recalled []contract.Recalled
	// Guide is what the modules in use teach the pass about their tools
	// (contract.Guide.Quick): fixed text, cached with the tools.
	Guide string
	// Installed lists what is installed, one line per box and
	// module, with the descriptions their tools carry in every task, so a
	// note names a thing as the tasks know it. Cached with the tools.
	Installed string
}

// MessageOutcome is what the pass did.
type MessageOutcome struct {
	// Answer, when set, is the reply that handles the message, ready to
	// post: no task is needed.
	Answer *Reply
	// Noted, when set, tells the owner what was changed while a task takes
	// the message, with a way to undo it.
	Noted *Reply
	// Recall holds the recalled items picked for the task, under the
	// headings they came with.
	Recall []contract.Recalled
	// Role is the model role the task should run on: config.RoleFast for a
	// simple request with a known path, empty for the default role.
	Role string
	// Changes describes, one line each, what was changed.
	Changes []string
	// Reverse undoes every change, newest first.
	Reverse []contract.Call
	// Ran names the tools that ran, in order.
	Ran []string

	// answer is what the model answered, before the kernel's account of
	// what ran is added to it, and replies the replies it suggested.
	answer  string
	replies []string
}

// Reply is a message ready to post to the owner, with what it offers:
// the replies the pass suggested, and the calls that undo its changes.
type Reply struct {
	Text    string
	Replies []string
	Reverse []contract.Call
}

// defaultSteps bounds the turns of the pass when MaxSteps is not set:
// enough to look something up, act on it and finish.
const defaultSteps = 3

const (
	toolCall = "call"
	toolDone = "done"
)

var messageTools = []provider.ToolDef{
	{
		Name:        toolCall,
		Description: "Call one of the tools listed in the instructions, as ability.tool with its arguments.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"tool":{"type":"string","description":"A tool's full name from the list, ability.tool"},` +
			`"args":{"type":"object","description":"Its arguments"}},` +
			`"required":["tool"],"additionalProperties":false}`),
	},
	{
		Name:        toolDone,
		Description: "Finish.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"answer":{"type":"string","description":"Your answer to the owner; without it, the message goes to a full task"},` +
			`"recall":{"type":"array","items":{"type":"integer"},"description":"The numbers of the recalled items the task should start with"},` +
			`"role":{"type":"string","enum":["fast","default"],"description":"The model role the task runs on when you hand over; default when left out"},` +
			`"replies":{"type":"array","items":{"type":"string"},"description":"With an answer: short replies the owner may want to send to it as they are, pressed or typed, such as \"Shorter please\""}},` +
			`"additionalProperties":false}`),
	},
}

// Message goes over one message. The caller puts in ctx who the calls are
// made for. An error means the pass could not finish; what it changed
// before that is still in the outcome, and noted.
func (a *Assistant) Message(ctx context.Context, tools Tools, input MessageInput) (MessageOutcome, error) {
	var outcome MessageOutcome
	if a == nil || a.Model == nil {
		return outcome, errNoModel
	}
	err := a.pass(ctx, tools, input, &outcome)
	outcome.compose()
	return outcome, err
}

// pass runs the model's turns over the message.
func (a *Assistant) pass(ctx context.Context, tools Tools, input MessageInput, outcome *MessageOutcome) error {
	instructions, err := a.instructions("quick")
	if err != nil {
		return err
	}
	question, err := json.MarshalIndent(map[string]any{
		"message":     input.Message,
		"replying_to": input.ReplyingTo,
		"can_answer":  input.CanAnswer,
		"now":         input.Now.Format("Monday 2 January 2006, 15:04"),
		"chat":        input.Chat,
		"known":       input.Known,
		"recalled":    numbered(input.Recalled),
	}, "", "  ")
	if err != nil {
		return err
	}
	system := []provider.SystemBlock{{Text: instructions}}
	if guide := strings.TrimSpace(input.Guide); guide != "" {
		system = append(system, provider.SystemBlock{Text: guide})
	}
	if installed := strings.TrimSpace(input.Installed); installed != "" {
		system = append(system, provider.SystemBlock{Text: "# What is installed\nThe tools of the tasks, by name.\n" + installed})
	}
	system = append(system, provider.SystemBlock{Text: "# Tools you may call\n" + tools.DescribeAllowed(), Cache: true})
	request := provider.Request{
		System:    system,
		Tools:     messageTools,
		Messages:  []provider.Message{provider.UserText(string(question))},
		MaxTokens: maxAnswerTokens,
		CacheTail: true,
	}

	steps := a.MaxSteps
	if steps < 1 {
		steps = defaultSteps
	}
	for step := 1; step <= steps; step++ {
		result, err := a.Model.Complete(ctx, a.role(), request)
		if err != nil {
			return err
		}
		a.spent(ctx, store.PurposeQuick, result)
		if result.Stop == provider.StopRefusal {
			return fmt.Errorf("the fast model declined: %s", result.Refusal)
		}
		uses := result.Message().ToolUses()
		if len(uses) == 0 {
			return nil // it said something instead of finishing: a task takes over
		}

		var results []provider.Block
		finished, handOver := false, false
		for _, use := range uses {
			switch use.ToolName {
			case toolCall:
				block, askable := a.runCall(ctx, tools, use, outcome)
				results = append(results, block)
				handOver = handOver || askable
			case toolDone:
				finished = true
				a.finish(use, input, outcome)
				results = append(results, provider.ToolResult(use.ToolID, false, provider.Text("Done.")))
			default:
				results = append(results, provider.ToolResult(use.ToolID, true, provider.Text("there is no tool named "+use.ToolName)))
			}
		}
		if handOver {
			// The pass never asks the owner: a call blocked for them to
			// decide goes to a task, which asks them. What it changed so
			// far stays, noted with Undo.
			outcome.answer, outcome.replies = "", nil
			return nil
		}
		if finished {
			return nil
		}
		request.Messages = append(request.Messages, result.Message(), provider.Message{Role: provider.RoleUser, Blocks: results})
	}
	return nil // out of steps: a task takes over with what was done
}

// compose writes the replies: the answer with the kernel's account of what
// ran, or, when a task takes the message, a note of what was changed. Both
// carry the calls that undo the changes; the kernel offers Undo from them.
func (o *MessageOutcome) compose() {
	switch {
	case o.answer != "":
		o.Answer = &Reply{Text: o.answer + ranLine(o.Changes, o.Ran), Replies: o.replies, Reverse: o.Reverse}
	case len(o.Changes) > 0:
		o.Noted = &Reply{Text: "Noted: " + strings.Join(o.Changes, " · "), Reverse: o.Reverse}
	}
}

// ranLine is the kernel's own account of what the pass did, taken from the
// calls that ran, not from what the model says.
func ranLine(changes, ran []string) string {
	switch {
	case len(changes) > 0:
		return "\n\n_" + strings.Join(changes, " · ") + "_"
	case len(ran) > 0:
		return "\n\n_Looked at: " + strings.Join(ran, ", ") + "_"
	}
	return ""
}

// runCall runs one call and records what it did. askable reports a call
// blocked for the owner to decide (contract.Blocked): the pass cannot ask
// them, so the message goes to a task.
func (a *Assistant) runCall(ctx context.Context, tools Tools, use provider.Block, outcome *MessageOutcome) (block provider.Block, askable bool) {
	var call contract.Call
	if err := json.Unmarshal(use.Input, &call); err != nil || call.Tool == "" {
		return provider.ToolResult(use.ToolID, true, provider.Text("give tool as ability.tool, and args as an object")), false
	}
	result, err := tools.CallAllowed(ctx, call)
	if err != nil {
		return provider.ToolResult(use.ToolID, true, provider.Text(call.Tool+" failed: "+err.Error())), false
	}
	if !result.IsError {
		outcome.Ran = append(outcome.Ran, call.Tool)
		if len(result.Reverse) > 0 {
			outcome.Changes = append(outcome.Changes, textutil.FirstLine(result.Text(), 0))
			outcome.Reverse = append(append([]contract.Call(nil), result.Reverse...), outcome.Reverse...)
		}
	}
	return provider.ToolResult(use.ToolID, result.IsError, result.Blocks...), result.Blocked != nil
}

// finish reads the done call. Only recalled items that were offered can be
// picked, an answer counts only where one was allowed, and the fast role
// only for a message the pass hands over itself: a message that already
// belongs to a task is not started here.
func (a *Assistant) finish(use provider.Block, input MessageInput, outcome *MessageOutcome) {
	var done struct {
		Answer  string   `json:"answer"`
		Recall  []int    `json:"recall"`
		Role    string   `json:"role"`
		Replies []string `json:"replies"`
	}
	json.Unmarshal(use.Input, &done)
	if input.CanAnswer {
		outcome.answer = strings.TrimSpace(done.Answer)
		outcome.replies = done.Replies
		if outcome.answer == "" && strings.TrimSpace(done.Role) == config.RoleFast {
			outcome.Role = config.RoleFast
		}
	}
	// The items are numbered across the groups, in order (numbered).
	outcome.Recall = []contract.Recalled{}
	picked := map[int]bool{}
	for _, index := range done.Recall {
		picked[index] = true
	}
	number := 0
	for _, group := range input.Recalled {
		chosen := contract.Recalled{Heading: group.Heading}
		for _, item := range group.Items {
			if picked[number] {
				chosen.Items = append(chosen.Items, item)
			}
			number++
		}
		if len(chosen.Items) > 0 {
			outcome.Recall = append(outcome.Recall, chosen)
		}
	}
}

// numbered writes each module's recalled items under its heading, numbered
// "0: …", "1: …" across them all, for the model to pick by number.
func numbered(recalled []contract.Recalled) []contract.Recalled {
	out := make([]contract.Recalled, len(recalled))
	number := 0
	for i, group := range recalled {
		out[i].Heading = group.Heading
		for _, item := range group.Items {
			out[i].Items = append(out[i].Items, fmt.Sprintf("%d: %s", number, item))
			number++
		}
	}
	return out
}
