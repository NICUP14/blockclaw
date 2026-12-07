package abilities

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blockclaw/internal/paths"
)

// A recipe of root's and its steps find their files in the instance at
// $CLAW_SRC: copied in, root's and read-only to the agent user, before
// each script runs. What was installed at runtime gets none.
func TestRootsRecipeAndStepsGetTheirSourceFilesBeforeTheyRun(t *testing.T) {
	h := newHarness(t, nil)
	cad := filepath.Join(h.layout.EtcBoxes(), "cad")
	write(t, filepath.Join(cad, BoxFile), "type: container\nimage: images:debian/13\n")
	write(t, filepath.Join(cad, RecipeFile), "install-cad-studio\n")
	write(t, filepath.Join(cad, SourceFolder, "server", "main.py"), "print('cad')\n")
	write(t, filepath.Join(cad, SourceFolder, "run"), "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(cad, SourceFolder, "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(cad, RecipeSteps, "joinery.sh"), "install-joinery\n")
	write(t, filepath.Join(cad, RecipeSteps, "joinery", "package.json"), "{}\n")
	// A runtime step with a folder beside it: the agent's steps bring no files.
	write(t, filepath.Join(h.layout.StateBoxes(), "cad", RecipeSteps, "notes.sh"), "install-notes\n")
	write(t, filepath.Join(h.layout.StateBoxes(), "cad", RecipeSteps, "notes", "planted"), "x\n")
	h.service.Refresh(true)
	h.service.buildMissing(context.Background())

	if len(h.instances.pushed) != 2 {
		t.Fatalf("pushed %d folders, want the recipe's and the step's: %+v", len(h.instances.pushed), h.instances.pushed)
	}
	recipe, step := h.instances.pushed[0], h.instances.pushed[1]
	if recipe.dest != paths.InstanceSource || recipe.files["server/main.py"] != "print('cad')\n" ||
		recipe.modes["server/main.py"] != 0o644 || recipe.modes["run"] != 0o755 {
		t.Errorf("the recipe's files: %+v", recipe)
	}
	if step.dest != paths.InstanceSource+"/joinery" || step.files["package.json"] != "{}\n" || len(step.files) != 1 {
		t.Errorf("the step's files: %+v", step)
	}
	// Root's, writable by no one else.
	for _, want := range []string{"chown -R 0:0", "go-w"} {
		if !strings.Contains(pushScript, want) {
			t.Errorf("the copy does not make the files root's and read-only: lacks %q", want)
		}
	}

	// Each push comes before its script, and only root's scripts get a
	// $CLAW_SRC.
	log := strings.Join(h.instances.entries(), "\n")
	if first, second := strings.Index(log, "push cad "+paths.InstanceSource+"\n"), strings.Index(log, "push cad "+paths.InstanceSource+"/joinery"); first < 0 || second < first {
		t.Errorf("pushes out of order:\n%s", log)
	}
	sources := map[string]string{}
	for i, script := range h.instances.scripts {
		sources[strings.TrimSpace(script)] = h.instances.scriptSources[i]
	}
	if got := sources["install-cad-studio"]; got != paths.InstanceSource {
		t.Errorf("the recipe's CLAW_SRC = %q", got)
	}
	if got := sources["install-joinery"]; got != paths.InstanceSource+"/joinery" {
		t.Errorf("the step's CLAW_SRC = %q", got)
	}
	if got, ran := sources["install-notes"]; !ran || got != "" {
		t.Errorf("the runtime step ran %v with CLAW_SRC = %q, want none", ran, got)
	}
}

// An edit to a file a recipe installs from rebuilds the box, as an
// edit to the recipe does.
func TestAChangedSourceFileRebuildsTheBox(t *testing.T) {
	h := newHarness(t, nil)
	cad := filepath.Join(h.layout.EtcBoxes(), "cad")
	write(t, filepath.Join(cad, BoxFile), "type: container\nimage: images:debian/13\n")
	write(t, filepath.Join(cad, RecipeFile), "install-cad-studio\n")
	write(t, filepath.Join(cad, SourceFolder, "server.py"), "print(1)\n")
	write(t, filepath.Join(cad, RecipeSteps, "joinery.sh"), "install-joinery\n")
	write(t, filepath.Join(cad, RecipeSteps, "joinery", "lock.json"), "{}\n")
	h.service.Refresh(true)
	ctx := context.Background()
	h.service.buildMissing(ctx)

	for i, change := range []string{
		filepath.Join(cad, SourceFolder, "server.py"),
		filepath.Join(cad, SourceFolder, "new", "file.txt"),
		filepath.Join(cad, RecipeSteps, "joinery", "lock.json"),
	} {
		write(t, change, "changed\n")
		h.service.Refresh(true)
		h.service.buildMissing(ctx)
		if got := h.instances.logged("delete cad"); got != i+1 {
			t.Errorf("after %s changed the instance was deleted %d times, want %d", change, got, i+1)
		}
	}
	before := h.instances.logged("delete cad")
	h.service.Refresh(true)
	h.service.buildMissing(ctx)
	if h.instances.logged("delete cad") != before {
		t.Error("an instance built from the current files was rebuilt")
	}
}
