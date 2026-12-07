// Package toolcall is the small amount of plumbing every built-in base
// feature needs to answer a tool call: describing its arguments, decoding
// them, telling apart the two ways a call can fail, and writing down the
// calls that undo it.
package toolcall

import (
	"blockclaw/internal/contract"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Problem is a failure the model can act on: nothing found, a bad path, an
// ambiguous request. Result reports it as an error result. Every other error
// means the ability itself is broken.
type Problem string

// Error returns the message, which is written for the model to read.
func (p Problem) Error() string { return string(p) }

// Problemf formats a Problem.
func Problemf(format string, args ...any) error {
	return Problem(fmt.Sprintf(format, args...))
}

// Decode reads a tool's arguments into a struct. The caller has validated
// them against the schema already, so a failure here is reported as a
// Problem for the model to correct, not as a broken ability.
func Decode(args json.RawMessage, into any) error {
	if len(args) == 0 {
		return nil // a tool without required arguments may be called with none
	}
	if err := json.Unmarshal(args, into); err != nil {
		return Problemf("invalid arguments: %v", err)
	}
	return nil
}

// Result turns what a tool handler returned into what contract.Builtin.Call
// must return.
func Result(text string, err error) (contract.Result, error) {
	var problem Problem
	switch {
	case err == nil:
		return contract.TextResult(text), nil
	case errors.As(err, &problem):
		return contract.ErrorResult(string(problem)), nil
	default:
		return contract.Result{}, err
	}
}

// Object is the schema of an object with the given properties, written as
// JSON members, and required names; it takes no others.
func Object(properties string, required ...string) json.RawMessage {
	names, _ := json.Marshal(required)
	return json.RawMessage(`{"type":"object","properties":{` + properties + `},"required":` + string(names) + `,"additionalProperties":false}`)
}

// Call writes down a call to one of a module's own tools.
func Call(module, tool string, args map[string]any) contract.Call {
	encoded, _ := json.Marshal(args)
	return contract.Call{Tool: module + "." + tool, Args: encoded}
}

// Plural writes a count with its noun, in the plural unless it is one.
func Plural(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	if stem, ok := strings.CutSuffix(noun, "y"); ok && !strings.HasSuffix(stem, "a") && !strings.HasSuffix(stem, "e") {
		return fmt.Sprintf("%d %sies", count, stem)
	}
	return fmt.Sprintf("%d %ss", count, noun)
}
