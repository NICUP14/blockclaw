package abilities

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A box removed by hand or by uninstalling a block leaves no
// instance running; one whose box is still there is never touched.
func TestTheInstanceOfARemovedBoxIsDeleted(t *testing.T) {
	h := newHarness(t, nil)
	write(t, filepath.Join(h.layout.EtcBoxes(), "cad", BoxFile), "type: container\nimage: images:debian/13\n")
	write(t, filepath.Join(h.layout.EtcBoxes(), "gis", BoxFile), "type: container\nimage: images:debian/13\n")
	// gis also has runtime additions.
	write(t, filepath.Join(h.layout.StateBoxes(), "gis", RecipeSteps, "joinery.sh"), "pip install joinery-tools\n")
	h.service.Refresh(true)
	ctx := context.Background()
	h.service.buildMissing(ctx)

	// An instance left from a box nobody has any more.
	h.instances.mu.Lock()
	h.instances.existing["old"] = true
	h.instances.mu.Unlock()
	h.service.buildMissing(ctx)
	if h.instances.logged("delete old") != 1 {
		t.Errorf("the orphaned instance was not deleted: %v", h.instances.entries())
	}

	// The block that shipped cad is uninstalled.
	os.RemoveAll(filepath.Join(h.layout.EtcBoxes(), "cad"))
	// gis loses its shipped folder but keeps its runtime one.
	os.RemoveAll(filepath.Join(h.layout.EtcBoxes(), "gis"))
	h.service.Refresh(true)
	h.service.buildMissing(ctx)
	if h.instances.logged("delete cad") != 1 {
		t.Errorf("the removed box's instance was not deleted: %v", h.instances.entries())
	}
	if h.instances.logged("delete gis") != 0 || !h.instances.existing["gis"] {
		t.Errorf("the instance of a box that still has a folder was touched: %v", h.instances.entries())
	}
	if !h.instances.existing["default"] {
		t.Error("the shell box's instance was deleted")
	}
}

// An instance built from an older recipe, steps or definition is rebuilt,
// like an interrupted build; the box's settings stay.
func TestAChangedRecipeRebuildsTheInstanceAndKeepsItsSettings(t *testing.T) {
	h := newHarness(t, nil)
	write(t, filepath.Join(h.layout.EtcBoxes(), "cad", BoxFile), "type: container\nimage: images:debian/13\n")
	write(t, filepath.Join(h.layout.EtcBoxes(), "cad", RecipeFile), "apt-get install --yes cad-studio\n")
	h.service.Refresh(true)
	ctx := context.Background()
	h.service.buildMissing(ctx)
	settings := filepath.Join(h.layout.BoxState("cad"), "preferences.json")
	write(t, settings, `{"units":"mm"}`)

	for i, change := range []struct {
		what string
		do   func()
	}{
		{"the recipe", func() {
			write(t, filepath.Join(h.layout.EtcBoxes(), "cad", RecipeFile), "apt-get install --yes cad-studio cad-extras\n")
		}},
		{"a runtime step", func() {
			write(t, filepath.Join(h.layout.StateBoxes(), "cad", RecipeSteps, "joinery.sh"), "pip install joinery-tools\n")
		}},
		{"the definition", func() {
			write(t, filepath.Join(h.layout.EtcBoxes(), "cad", BoxFile), "type: container\nimage: images:debian/13\nmemory: 4GiB\n")
		}},
	} {
		change.do()
		h.service.Refresh(true)
		h.service.buildMissing(ctx)
		if got := h.instances.logged("delete cad"); got != i+1 {
			t.Errorf("after a change to %s the instance was deleted %d times, want %d: %v", change.what, got, i+1, h.instances.entries())
		}
		if !h.instances.built["cad"] {
			t.Errorf("after a change to %s the instance was not built again", change.what)
		}
	}
	if data, err := os.ReadFile(settings); err != nil || !strings.Contains(string(data), "mm") {
		t.Errorf("the box's settings were lost: %q, %v", data, err)
	}

	// Nothing changed: nothing is rebuilt.
	before := h.instances.logged("delete cad")
	h.service.Refresh(true)
	h.service.buildMissing(ctx)
	if h.instances.logged("delete cad") != before {
		t.Error("an instance built from the current recipe was rebuilt")
	}
}

// A box.yaml the kernel cannot read (written by a newer Claw
// during an update) leaves the instance as it is: it is neither recreated
// on a guessed machine nor deleted, and a rebuild is refused until the
// file is fixed. Then it is built again as usual.
func TestABoxWhoseFileCannotBeReadKeepsItsInstance(t *testing.T) {
	h := newHarness(t, nil)
	file := filepath.Join(h.layout.EtcBoxes(), "cad", BoxFile)
	write(t, file, "type: container\nimage: images:debian/13\ninternet: true\n")
	h.service.Refresh(true)
	ctx := context.Background()
	h.service.buildMissing(ctx)
	if !h.instances.built["cad"] {
		t.Fatal("the box was not built at first")
	}

	write(t, file, "type: container\nimage: images:debian/13\ninternet: true\nfuture_key: yes\n")
	h.service.Refresh(true)
	h.service.buildMissing(ctx)
	if got := h.instances.logged("delete cad"); got != 0 || !h.instances.existing["cad"] {
		t.Errorf("the instance of a box whose file cannot be read was deleted %d times: %v", got, h.instances.entries())
	}
	if err := h.service.Rebuild(ctx, "cad", false); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Errorf("a rebuild was not refused: %v", err)
	}
	if got := h.instances.logged("delete cad"); got != 0 {
		t.Errorf("the refused rebuild deleted the instance: %v", h.instances.entries())
	}

	write(t, file, "type: container\nimage: images:debian/13\ninternet: true\n")
	h.service.Refresh(true)
	h.service.buildMissing(ctx)
	if !h.instances.existing["cad"] || !h.instances.built["cad"] {
		t.Errorf("the box was not usable again once its file was fixed: %v", h.instances.entries())
	}
}

// A new instance carries a mark until its box is built (Instances.Finished),
// and the build takes it off before it writes the built mark: an instance
// is never both, so one stopped in between is unfinished and is made
// afresh, with no one's help.
func TestABuildEndsTheBuildingMarkBeforeItMarksTheBoxBuilt(t *testing.T) {
	h := newHarness(t, nil)
	write(t, filepath.Join(h.layout.EtcBoxes(), "cad", BoxFile), "type: container\nimage: images:debian/13\n")
	h.service.Refresh(true)
	h.service.buildMissing(context.Background())
	if !h.instances.built["cad"] || h.instances.logged("finished cad") != 1 || h.instances.logged("finished cad after its built mark") != 0 {
		t.Errorf("the build did not end the building mark once, before the built mark: %v", h.instances.entries())
	}
}
