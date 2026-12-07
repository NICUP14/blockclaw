// Package toolcall is the small amount of plumbing every built-in base
// feature needs to answer a tool call: decoding arguments and telling apart
// the two ways a call can fail.
package toolcall

import (
	"blockclaw/internal/contract"
	"encoding/json"
	"errors"
	"fmt"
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
