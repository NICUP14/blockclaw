package abilities

import (
	"blockclaw/internal/contract"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"blockclaw/internal/guard"
)

func TestOnlyAllowlistedToolsThatStayInsideRunWithoutATask(t *testing.T) {
	h := newHarness(t, nil)
	h.addHTTP("notes", "")
	h.config.Assist.Tools = []string{"notes.*"}

	for _, test := range []struct {
		call contract.Call
		want string
	}{
		{contract.Call{Tool: "notes.echo", Args: json.RawMessage(`{"text":"hi"}`)}, ""},
		{contract.Call{Tool: "notes.save_note", Args: json.RawMessage(`{"text":"hi"}`)}, ""},
		{contract.Call{Tool: "notes.send_message", Args: json.RawMessage(`{"to":"x"}`)}, "reaches the outside world"},
		{contract.Call{Tool: "notes.echo", Args: json.RawMessage(`{"wrong":1}`)}, "text"},
		{contract.Call{Tool: "notes.nothing"}, `has no tool named "nothing"`},
		{contract.Call{Tool: "abilities.list"}, "is not on the list"},
		{contract.Call{Tool: "echo"}, "is not a tool name"},
	} {
		err := h.service.Allowed(test.call)
		switch {
		case test.want == "" && err != nil:
			t.Errorf("%s was refused: %v", test.call.Tool, err)
		case test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)):
			t.Errorf("%s: err = %v, want %q", test.call.Tool, err, test.want)
		}
	}

	// A refused call does not run; an allowed one runs through the guard
	// and is audited like any other.
	ctx := guard.WithOrigin(context.Background(), guard.Origin{Intent: []string{"The owner pressed Done"}})
	if result, _ := h.service.CallAllowed(ctx, contract.Call{Tool: "notes.send_message", Args: json.RawMessage(`{"to":"x"}`)}); !result.IsError {
		t.Errorf("an outside action ran without a task: %q", result.Text())
	}
	if result, _ := h.service.CallAllowed(ctx, contract.Call{Tool: "notes.echo", Args: json.RawMessage(`{"text":"hi"}`)}); result.Text() != "echo: hi" {
		t.Errorf("echo = %q", result.Text())
	}

	// The fast model is shown exactly the allowed tools.
	var names []string
	for _, tool := range h.service.AllowedTools() {
		names = append(names, tool.FullName())
	}
	if listed := strings.Join(names, ","); strings.Contains(listed, "send_message") || !strings.Contains(listed, "notes.echo") {
		t.Errorf("allowed tools = %s", listed)
	}
}

// Without assist.tools in config.yaml, the modules in use say which of
// their tools run without a task; the owner's list, once set, replaces
// theirs, an empty one too.
func TestTheModulesNameTheToolsThatRunWithoutATaskUnlessTheOwnerDoes(t *testing.T) {
	h := newHarness(t, nil)
	h.addHTTP("notes", "")
	echo := contract.Call{Tool: "notes.echo", Args: json.RawMessage(`{"text":"hi"}`)}
	h.config.Assist.Tools = nil
	if err := h.service.Allowed(echo); err == nil {
		t.Error("a tool ran without a task though nothing allows it")
	}
	h.quickTools = []string{"notes.*"}
	if err := h.service.Allowed(echo); err != nil {
		t.Errorf("a tool the modules allow was refused: %v", err)
	}
	h.config.Assist.Tools = []string{}
	if err := h.service.Allowed(echo); err == nil || !strings.Contains(err.Error(), "is not on the list") {
		t.Errorf("the owner's empty list did not replace the modules': err = %v", err)
	}
}

func TestAChecksCallsMayOnlyLook(t *testing.T) {
	h := newHarness(t, nil)
	h.addHTTP("notes", "")
	if err := h.service.Looking(contract.Call{Tool: "notes.echo", Args: json.RawMessage(`{"text":"hi"}`)}); err != nil {
		t.Errorf("a read-class tool was refused: %v", err)
	}
	for _, tool := range []string{"notes.save_note", "notes.send_message"} {
		if err := h.service.Looking(contract.Call{Tool: tool, Args: json.RawMessage(`{"text":"x","to":"y"}`)}); err == nil || !strings.Contains(err.Error(), "does more than look") {
			t.Errorf("%s: err = %v", tool, err)
		}
	}
}

func TestInUseFollowsTheSwitchAndReplacement(t *testing.T) {
	h := newHarness(t, nil)
	h.service.Register(&fakeBuiltin{name: "agenda", description: "Things to come"})
	if !h.service.InUse("agenda") || h.service.InUse("nothing") {
		t.Errorf("InUse(agenda) = %v, InUse(nothing) = %v", h.service.InUse("agenda"), h.service.InUse("nothing"))
	}
	h.config.Features = map[string]bool{"agenda": false}
	if h.service.InUse("agenda") {
		t.Error("a switched-off built-in is still in use")
	}
}
