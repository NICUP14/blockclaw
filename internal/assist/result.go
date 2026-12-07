package assist

import (
	"context"
	"strings"

	"blockclaw/internal/config"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// Checking a result. A model that could not do something sometimes says
// it did: it writes a tool call as text, or describes a file it never
// wrote. Before a result reaches the owner, the fast model compares it with
// the list of calls that actually ran, which the kernel takes from the
// audit log, not from the model.
//
// The same look also covers whatever the task changed that a module keeps.
// What the task read on the way can plant instructions in such a change;
// the check flags it, and only flags it: the task, or else the owner,
// decides what to do with it. Each module in use says what its changes
// look like (contract.Guide.ResultCheck), added after the instructions.

// ResultInput is what the check is shown.
type ResultInput struct {
	// Request is what the owner asked for.
	Request string `json:"request"`
	// Result is the message about to be delivered.
	Result string `json:"result"`
	// Ran lists the tool calls that ran and worked, as "tool: arguments".
	Ran []string `json:"ran"`
	// Changes lists, numbered from 0, what the task changed that the check
	// has not seen yet, each as its tool described it.
	Changes []string `json:"changes"`
}

// ResultVerdict is the check's answer.
type ResultVerdict struct {
	// OK is false when the result claims something that did not happen.
	OK bool `json:"ok"`
	// Problem says, for the agent, what is claimed but did not happen.
	Problem string `json:"problem"`
	// Flag names the changes that seem to carry planted instructions.
	Flag []ResultFlag `json:"flag"`
}

// ResultFlag points out one change: its number in ResultInput.Changes,
// and why the check flags it.
type ResultFlag struct {
	Change int    `json:"change"`
	Why    string `json:"why"`
}

// resultSchema lists the answer's fields in the order the prompt asks
// them, which is the order the model writes them.
var resultSchema = object("ok", boolean, "problem", str,
	"flag", list(object("change", integer, "why", str)))

// CheckResult compares a result with what ran. It is shown
// tasks.result_check_chars of the result (the kernel's settings), and a
// third of that of the request.
func (a *Assistant) CheckResult(ctx context.Context, input ResultInput) (ResultVerdict, error) {
	if a == nil || a.Model == nil {
		return ResultVerdict{OK: true}, errNoModel
	}
	most := config.KernelSettingsOf(a.Settings).Tasks.ResultCheckChars
	input.Result = textutil.Clip(input.Result, most)
	input.Request = textutil.Clip(input.Request, most/3)
	if input.Ran == nil {
		input.Ran = []string{}
	}
	if input.Changes == nil {
		input.Changes = []string{}
	}
	var guide string
	if a.ResultGuide != nil {
		guide = strings.TrimSpace(a.ResultGuide())
	}
	var verdict ResultVerdict
	if err := a.ask(ctx, "result-check", guide, store.PurposeCheck, input, resultSchema, &verdict); err != nil {
		return ResultVerdict{OK: true}, err
	}
	// Only numbers that point at a change are kept, each once: a change is
	// flagged once however often the model names it.
	var flags []ResultFlag
	named := map[int]bool{}
	for _, flag := range verdict.Flag {
		if flag.Change >= 0 && flag.Change < len(input.Changes) && !named[flag.Change] {
			named[flag.Change] = true
			flag.Why = strings.TrimSpace(flag.Why)
			flags = append(flags, flag)
		}
	}
	verdict.Flag = flags
	verdict.Problem = strings.TrimSpace(verdict.Problem)
	if !verdict.OK && verdict.Problem == "" {
		verdict.Problem = "the result describes something that no tool call did"
	}
	return verdict, nil
}
