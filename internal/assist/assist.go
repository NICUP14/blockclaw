// Package assist holds the small jobs the fast model does around tasks.
//
// Each is one narrow question with a fixed answer shape, and each follows
// the same rules, which live in this file:
//
//   - its instructions are a file in /etc/claw/prompts, read on every
//     call, so the owner can change how it behaves without a rebuild;
//   - it is shown only what it needs, as JSON, and answers in JSON that
//     the caller checks before anything happens;
//   - what it costs is booked to the budget under its own purpose;
//   - when it fails, the caller falls back to doing without it.
//
// Its two jobs are going over each message from the owner (message.go) and
// checking a result against what actually ran (result.go). Judging outside
// actions and judging a watch's check are the same kind of job; they live
// with what they serve, in guard (classifier.go) and the jobs built-in (run.go). Those that want one JSON
// answer go through provider.Ask. Two calls Model.Complete directly instead,
// keeping the same rules by hand: the pass over each message here, which
// calls tools over several steps, and the compaction of a chat's summary
// in loop (maintain.go), whose answer is plain text.
package assist

import (
	"context"
	"errors"
	"fmt"
	"os"

	"blockclaw/internal/config"
	"blockclaw/internal/provider"
)

// Model is the part of provider.Roles the helpers need.
type Model = provider.RoleModel

// Assistant runs the helpers.
type Assistant struct {
	Model Model
	// Prompt returns the path of a helper's instructions file by name.
	Prompt func(name string) string
	// Spent is told what each call cost; it may be nil.
	Spent func(ctx context.Context, purpose, role string, result provider.Result)
	// Role is the model role asked (assist.role); empty means fast.
	Role string
	// MaxSteps bounds the turns of the pass over a message
	// (assist.max_steps); zero means three.
	MaxSteps int
	// ResultGuide, when set, returns what the modules in use add to the
	// result check's instructions (contract.Guide.ResultCheck): fixed
	// text, cached after the instructions.
	ResultGuide func() string
	// Settings returns the kernel's settings in force (how much of a
	// result the result check reads); nil means the defaults.
	Settings func() config.KernelSettings
}

// role is the model role the helpers ask.
func (a *Assistant) role() string {
	if a.Role == "" {
		return config.RoleFast
	}
	return a.Role
}

// maxAnswerTokens bounds each turn of the message pass.
const maxAnswerTokens = 2000

// instructions reads a helper's instructions file.
func (a *Assistant) instructions(name string) (string, error) {
	data, err := os.ReadFile(a.Prompt(name))
	if err != nil {
		return "", fmt.Errorf("reading the instructions of %s: %w", name, err)
	}
	return string(data), nil
}

// ask puts one question to the fast model and decodes its answer. guide is
// further fixed instructions after the file's, "" for none; input is shown
// as JSON; schema fixes the answer's shape.
func (a *Assistant) ask(ctx context.Context, name, guide, purpose string, input any, schema map[string]any, answer any) error {
	return provider.Ask(ctx, a.Model, provider.Question{
		Role: a.role(), Instructions: a.Prompt(name), Context: guide, Input: input, Schema: schema,
		Book: func(result provider.Result) { a.spent(ctx, purpose, result) },
	}, answer)
}

func (a *Assistant) spent(ctx context.Context, purpose string, result provider.Result) {
	if a.Spent != nil {
		a.Spent(ctx, purpose, a.role(), result)
	}
}

// object builds a JSON schema object from its fields, given as name and
// schema in turn, every one required, as the providers' structured output
// wants. The model writes them in the order given (provider.Request).
func object(fields ...any) map[string]any {
	properties := map[string]any{}
	required := make([]string, 0, len(fields)/2)
	for i := 0; i+1 < len(fields); i += 2 {
		name := fields[i].(string)
		properties[name] = fields[i+1]
		required = append(required, name)
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

var (
	str     = map[string]any{"type": "string"}
	boolean = map[string]any{"type": "boolean"}
	integer = map[string]any{"type": "integer"}
)

// list builds a JSON schema array of items.
func list(items map[string]any) map[string]any {
	return map[string]any{"type": "array", "items": items}
}

// errNoModel is returned when an Assistant has no model to ask.
var errNoModel = errors.New("no fast model is configured")
