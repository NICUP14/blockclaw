package ctx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// fakeMemory stands in for a module that offers background and recall.
type fakeMemory struct {
	preferences string
	notes       map[string]string
	lines       []string
	asked       string
}

func (m *fakeMemory) background(chat string) string {
	var parts []string
	if note := m.notes[chat]; note != "" {
		parts = append(parts, "# Notes pinned to this chat\n"+note)
	}
	if m.preferences != "" {
		parts = append(parts, "# The owner's preferences\n"+m.preferences)
	}
	return strings.Join(parts, "\n\n")
}

func (m *fakeMemory) recall(query string, _ int) []contract.Recalled {
	m.asked = query
	if len(m.lines) == 0 {
		return nil
	}
	return []contract.Recalled{{Heading: "From notes", Items: m.lines}}
}

func newBuilder(t *testing.T) (*Builder, *fakeMemory, *string) {
	t.Helper()
	promptPath := filepath.Join(t.TempDir(), "system.md")
	if err := os.WriteFile(promptPath, []byte("You are Claw.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	catalog := "# Skills\n- drafting: Draw plans\n"
	mem := &fakeMemory{preferences: "- Answer in Spanish.", notes: map[string]string{"villa": "- The plot is 600 m²."}}
	builder := &Builder{
		PromptPath: promptPath,
		Overview:   func() string { return catalog },
		Tools: func() []provider.ToolDef {
			return []provider.ToolDef{{Name: "cad", Description: "Draw things", Schema: []byte(`{"type":"object"}`)}}
		},
		Background: mem.background,
		Recall:     mem.recall,
		Now:        func() time.Time { return time.Date(2026, 11, 29, 22, 41, 0, 0, time.UTC) },
	}
	return builder, mem, &catalog
}

func TestPrefixOrderAndCacheMarker(t *testing.T) {
	builder, _, _ := newBuilder(t)
	prefix, err := builder.Prefix(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(prefix.System) != 2 || prefix.System[0].Text != "You are Claw." || prefix.System[0].Cache {
		t.Errorf("system[0] = %+v, want the base prompt without a cache marker", prefix.System[0])
	}
	if !strings.HasPrefix(prefix.System[1].Text, "# Skills") || !prefix.System[1].Cache {
		t.Errorf("system[1] = %+v, want the overview closing the cached prefix", prefix.System[1])
	}
	if len(prefix.Tools) != 1 {
		t.Errorf("tools = %+v", prefix.Tools)
	}
}

func TestEditingPreferencesLeavesTheFixedPrefixIdentical(t *testing.T) {
	builder, mem, catalog := newBuilder(t)
	before, _ := builder.Prefix(false)

	mem.preferences = "- Answer in English. Be brief."
	mem.notes["villa"] = "- Changed."
	mem.lines = []string{"(global) a new fact"}
	after, _ := builder.Prefix(false)
	if before.Hash() != after.Hash() {
		t.Error("editing memory changed the fixed prefix")
	}

	// Installing something changes it, by design.
	*catalog += "- ocr: Read scans\n"
	installed, _ := builder.Prefix(false)
	if installed.Hash() == before.Hash() {
		t.Error("a new skill did not change the prefix hash")
	}
}

// The modules' guidance follows the base prompt inside the cached prefix.
// It is the same for every task, whatever the modules hold, and changes
// only when the modules in use change.
func TestTheModulesGuidanceIsCachedAndChangesOnlyWithTheModulesInUse(t *testing.T) {
	builder, mem, _ := newBuilder(t)
	inUse := []string{"# Notes\n- Save with notes.add.", "# Alarms\n- Set one with alarms.set."}
	builder.Guidance = func() string { return strings.Join(inUse, "\n\n") }
	first, err := builder.Prefix(false)
	if err != nil {
		t.Fatal(err)
	}
	if got := first.System[0].Text; got != "You are Claw.\n\n# Notes\n- Save with notes.add.\n\n# Alarms\n- Set one with alarms.set." || first.System[0].Cache {
		t.Errorf("system[0] = %q, want the base prompt, then each module's guidance in order", got)
	}
	if !first.System[1].Cache {
		t.Error("the cache marker no longer closes the prefix after the guidance")
	}

	// Another task, after the modules' data changed: the same prefix.
	mem.notes["villa"] = "- Changed."
	mem.lines = []string{"a new fact"}
	if second, _ := builder.Prefix(false); second.Hash() != first.Hash() {
		t.Error("the prefix changed between tasks with the same modules in use")
	}

	// A worker starts without the modules' skills.
	if worker, _ := builder.Prefix(true); strings.Contains(worker.System[0].Text, "notes.add") || worker.System[0].Text != "You are Claw." {
		t.Errorf("a worker's prefix holds the modules' skills: %q", worker.System[0].Text)
	}

	// A module switched off: its guidance goes, and the prefix changes.
	inUse = inUse[:1]
	off, _ := builder.Prefix(false)
	if off.Hash() == first.Hash() || strings.Contains(off.System[0].Text, "alarms.set") {
		t.Errorf("switching a module off left its guidance: %q", off.System[0].Text)
	}
}

// Without general skills or secrets, the prompt closes the cached prefix
// itself: no empty block is sent.
func TestAnEmptyOverviewSendsNoEmptyBlock(t *testing.T) {
	builder, _, catalog := newBuilder(t)
	*catalog = ""
	prefix, err := builder.Prefix(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(prefix.System) != 1 || !prefix.System[0].Cache {
		t.Errorf("system = %+v, want the prompt alone, closing the cached prefix", prefix.System)
	}
}

func TestOpeningLayout(t *testing.T) {
	builder, mem, _ := newBuilder(t)
	mem.lines = []string{"(global) Ana is the architect"}
	chat := store.Chat{Name: "villa", Summary: "- 2026-11-20: drew the ground floor."}

	message := builder.Open(Opening{
		Chat: chat, TaskID: 12, Goal: "  send the plan to Ana ", InDir: "/home/claw/.claw/tasks/12/in", OutDir: "/home/claw/.claw/tasks/12/out",
		Files: []string{"/home/claw/.claw/tasks/12/in/sketch.jpg"},
	})
	if message.Role != provider.RoleUser || len(message.Blocks) != 3 {
		t.Fatalf("message = %+v", message)
	}
	chatBlock, volatile, goal := message.Blocks[0], message.Blocks[1], message.Blocks[2]

	// The chat block is cached and holds summary, pinned notes and preferences.
	if !chatBlock.Cache {
		t.Error("the chat block must carry a cache marker")
	}
	for _, want := range []string{"# Chat: villa", "drew the ground floor", "# Notes pinned to this chat\n- The plot is 600 m².", "# The owner's preferences\n- Answer in Spanish."} {
		if !strings.Contains(chatBlock.Text, want) {
			t.Errorf("chat block lacks %q:\n%s", want, chatBlock.Text)
		}
	}
	// The volatile block comes after it and is not cached.
	if volatile.Cache || goal.Cache {
		t.Error("volatile content must come after the last cache marker")
	}
	for _, want := range []string{"Sunday 29 November 2026, 22:41 (UTC)", "This is task 12.", "/home/claw/.claw/tasks/12/out", "# From notes\n- (global) Ana is the architect"} {
		if !strings.Contains(volatile.Text, want) {
			t.Errorf("volatile block lacks %q:\n%s", want, volatile.Text)
		}
	}
	if mem.asked != "  send the plan to Ana " {
		t.Errorf("memory was searched for %q", mem.asked)
	}
	if goal.Text != "# The owner's message\nsend the plan to Ana\n\nAttached files:\n- /home/claw/.claw/tasks/12/in/sketch.jpg" {
		t.Errorf("goal block = %q", goal.Text)
	}
}

func TestOpeningVariants(t *testing.T) {
	builder, _, _ := newBuilder(t)

	job := builder.Open(Opening{Chat: store.Chat{Name: "inbox"}, TaskID: 3, Module: "jobs", Label: "morning-mail", Goal: "Triage new mail."})
	if got := job.Blocks[2].Text; got != "# Started by jobs: morning-mail\nTriage new mail." {
		t.Errorf("job goal = %q", got)
	}
	if !strings.Contains(job.Blocks[0].Text, "No earlier work in this chat.") {
		t.Errorf("an empty chat = %q", job.Blocks[0].Text)
	}

	// A worker's context is small: no chat block, no memory.
	worker := builder.Open(Opening{Worker: true, TaskID: 3, Goal: "Find the fee for a building permit."})
	if len(worker.Blocks) != 2 || worker.Blocks[0].Cache {
		t.Fatalf("worker opening = %+v", worker.Blocks)
	}
	if strings.Contains(worker.Blocks[0].Text, "From notes") || !strings.Contains(worker.Blocks[1].Text, "# Your brief") {
		t.Errorf("worker opening = %+v", worker.Blocks)
	}

	// Without any module offering background or recall, nothing breaks.
	builder.Background, builder.Recall = nil, nil
	plain := builder.Open(Opening{Chat: store.Chat{Name: "x"}, Goal: "hi"})
	if len(plain.Blocks) != 3 || strings.Contains(plain.Blocks[0].Text, "preferences") {
		t.Errorf("opening without memory = %+v", plain.Blocks)
	}
}

func TestResumeAddsTheSummaryToTheSameOpening(t *testing.T) {
	builder, _, _ := newBuilder(t)
	opening := Opening{Chat: store.Chat{Name: "villa"}, TaskID: 5, Goal: "draw the plan"}
	fresh, resumed := builder.Open(opening), builder.Resume(opening, "  Drew walls; saved out/plan.dxf.  ")

	if len(resumed.Blocks) != len(fresh.Blocks)+1 || resumed.Blocks[0].Text != fresh.Blocks[0].Text {
		t.Fatalf("resumed = %+v", resumed.Blocks)
	}
	if last := resumed.Blocks[len(resumed.Blocks)-1].Text; !strings.HasPrefix(last, "# Work so far") || !strings.HasSuffix(last, "Drew walls; saved out/plan.dxf.") {
		t.Errorf("summary block = %q", last)
	}
}

func TestRequestAndTurnTokens(t *testing.T) {
	builder, _, _ := newBuilder(t)
	prefix, _ := builder.Prefix(false)
	messages := []provider.Message{
		builder.Open(Opening{Goal: strings.Repeat("long goal ", 500)}),
		{Role: provider.RoleAssistant, Blocks: []provider.Block{provider.Text(strings.Repeat("x", 4000))}},
	}
	request := builder.Request(prefix, messages)
	if !request.CacheTail || len(request.System) != 2 || len(request.Tools) != 1 || len(request.Messages) != 2 {
		t.Errorf("request = %+v", request)
	}
	// The opening does not count towards the recent-turns cap.
	if tokens := TurnTokens(messages); tokens < 1000 || tokens > 1100 {
		t.Errorf("TurnTokens = %d, want about 1000 for 4000 characters", tokens)
	}
	if TurnTokens(messages[:1]) != 0 {
		t.Error("an opening alone must count as zero turns")
	}
}

func TestKnownIsTheBackgroundAndWhatIsFresh(t *testing.T) {
	builder, mem, _ := newBuilder(t)
	mem.preferences = ""
	if got := builder.Known("lake"); got != "" {
		t.Errorf("known with nothing known = %q", got)
	}
	mem.preferences = "- metric units"
	builder.Fresh = func(chat string) string { return "# Reminders\n- Fri 09:00 call Ana (" + chat + ")" }
	got := builder.Known("lake")
	if got != "# The owner's preferences\n- metric units\n\n# Reminders\n- Fri 09:00 call Ana (lake)" {
		t.Errorf("known = %q", got)
	}
	// What is fresh goes in the volatile block of a task, not the cached one.
	opening := builder.Open(Opening{Chat: store.Chat{Name: "lake"}, Goal: "hi"})
	if strings.Contains(opening.Blocks[0].Text, "Reminders") || !strings.Contains(opening.Blocks[1].Text, "# Reminders") {
		t.Errorf("opening = %+v", opening.Blocks)
	}
}

func TestAPickedRecallReplacesTheModulesOwn(t *testing.T) {
	builder, mem, _ := newBuilder(t)
	mem.lines = []string{"(global) from the modules"}
	picked := builder.Open(Opening{Chat: store.Chat{Name: "villa"}, Goal: "hi", Recall: []contract.Recalled{{Heading: "From notes", Items: []string{"(global) picked"}}}})
	if !strings.Contains(picked.Blocks[1].Text, "- (global) picked") || strings.Contains(picked.Blocks[1].Text, "from the modules") || mem.asked != "" {
		t.Errorf("volatile = %q, modules asked for %q", picked.Blocks[1].Text, mem.asked)
	}
	// An empty pick means nothing was worth recalling: nothing is added.
	none := builder.Open(Opening{Chat: store.Chat{Name: "villa"}, Goal: "hi", Recall: []contract.Recalled{}})
	if strings.Contains(none.Blocks[1].Text, "From notes") {
		t.Errorf("volatile = %q", none.Blocks[1].Text)
	}
}
