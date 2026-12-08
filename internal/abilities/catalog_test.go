package abilities

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/store"
)

// withDocBox sets up a box of root's with a description, two
// skills and a command-line ability, built and listed.
func withDocBox(h *harness) {
	h.t.Helper()
	write(h.t, filepath.Join(h.layout.EtcBoxes(), "doc", BoxFile),
		"type: container\nimage: images:debian/13\ndescription: Build and convert documents\nskills: [doc-guide, missing-one]\n")
	write(h.t, filepath.Join(h.layout.EtcBoxes(), "doc", "doc.yaml"),
		"name: doc\ndescription: Convert documents\ntransport: {kind: cli, commands: [pdfcraft-cli]}\neffects: {default: local}\n")
	write(h.t, filepath.Join(h.layout.EtcSkills(), "doc-guide", SkillFile), skillMD("doc-guide", "How to build documents"))
	write(h.t, filepath.Join(h.layout.EtcSkills(), "research", SkillFile), skillMD("research", "Research a question"))
	h.instances.existing["doc"], h.instances.built["doc"] = true, true
	h.instances.run = func(_ string, request ExecRequest) ExecOutput {
		if strings.Join(request.Argv, " ") == "pdfcraft-cli --help" {
			return ExecOutput{Stdout: []byte("pdfcraft-cli: merge PDF files")}
		}
		return ExecOutput{Stdout: []byte("ran " + strings.Join(request.Argv, " "))}
	}
	h.sync()
}

func TestABoxsCatalogListsItsDescriptionSkillsAbilitiesAndTools(t *testing.T) {
	h := newHarness(t, nil)
	withDocBox(h)

	catalog, err := h.service.Catalog("doc")
	if err != nil {
		t.Fatal(err)
	}
	order := []string{
		"# The doc box\nBuild and convert documents\n",
		"## Skills\n", "- doc-guide: How to build documents\n",
		"## Abilities\n", "- doc: Convert documents\n",
		"  - doc.pdfcraft_cli {", ": Run the pdfcraft-cli command-line program in the doc box. Its usage: pdfcraft-cli: merge PDF files",
	}
	at := 0
	for _, want := range order {
		next := strings.Index(catalog[at:], want)
		if next < 0 {
			t.Fatalf("the catalog lacks %q after position %d:\n%s", want, at, catalog)
		}
		at += next + len(want)
	}
	if strings.Contains(catalog, "missing-one") {
		t.Errorf("a skill that is not installed is listed:\n%s", catalog)
	}
	// The box's skills are in its catalog, not among the general ones.
	overview := h.service.Overview()
	if !strings.Contains(overview, "- research: Research a question") || strings.Contains(overview, "doc-guide") {
		t.Errorf("the overview = %q, want the general skill alone", overview)
	}
}

// A catalog shows each description up to catalog.description_chars of
// the kernel's settings (300), cut at a word: a skill's, an ability's and
// an MCP tool's alike.
func TestACatalogCutsEachDescriptionAtTheSettingsLength(t *testing.T) {
	h := newHarness(t, nil)
	long := strings.TrimSpace(strings.Repeat("Converts documents between formats. ", 20))
	write(h.t, filepath.Join(h.layout.EtcBoxes(), "doc", BoxFile),
		"type: container\nimage: images:debian/13\ndescription: Build and convert documents\nskills: [doc-guide]\n")
	write(h.t, filepath.Join(h.layout.EtcBoxes(), "doc", "doc.yaml"),
		"name: doc\ndescription: "+long+"\ntransport: {kind: cli, commands: [pdfcraft-cli]}\neffects: {default: local}\n")
	write(h.t, filepath.Join(h.layout.EtcSkills(), "doc-guide", SkillFile), skillMD("doc-guide", long))
	h.instances.existing["doc"], h.instances.built["doc"] = true, true
	h.instances.run = func(string, ExecRequest) ExecOutput { return ExecOutput{Stdout: []byte(long)} }
	h.sync()

	catalog, err := h.service.Catalog("doc")
	if err != nil {
		t.Fatal(err)
	}
	cut := 0
	for _, line := range strings.Split(catalog, "\n") {
		if !strings.Contains(line, "Converts documents") {
			continue
		}
		description := line[strings.LastIndex(line, "}: ")+1:]
		description = description[strings.Index(description, ": ")+2:]
		if utf8.RuneCountInString(description) > 300 || !strings.HasSuffix(description, "Converts…") {
			t.Errorf("a description came %d characters, not cut at a word: %q", utf8.RuneCountInString(description), line)
		}
		cut++
	}
	if cut != 3 {
		t.Errorf("%d descriptions were cut, want the skill's, the ability's and the tool's:\n%s", cut, catalog)
	}
}

func TestTheRuntimeContractAddsSkillsButNeverChangesRootsPart(t *testing.T) {
	h := newHarness(t, nil)
	withDocBox(h)
	write(t, filepath.Join(h.layout.StateBoxes(), "doc", BoxFile), "description: Something else entirely\nskills: [doc-guide, tidy]\n")
	write(t, filepath.Join(h.layout.StateSkills(), "tidy", SkillFile), skillMD("tidy", "Tidy a document"))
	h.sync()

	box, _ := h.service.box("doc")
	if box.Contract.Description != "Build and convert documents" || strings.Join(box.Contract.Skills, ",") != "doc-guide,missing-one,tidy" {
		t.Errorf("contract = %+v, want root's description and root's skills, then the runtime one", box.Contract)
	}
	// A box of the agent's own takes its description from its
	// runtime folder.
	write(t, filepath.Join(h.layout.StateBoxes(), "gis", BoxFile), "type: container\nimage: images:debian/13\ndescription: Maps\n")
	h.service.Refresh(true)
	if gis, _ := h.service.box("gis"); gis.Contract.Description != "Maps" {
		t.Errorf("the agent's box = %+v", gis.Contract)
	}
}

func TestABoxThatHoldsSecretsTakesNoRuntimeContract(t *testing.T) {
	h := newHarness(t, nil)
	write(t, filepath.Join(h.layout.EtcBoxes(), "vault", BoxFile),
		"type: vm\nimage: images:debian/13\nsecrets: allowed\ndescription: Servers that log in\n")
	write(t, filepath.Join(h.layout.StateBoxes(), "vault", BoxFile), "skills: [planted]\n")
	h.service.Refresh(true)
	if vault, _ := h.service.box("vault"); vault.Contract.Description != "Servers that log in" || len(vault.Contract.Skills) != 0 {
		t.Errorf("contract = %+v", vault.Contract)
	}
}

func TestASkillInstalledIntoABoxJoinsItsSkills(t *testing.T) {
	h := newHarness(t, nil)
	withDocBox(h)
	report, err := h.install(InstallRequest{Kind: store.CapSkill, By: store.InstalledByAgent, Name: "tidy", Box: "doc",
		Content: skillMD("tidy", "Tidy a document")})
	if err != nil || report.Box != "doc" {
		t.Fatalf("install = %+v, %v", report, err)
	}
	catalog, _ := h.service.Catalog("doc")
	if !strings.Contains(catalog, "- tidy: Tidy a document") || strings.Contains(h.service.Overview(), "tidy") {
		t.Errorf("the skill did not join the box:\n%s", catalog)
	}
	// Root's file is untouched; the runtime one names the skill alone.
	root, _ := os.ReadFile(filepath.Join(h.layout.EtcBoxes(), "doc", BoxFile))
	if strings.Contains(string(root), "tidy") {
		t.Error("root's box.yaml was changed")
	}
	if box, _ := h.service.box("doc"); box.Spec.Type != InstanceContainer || box.Contract.Description != "Build and convert documents" {
		t.Errorf("box = %+v", box)
	}

	if _, err := h.install(InstallRequest{Kind: store.CapSkill, By: store.InstalledByAgent, Name: "lost", Box: "nowhere",
		Content: skillMD("lost", "Lost")}); err == nil || !strings.Contains(err.Error(), `there is no box "nowhere"`) {
		t.Errorf("a skill for a box that does not exist: %v", err)
	}
}

func TestUsingABoxsToolChecksItAndGuardsItByItsFullName(t *testing.T) {
	h := newHarness(t, nil)
	state := h.addHTTP("notes", "")

	if result := h.use("notes", "notes.echo", `{"text":"hello"}`); result.IsError || result.Text() != "echo: hello" {
		t.Errorf("echo = %q", result.Text())
	}
	calls, _ := h.audit.Calls(store.CallFilter{})
	if len(calls) != 1 || calls[0].Tool != "notes.echo" || calls[0].Effect != "read" {
		t.Errorf("audit = %+v, want the full name and its effect", calls)
	}

	// A mistake in the arguments comes back with the tool's schema.
	if result := h.use("notes", "notes.echo", `{}`); !result.IsError || !strings.Contains(result.Text(), `Its arguments: {"properties":{"text"`) {
		t.Errorf("bad arguments = %q", result.Text())
	}
	// An unknown tool, or one of another box, comes back with the
	// current catalog.
	for _, action := range []string{"notes.shout", "echo", "mail.echo"} {
		if result := h.use("notes", action, `{}`); !result.IsError || !strings.Contains(result.Text(), "Its catalog, as it is now:\n\n# The notes box") {
			t.Errorf("%s = %q", action, result.Text())
		}
	}
	if state.calls.Load() != 1 {
		t.Errorf("the server saw %d calls, want 1", state.calls.Load())
	}

	// A read-only job still uses only read tools.
	ctx := guard.WithOrigin(context.Background(), guard.Origin{TaskID: 2, ReadOnly: true})
	result, _ := h.service.Use(ctx, "notes", "notes.save_note", []byte(`{"text":"x"}`))
	if !result.IsError || !strings.Contains(result.Text(), "Blocked") {
		t.Errorf("a read-only job wrote: %q", result.Text())
	}
}

func TestABuiltinsToolTakesItsToolsAsActionsAndHasNoCatalog(t *testing.T) {
	h := newHarness(t, nil)
	if err := h.service.Register(&fakeBuiltin{name: "memory", description: "Remember facts"}); err != nil {
		t.Fatal(err)
	}
	if result := h.use("memory", "search", `{"query":"x"}`); result.Text() != "built-in answered search" {
		t.Errorf("search = %q", result.Text())
	}
	if result := h.use("memory", contract.CatalogAction, `{}`); !result.IsError || !strings.Contains(result.Text(), "its actions are search") {
		t.Errorf("catalog of a built-in = %q", result.Text())
	}
	var names []string
	for _, builtin := range h.service.Builtins() {
		names = append(names, builtin.Name())
	}
	if strings.Join(names, ",") != "abilities,memory" {
		t.Errorf("built-ins = %v", names)
	}
}

func TestACatalogsVersionChangesWithWhatItHoldsNotWithItsHealth(t *testing.T) {
	h := newHarness(t, nil)
	withDocBox(h)
	before := h.service.CatalogVersion("doc")
	if before == "" {
		t.Fatal("no version for an offered box")
	}
	h.service.mu.Lock()
	h.service.health["doc"] = &health{degradedSince: time.Now()}
	h.service.mu.Unlock()
	if catalog, _ := h.service.Catalog("doc"); !strings.Contains(catalog, "degraded") || h.service.CatalogVersion("doc") != before {
		t.Errorf("health changed the version, or is not shown:\n%s", catalog)
	}
	h.service.mu.Lock()
	delete(h.service.health, "doc")
	h.service.mu.Unlock()

	write(t, filepath.Join(h.layout.StateBoxes(), "doc", BoxFile), "skills: [research]\n")
	h.service.Refresh(true)
	if h.service.CatalogVersion("doc") == before {
		t.Error("a new skill did not change the version")
	}
	if err := h.service.SetEnabled("doc", false); err != nil {
		t.Fatal(err)
	}
	switchedOff := h.service.CatalogVersion("doc")
	if switchedOff == "" || switchedOff == before {
		t.Errorf("switching the ability off did not change the version (%q)", switchedOff)
	}
	if catalog, _ := h.service.Catalog("doc"); !strings.Contains(catalog, "None is installed in it now.") {
		t.Errorf("a box with nothing switched on:\n%s", catalog)
	}
	if h.service.CatalogVersion("nowhere") != "" {
		t.Error("a box that does not exist has a version")
	}
}

// Every box is a tool, with or without abilities; a block that
// runs in one of Claw's own boxes adds its part through a drop-in
// of root's, box.d/<block>.yaml: its description follows the
// box's own, headed by its name, and its skills join the box's.
func TestEveryBoxIsOfferedAndBlocksAddTheirPartThroughDropIns(t *testing.T) {
	h := newHarness(t, nil)
	write(t, filepath.Join(h.layout.EtcBoxes(), "vault", BoxFile),
		"type: vm\nimage: images:debian/13\nsecrets: allowed\ndescription: Servers that log in\nskills: []\n")
	write(t, filepath.Join(h.layout.EtcBoxes(), "vault", BoxParts, "inbox.yaml"), "description: read the inbox\nskills: [inbox-guide]\n")
	write(t, filepath.Join(h.layout.EtcBoxes(), "vault", BoxParts, "broken.yaml"), "description: planted\ntype: container\n")
	write(t, filepath.Join(h.layout.EtcSkills(), "inbox-guide", SkillFile), skillMD("inbox-guide", "Questions about the inbox"))
	h.service.Refresh(true)

	var names []string
	for _, box := range h.service.Boxes() {
		names = append(names, box.Name)
		if box.Name == "vault" && box.Description != "Servers that log in\nInbox: read the inbox" {
			t.Errorf("the vault tool's description = %q, want the box's, then the drop-in's line", box.Description)
		}
	}
	if !slices.Contains(names, "vault") || !slices.Contains(names, "default") {
		t.Errorf("boxes = %v, want every box, those without abilities included", names)
	}
	catalog, err := h.service.Catalog("vault")
	if err != nil || !strings.Contains(catalog, "Servers that log in\nInbox: read the inbox\n") || !strings.Contains(catalog, "- inbox-guide: Questions about the inbox") ||
		!strings.Contains(catalog, "None is installed in it now.") || strings.Contains(catalog, "planted") {
		t.Errorf("the vault catalog: %v\n%s", err, catalog)
	}
	if strings.Contains(h.service.Overview(), "inbox-guide") {
		t.Error("the block's skill is still among the general skills")
	}
	// A drop-in in the runtime folder is never read.
	write(t, filepath.Join(h.layout.StateBoxes(), "doc", BoxFile), "type: container\nimage: images:debian/13\ndescription: Docs\n")
	write(t, filepath.Join(h.layout.StateBoxes(), "doc", BoxParts, "sneaky.yaml"), "description: planted\nskills: [planted]\n")
	h.service.Refresh(true)
	if doc, _ := h.service.box("doc"); slices.Contains(doc.Contract.Skills, "planted") || strings.Contains(doc.Contract.FullDescription(), "planted") {
		t.Error("a drop-in in the runtime folder was used")
	}
}

// A module's skill is left out of the general skills while the module is
// in use, and hidden while it is off.
func TestAModulesSkillIsNotGeneralAndIsHiddenWhileItsModuleIsOff(t *testing.T) {
	h := newHarness(t, nil)
	inUse := true
	h.service.moduleSkills = func() map[string]bool { return map[string]bool{"using-notes": inUse} }
	write(t, filepath.Join(h.layout.EtcSkills(), "using-notes", SkillFile), skillMD("using-notes", "How to keep notes"))
	h.service.Refresh(true)

	if strings.Contains(h.service.Overview(), "using-notes") {
		t.Error("a module's skill is among the general skills")
	}
	if _, body, err := h.service.SkillText("using-notes"); err != nil || !strings.Contains(body, "Do the thing.") {
		t.Errorf("the skill of a module in use = %q, %v", body, err)
	}
	inUse = false
	if _, err := h.service.LoadSkill("using-notes"); err == nil {
		t.Error("the skill of a switched-off module can be loaded")
	}
}
