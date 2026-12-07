package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Several small jobs around tasks put one narrow question to a model and
// want a fixed answer shape back: the classifier, the result check, a
// watch's judge, memory's keeping and organising. They go through Ask, so the rules are the same for each: instructions read from a
// file on every call (the owner can edit them without a restart), the input
// shown as JSON, the answer held to a JSON schema, its cost booked, a
// refusal reported as an error.
//
// Not every call to the fast model is one of these. The pass over each
// message (assist) calls tools over several steps, and compacting a
// chat's summary (loop) wants plain text; both call RoleModel.Complete
// directly and keep the same rules by hand.

// RoleModel answers requests for a role. *Roles is one.
type RoleModel interface {
	Complete(ctx context.Context, role string, req Request) (Result, error)
}

// Question is one question with a fixed answer shape.
type Question struct {
	Role string
	// Instructions is the path of the file that says what to do.
	Instructions string
	// Context is further system text that changes rarely, such as an
	// inventory of tools. It is marked for caching.
	Context string
	// Input is what the model is asked about, shown as JSON.
	Input any
	// Lead is a line shown before the input, when there is one.
	Lead string
	// Schema is the JSON schema the answer must follow. The model writes an
	// object's fields in the order its "required" list names them, then
	// the others by name: list them in the order it should think them
	// through (orderedSchema).
	Schema map[string]any
	// MaxTokens bounds the answer; zero means 2000.
	MaxTokens int
	// Book is told what the call cost, once the model has answered.
	Book func(Result)
}

// defaultAnswerTokens leaves room for brief thinking plus a short answer.
const defaultAnswerTokens = 2000

// ErrNoModel is returned when there is no model to ask.
var ErrNoModel = errors.New("no model is configured")

// Ask puts the question and decodes the answer into answer.
func Ask(ctx context.Context, model RoleModel, question Question, answer any) error {
	if model == nil {
		return ErrNoModel
	}
	instructions, err := os.ReadFile(question.Instructions)
	if err != nil {
		return fmt.Errorf("reading the instructions: %w", err)
	}
	body, err := json.MarshalIndent(question.Input, "", "  ")
	if err != nil {
		return err
	}
	input := string(body)
	if question.Lead != "" {
		input = question.Lead + "\n" + input
	}
	system := []SystemBlock{{Text: string(instructions), Cache: question.Context == ""}}
	if question.Context != "" {
		system = append(system, SystemBlock{Text: question.Context, Cache: true})
	}
	var schema json.RawMessage
	if question.Schema != nil {
		if schema, err = orderedSchema(question.Schema); err != nil {
			return fmt.Errorf("writing the answer's schema: %w", err)
		}
	}
	maxTokens := question.MaxTokens
	if maxTokens == 0 {
		maxTokens = defaultAnswerTokens
	}

	result, err := model.Complete(ctx, question.Role, Request{
		System:     system,
		Messages:   []Message{UserText(input)},
		MaxTokens:  maxTokens,
		JSONSchema: schema,
	})
	if err != nil {
		return err
	}
	if question.Book != nil {
		question.Book(result)
	}
	if result.Stop == StopRefusal {
		return fmt.Errorf("the model declined to answer: %s", result.Refusal)
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(strings.TrimSpace(result.Text()))))
	if err := decoder.Decode(answer); err != nil {
		return fmt.Errorf("the answer is not the expected JSON: %w", err)
	}
	return nil
}
