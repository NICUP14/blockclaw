package library

// A whole flow between a task and the library, through the module as the
// kernel opens it (hosttest): a document the owner sent is put in the
// library, found, read section by section, removed, and put back by the
// owner's Undo.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blockclaw/internal/base/internal/hosttest"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
)

func TestADocumentFromATaskIsKeptFoundReadAndPutBackByTheOwnersUndo(t *testing.T) {
	host := hosttest.New(t)
	opened, err := open(host)
	if err != nil {
		t.Fatal(err)
	}
	library := opened.(*Library)
	defer library.Close()
	inTask := guard.WithOrigin(context.Background(), guard.Origin{TaskID: 3})
	asOwner := context.Background() // the owner's Undo runs outside any task
	call := func(ctx context.Context, tool string, arguments any) contract.Result {
		t.Helper()
		raw, _ := json.Marshal(arguments)
		result, err := library.Call(ctx, tool, raw)
		if err != nil {
			t.Fatalf("%s(%s): %v", tool, raw, err)
		}
		if result.IsError {
			t.Fatalf("%s(%s) reported: %s", tool, raw, result.Text())
		}
		return result
	}
	undo := func(result contract.Result) contract.Result {
		t.Helper()
		if len(result.Reverse) != 1 {
			t.Fatalf("%q offers %d calls to undo it, want 1", result.Text(), len(result.Reverse))
		}
		var arguments map[string]any
		json.Unmarshal(result.Reverse[0].Args, &arguments)
		return call(asOwner, strings.TrimPrefix(result.Reverse[0].Tool, Name+"."), arguments)
	}

	// The owner sent the permit; it is in the task's folder of the workspace.
	sent := filepath.Join(host.Home(), "tasks", "3", "in", "permit.md")
	os.MkdirAll(filepath.Dir(sent), 0o755)
	if err := os.WriteFile(sent, []byte(permit), 0o644); err != nil {
		t.Fatal(err)
	}
	if added := call(inTask, "add", map[string]any{"path": "tasks/3/in/permit.md"}); !strings.HasPrefix(added.Text(), "Added permit.md: 4 sections") {
		t.Errorf("add = %q", added.Text())
	}
	// It is kept in the module's folder of the workspace, which the agent
	// reads.
	if stored, err := os.ReadFile(filepath.Join(host.Workspace(), "permit.md")); err != nil || string(stored) != permit {
		t.Errorf("the library's copy: %v", err)
	}

	// A later question finds the clause and reads it, then the next
	// section by its number.
	found := call(inTask, "search", map[string]any{"query": "profundidad cimentacion"}).Text()
	if !strings.HasPrefix(found, "permit.md#3 — Licencia de obra > 1. Cimentación") {
		t.Fatalf("search = %q", found)
	}
	if read := call(inTask, "read", map[string]any{"section": "permit.md#3"}).Text(); !strings.Contains(read, "a una profundidad de 1,20 m.") {
		t.Errorf("read #3 = %q", read)
	}
	if next := call(inTask, "read", map[string]any{"section": "permit.md#4"}).Text(); !strings.Contains(next, "cubierta de teja cerámica") {
		t.Errorf("read #4 = %q", next)
	}

	// Removed, it is no longer found; the owner's Undo puts it back as it
	// was, and an Undo of that removes it again.
	removed := call(inTask, "remove", map[string]any{"document": "permit.md"})
	if removed.Text() != "Removed permit.md and its 4 sections from the library." {
		t.Errorf("remove = %q", removed.Text())
	}
	if got := call(inTask, "list", map[string]any{}).Text(); got != "The library is empty." {
		t.Errorf("list after remove = %q", got)
	}
	if _, err := os.Stat(filepath.Join(host.Workspace(), "permit.md")); !os.IsNotExist(err) {
		t.Errorf("the removed document is still in the workspace: %v", err)
	}
	restored := undo(removed)
	if !strings.HasPrefix(restored.Text(), "Put permit.md back into the library: 4 sections") {
		t.Errorf("the owner's Undo = %q", restored.Text())
	}
	if found := call(inTask, "search", map[string]any{"query": "profundidad cimentacion"}).Text(); !strings.HasPrefix(found, "permit.md#3 — ") {
		t.Errorf("search after Undo = %q", found)
	}
	undo(restored)
	if got := call(inTask, "list", map[string]any{}).Text(); got != "The library is empty." {
		t.Errorf("list after undoing the Undo = %q", got)
	}
	if health := library.Health(context.Background()); len(health) != 0 {
		t.Errorf("health without a settings file = %v", health)
	}
}
