package provider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// oneAnswer is a model that answers every request the same way.
type oneAnswer struct {
	response Response
	err      error
	requests []Request
	roles    []string
}

func (m *oneAnswer) Complete(_ context.Context, role string, request Request) (Result, error) {
	m.roles = append(m.roles, role)
	m.requests = append(m.requests, request)
	return Result{Response: m.response, USD: 0.0002}, m.err
}

func instructions(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "instructions.md")
	os.WriteFile(path, []byte("ANSWER IN JSON"), 0o644)
	return path
}

func TestAskShowsTheInputAsJSONAndDecodesTheAnswer(t *testing.T) {
	model := &oneAnswer{response: Response{Blocks: []Block{Text(` {"verdict":"allow"} `)}, Stop: StopEnd}}
	var booked []float64
	var answer struct {
		Verdict string `json:"verdict"`
	}
	err := Ask(context.Background(), model, Question{
		Role: "fast", Instructions: instructions(t), Context: "# Tools\n- cad.export", Input: map[string]string{"need": "a PDF"},
		Schema: map[string]any{"type": "object"}, Book: func(result Result) { booked = append(booked, result.USD) },
	}, &answer)
	if err != nil || answer.Verdict != "allow" {
		t.Fatalf("answer = %+v, %v", answer, err)
	}
	request := model.requests[0]
	// The instructions, then the rarely changing context, cached; the
	// question itself is the only new part.
	if model.roles[0] != "fast" || len(request.System) != 2 || request.System[0].Text != "ANSWER IN JSON" || request.System[0].Cache ||
		!request.System[1].Cache || request.MaxTokens != defaultAnswerTokens || request.JSONSchema == nil {
		t.Errorf("request = %+v", request)
	}
	if !strings.Contains(request.Messages[0].Text(), `"need": "a PDF"`) {
		t.Errorf("input = %s", request.Messages[0].Text())
	}
	if len(booked) != 1 || booked[0] != 0.0002 {
		t.Errorf("booked = %v", booked)
	}
}

func TestAskReportsEveryWayItCanFail(t *testing.T) {
	var answer map[string]any
	cases := map[string]*oneAnswer{
		"the provider fails":  {err: errors.New("overloaded")},
		"the model refuses":   {response: Response{Stop: StopRefusal, Refusal: "no"}},
		"the answer is prose": {response: Response{Blocks: []Block{Text("I would allow it.")}, Stop: StopEnd}},
	}
	for name, model := range cases {
		booked := 0
		err := Ask(context.Background(), model, Question{Instructions: instructions(t), Book: func(Result) { booked++ }}, &answer)
		if err == nil {
			t.Errorf("%s: no error", name)
		}
		// A call that was answered is paid for, whatever the answer.
		if wantBooked := map[bool]int{true: 0, false: 1}[model.err != nil]; booked != wantBooked {
			t.Errorf("%s: booked %d times, want %d", name, booked, wantBooked)
		}
	}
	// Without instructions nothing is asked.
	model := &oneAnswer{}
	if err := Ask(context.Background(), model, Question{Instructions: filepath.Join(t.TempDir(), "gone.md")}, &answer); err == nil || len(model.requests) != 0 {
		t.Errorf("err = %v, %d requests", err, len(model.requests))
	}
	if err := Ask(context.Background(), nil, Question{}, &answer); !errors.Is(err, ErrNoModel) {
		t.Errorf("err = %v", err)
	}
}
