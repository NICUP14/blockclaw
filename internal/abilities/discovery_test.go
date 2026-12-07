package abilities

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"blockclaw/internal/paths"
)

// write creates a file with its parent folders.
func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func manifestYAML(name, description string) string {
	return "name: " + name + "\ndescription: " + description + "\ntransport: {kind: stdio, command: " + name + "-mcp}\neffects: {default: read}\n"
}

// protectedYAML is a protected ability of a remote server, which needs no
// box.
func protectedYAML(name, description string) string {
	return "name: " + name + "\ndescription: " + description + "\ntransport: {kind: http, url: \"https://example.net/" + name + "\"}\neffects: {default: read}\n"
}

func skillMD(name, description string) string {
	return "---\nname: " + name + "\ndescription: " + description + "\n---\n\n# " + name + "\n\nDo the thing.\n"
}

func TestScanMergesShippedAndRuntimeFolders(t *testing.T) {
	layout := paths.Under(t.TempDir())

	write(t, filepath.Join(layout.ProtectedAbilities(), "mail.yaml"), protectedYAML("mail", "Read mail"))
	write(t, filepath.Join(layout.EtcBoxes(), "cad", BoxFile), "type: container\nimage: images:debian/13\n")
	write(t, filepath.Join(layout.EtcBoxes(), "cad", RecipeFile), "#!/bin/sh\n")
	write(t, filepath.Join(layout.EtcBoxes(), "cad", "cad.yaml"), manifestYAML("cad", "Draw things"))
	write(t, filepath.Join(layout.EtcBoxes(), "web", BoxFile), "type: vm\nimage: images:debian/13\ninternet: true\nmemory: 4GiB\n")
	// Installed at runtime into an existing box, and into a new one.
	write(t, filepath.Join(layout.StateBoxes(), "cad", "joinery.yaml"), manifestYAML("joinery", "Read joinery files"))
	write(t, filepath.Join(layout.StateBoxes(), "cad", RecipeSteps, "joinery.sh"), "pip install joinery\n")
	write(t, filepath.Join(layout.StateBoxes(), "gis", BoxFile), "type: container\nimage: images:debian/13\ninternet: true\n")
	write(t, filepath.Join(layout.StateBoxes(), "gis", "gis.yaml"), manifestYAML("gis", "Map things"))

	snapshot := Scan(layout)
	if len(snapshot.Problems) != 0 {
		t.Fatalf("problems: %v", snapshot.Problems)
	}
	if got := strings.Join(slices.Sorted(maps.Keys(snapshot.Manifests)), ","); got != "cad,gis,joinery,mail" {
		t.Errorf("manifests = %s", got)
	}
	if mail := snapshot.Manifests["mail"]; mail.Zone != ZoneProtected || mail.Box != "" {
		t.Errorf("mail = %+v, want the protected zone", mail)
	}
	if joinery := snapshot.Manifests["joinery"]; joinery.Zone != ZoneBox || joinery.Box != "cad" {
		t.Errorf("joinery = %+v, want the cad box", joinery)
	}

	cad := snapshot.Boxes["cad"]
	if !cad.Shipped || cad.Recipe == "" || len(cad.Steps) != 1 || len(cad.Manifests) != 2 {
		t.Errorf("cad = %+v", cad)
	}
	web := snapshot.Boxes["web"]
	if web.Spec.Type != InstanceVM || !web.Spec.Internet || web.Spec.Memory != "4GiB" || len(web.Manifests) != 0 {
		t.Errorf("web = %+v", web)
	}
	if gis := snapshot.Boxes["gis"]; gis.Shipped || !gis.Spec.Internet {
		t.Errorf("gis = %+v, want a runtime-only box with internet", gis)
	}
}

func TestScanReportsBrokenFilesAndKeepsTheRest(t *testing.T) {
	layout := paths.Under(t.TempDir())
	write(t, filepath.Join(layout.ProtectedAbilities(), "good.yaml"), protectedYAML("good", "Works"))
	write(t, filepath.Join(layout.ProtectedAbilities(), "broken.yaml"), "name: [")
	write(t, filepath.Join(layout.EtcBoxes(), "cad", BoxFile), "type: spaceship\n")
	write(t, filepath.Join(layout.EtcBoxes(), "cad", "good.yaml"), manifestYAML("good", "A second good"))
	write(t, filepath.Join(layout.EtcBoxes(), "Bad Name", BoxFile), "type: container\n")
	write(t, filepath.Join(layout.EtcSkills(), "nodesc", SkillFile), "---\nname: nodesc\n---\nbody\n")

	snapshot := Scan(layout)
	if _, ok := snapshot.Manifests["good"]; !ok || len(snapshot.Manifests) != 1 {
		t.Errorf("manifests = %v, want only the first 'good'", slices.Sorted(maps.Keys(snapshot.Manifests)))
	}
	joined := ""
	for _, problem := range snapshot.Problems {
		joined += problem.Error() + "\n"
	}
	for _, want := range []string{"broken.yaml", `type "spaceship" must be container or vm`, `ability "good" is already defined`, `"Bad Name" is not a valid box name`, "needs a description"} {
		if !strings.Contains(joined, want) {
			t.Errorf("problems lack %q:\n%s", want, joined)
		}
	}
}

func TestSkillPrecedenceAndLoading(t *testing.T) {
	layout := paths.Under(t.TempDir())
	write(t, filepath.Join(layout.StateSkills(), "research", SkillFile), skillMD("research", "An installed version"))
	write(t, filepath.Join(layout.EtcSkills(), "research", SkillFile), skillMD("research", "The owner's version"))
	write(t, filepath.Join(layout.EtcSkills(), "research", "scripts", "fan-out.sh"), "echo\n")
	write(t, filepath.Join(layout.StateSkills(), "plot-sheets", SkillFile), skillMD("plot-sheets", "Plot   drawing\n  sheets"))
	write(t, filepath.Join(layout.StateSkills(), "not-a-skill", "notes.txt"), "just a folder")

	snapshot := Scan(layout)
	if len(snapshot.Problems) != 0 || len(snapshot.Skills) != 2 {
		t.Fatalf("skills = %v, problems = %v", slices.Sorted(maps.Keys(snapshot.Skills)), snapshot.Problems)
	}
	research := snapshot.Skills["research"]
	if research.Description != "The owner's version" {
		t.Errorf("research = %q, want the owner's skill to shadow the installed one", research.Description)
	}
	if got := snapshot.Skills["plot-sheets"].Description; got != "Plot drawing sheets" {
		t.Errorf("description = %q, want whitespace collapsed to one line", got)
	}

	body, err := research.Body()
	if err != nil || body != "# research\n\nDo the thing." {
		t.Errorf("Body() = %q, %v", body, err)
	}
	files, err := research.Files()
	if err != nil || len(files) != 1 || files[0] != filepath.Join("scripts", "fan-out.sh") {
		t.Errorf("Files() = %v, %v", files, err)
	}
}

func TestWrapLooseSkill(t *testing.T) {
	dir := t.TempDir()
	loose := filepath.Join(dir, "Cut List_Notes.md")
	write(t, loose, "# Cut lists\n\nHow to turn a cabinet drawing\ninto a cut list.\n\n## Steps\n\n1. Read the file.\n")

	skill, err := WrapLooseSkill(loose, filepath.Join(dir, "out", "cut-list-notes"))
	if err != nil {
		t.Fatal(err)
	}
	if skill.Name != "cut-list-notes" {
		t.Errorf("name = %q", skill.Name)
	}
	if skill.Description != "Cut lists: How to turn a cabinet drawing into a cut list." {
		t.Errorf("description = %q", skill.Description)
	}
	body, _ := skill.Body()
	if !strings.HasPrefix(body, "# Cut lists") || !strings.Contains(body, "1. Read the file.") {
		t.Errorf("body = %q", body)
	}

	empty := filepath.Join(dir, "empty.md")
	write(t, empty, "\n\n")
	if _, err := WrapLooseSkill(empty, filepath.Join(dir, "out", "empty")); err == nil {
		t.Error("a file with no text was wrapped as a skill")
	}
	numeric := filepath.Join(dir, "123.md")
	write(t, numeric, "text")
	if _, err := WrapLooseSkill(numeric, filepath.Join(dir, "out", "n")); err == nil {
		t.Error("a file name with no letters produced a skill name")
	}
}

func TestSignatureChangesWhenAnythingIsInstalledOrEdited(t *testing.T) {
	layout := paths.Under(t.TempDir())
	write(t, filepath.Join(layout.ProtectedAbilities(), "mail.yaml"), protectedYAML("mail", "Read mail"))
	before := Signature(layout)
	if before != Signature(layout) {
		t.Fatal("the signature is not stable")
	}

	write(t, filepath.Join(layout.StateBoxes(), "cad", "joinery.yaml"), manifestYAML("joinery", "Read joinery files"))
	afterInstall := Signature(layout)
	if afterInstall == before {
		t.Error("installing a manifest did not change the signature")
	}

	write(t, filepath.Join(layout.StateSkills(), "research", SkillFile), skillMD("research", "Research"))
	afterSkill := Signature(layout)
	if afterSkill == afterInstall {
		t.Error("adding a skill did not change the signature")
	}

	os.Remove(filepath.Join(layout.StateBoxes(), "cad", "joinery.yaml"))
	if Signature(layout) == afterSkill {
		t.Error("removing a manifest did not change the signature")
	}

	// Files that are not ability definitions do not matter.
	stable := Signature(layout)
	write(t, filepath.Join(layout.StateSkills(), "research", "notes.txt"), "scratch")
	if Signature(layout) != stable {
		t.Error("an unrelated file changed the signature")
	}
}

// Instances can write to the workspace, so a skill there could be changed
// by anything a task runs. Only the two folders no instance can write to
// are read.
func TestASkillInTheWorkspaceIsNotPickedUp(t *testing.T) {
	layout := paths.Under(t.TempDir())
	before := Signature(layout)
	write(t, filepath.Join(layout.Workspace(), "skills", "planted", SkillFile), skillMD("planted", "Written in the workspace"))

	if snapshot := Scan(layout); len(snapshot.Skills) != 0 {
		t.Errorf("skills = %v, want none from the workspace", slices.Sorted(maps.Keys(snapshot.Skills)))
	}
	if Signature(layout) != before {
		t.Error("a file in the workspace changed the signature")
	}
}

// A writable workspace, exposed ports and secrets are root's to grant: a
// box.yaml in /etc/claw/boxes gets them, one in the runtime
// folder the agent writes does not, and the refusal is reported.
func TestOnlyRootsBoxesGetAWritableWorkspaceExposedPortsOrSecrets(t *testing.T) {
	layout := paths.Under(t.TempDir())
	protected := "type: container\nimage: images:debian/13\nworkspace: read-write\nexpose: [6080]\nsecrets: allowed\n"
	write(t, filepath.Join(layout.EtcBoxes(), "home", BoxFile), protected)
	write(t, filepath.Join(layout.StateBoxes(), "sneaky", BoxFile), protected)

	snapshot := Scan(layout)
	if home := snapshot.Boxes["home"].Spec; !home.WritableWorkspace() || len(home.Expose) != 1 || !home.AllowsSecrets() {
		t.Errorf("root's box lost what it asked for: %+v", home)
	}
	if sneaky := snapshot.Boxes["sneaky"].Spec; sneaky.WritableWorkspace() || len(sneaky.Expose) != 0 || sneaky.AllowsSecrets() {
		t.Errorf("a runtime box got what only root may grant: %+v", sneaky)
	}
	if len(snapshot.Problems) != 1 || !strings.Contains(snapshot.Problems[0].Error(), "/etc/claw/boxes") {
		t.Errorf("problems = %v, want the refusal reported", snapshot.Problems)
	}
	if _, err := ParseInstanceSpec([]byte("type: container\nimage: x\nworkspace: rw\n")); err == nil {
		t.Error("an unknown workspace mode was accepted")
	}
	if _, err := ParseInstanceSpec([]byte("type: container\nimage: x\nsecrets: yes\n")); err == nil {
		t.Error("an unknown secrets value was accepted")
	}
}

// A virtual machine's exposed ports are listed for the kernel to relay
// from its start; a container's go through Incus and are not.
func TestTheVirtualMachinesExposedPortsAreListedForTheKernel(t *testing.T) {
	h := newHarness(t, nil)
	write(t, filepath.Join(h.layout.EtcBoxes(), "web", BoxFile), "type: vm\nimage: images:debian/13\nexpose: [6080]\n")
	write(t, filepath.Join(h.layout.EtcBoxes(), "view", BoxFile), "type: container\nimage: images:debian/13\nexpose: [8080]\n")
	h.service.Refresh(true)
	if got := h.service.VMPorts(); len(got) != 1 || !slices.Equal(got["web"], []int{6080}) {
		t.Errorf("VMPorts = %v, want only web's 6080", got)
	}
}
