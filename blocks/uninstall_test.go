package blocks

// The tests of blocks/install's receipt and of blocks/uninstall. Both
// scripts write to /etc/claw, /var/lib/claw and /home/claw as root, so
// each run happens in a user and mount namespace of its own (unshare
// -rm), with those three folders replaced by temporary ones: nothing
// outside the test's folder is touched. -short, a machine without them,
// or one without user namespaces skips these tests, as deploy_test.go's.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The claw the scripts call back for every step of a receipt, built once
// from this tree for the rehearsals that need it.
var (
	clawOnce  sync.Once
	clawBuilt string
	clawErr   error
	clawDir   string
)

func TestMain(m *testing.M) {
	code := m.Run()
	if clawDir != "" {
		os.RemoveAll(clawDir)
	}
	os.Exit(code)
}

func realClaw(t *testing.T) string {
	t.Helper()
	clawOnce.Do(func() {
		if clawDir, clawErr = os.MkdirTemp("", "claw-receipt-"); clawErr != nil {
			return
		}
		clawBuilt = filepath.Join(clawDir, "claw")
		build := exec.Command("go", "build", "-o", clawBuilt, "../cmd/claw")
		build.Env = append(os.Environ(), "CGO_ENABLED=0")
		if output, err := build.CombinedOutput(); err != nil {
			clawErr = fmt.Errorf("building claw: %v\n%s", err, output)
		}
	})
	if clawErr != nil {
		t.Fatal(clawErr)
	}
	return clawBuilt
}

// host is one rehearsal: a copy of the scripts, a block to install, and
// the three folders the scripts see as /etc/claw, /var/lib/claw and
// /home/claw.
type host struct {
	t                      *testing.T
	repo, etc, state, home string
	shims                  string
}

func newHost(t *testing.T) *host {
	t.Helper()
	if testing.Short() {
		t.Skip("skipped by -short: it needs a user namespace and mounts over /etc/claw, /var/lib/claw and /home/claw")
	}
	for _, dir := range []string{"/etc/claw", "/var/lib/claw", "/home/claw"} {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Skipf("the scripts write to %s, which this machine lacks to stand a temporary folder in for", dir)
		}
	}
	if err := exec.Command("unshare", "-rm", "true").Run(); err != nil {
		t.Skipf("no user namespaces here (unshare -rm: %v)", err)
	}
	root := t.TempDir()
	h := &host{t: t, repo: filepath.Join(root, "repo"), etc: filepath.Join(root, "etc"), state: filepath.Join(root, "state"),
		home: filepath.Join(root, "home"), shims: filepath.Join(root, "shims")}
	for _, script := range []string{"install", "uninstall"} {
		h.write(filepath.Join(h.repo, "blocks", script), string(read(t, script)))
		os.Chmod(filepath.Join(h.repo, "blocks", script), 0o755)
	}
	h.write(filepath.Join(h.repo, "tools", "log.sh"), string(read(t, filepath.Join("..", "tools", "log.sh"))))
	// Claw's protected box, in the repository and as bootstrap installs it.
	protected := "type: container\nimage: images:debian/13\nsecrets: allowed\n"
	h.write(filepath.Join(h.repo, "boxes", "protected", "box.yaml"), protected)
	h.write(filepath.Join(h.etc, "boxes", "protected", "box.yaml"), protected)
	// What blocks/install asks of claw: the manifest, put in place, and
	// a request for each secret its secrets.yaml asks for, filed as root.
	// Every step of the receipt is the real claw's (claw receipt).
	h.write(filepath.Join(h.shims, "claw"), `#!/bin/sh
case "$1" in
receipt) exec "$REAL_CLAW" "$@" ;;
abilities)
	name=$(sed -n 's/^name:[[:space:]]*//p' "$4")
	mkdir -p /etc/claw/abilities && cp "$4" /etc/claw/abilities/"$name".yaml ;;
secret)
	mkdir -p /var/lib/claw/secret-requests
	for name in $(sed -n 's/^- name:[[:space:]]*//p' "$4"); do
		echo "$4" >/var/lib/claw/secret-requests/"$name"
		echo "Requested $name"
	done ;;
esac
`)
	os.Chmod(filepath.Join(h.shims, "claw"), 0o755)
	for _, dir := range []string{h.state, filepath.Join(h.home, ".claw", "state"), filepath.Join(h.home, ".claw", "share")} {
		os.MkdirAll(dir, 0o755)
	}
	os.Chmod(h.state, 0o700)
	h.sampleBlocks()
	return h
}

func (h *host) write(path, content string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// sampleBlocks writes two blocks: notes, a protected ability with a step
// in Claw's protected box, a secret, a guide and two jobs; and atlas,
// with a box of its own and a skill.
func (h *host) sampleBlocks() {
	notes := filepath.Join(h.repo, "blocks", "notes")
	h.write(filepath.Join(notes, "ability.yaml"), "name: notes\ndescription: Notes\nbox: protected\nsecrets:\n  - notes_token # its account\n"+
		"transport: {kind: stdio, command: /opt/notes/notes}\n")
	h.write(filepath.Join(notes, "box.yaml"), "description: notes\nskills: [notes-guide]\n")
	h.write(filepath.Join(notes, "secrets.yaml"), "- name: notes_token\n  target: start:notes\n  about: Its account's token\n")
	h.write(filepath.Join(notes, "install.sh"), "cp -r \"$CLAW_STEP_FILES\" /opt/notes\n")
	h.write(filepath.Join(notes, "src", "notes"), "a server\n")
	h.write(filepath.Join(notes, "skills", "notes-guide", "SKILL.md"), "---\nname: notes-guide\ndescription: The guide\n---\n")
	h.write(filepath.Join(notes, "jobs", "notes-daily.yaml"), "name: notes-daily\n")
	h.write(filepath.Join(notes, "jobs", "notes-weekly.yaml"), "name: notes-weekly\n")

	atlas := filepath.Join(h.repo, "blocks", "atlas")
	h.write(filepath.Join(atlas, "box", "box.yaml"), "type: container\nimage: images:debian/13\n")
	h.write(filepath.Join(atlas, "box", "recipe.sh"), "true\n")
	h.write(filepath.Join(atlas, "skills", "atlas-guide", "SKILL.md"), "---\nname: atlas-guide\ndescription: The guide\n---\n")
}

// run runs a script of the repository's blocks/ as root of its own
// namespace, and returns what it printed and whether it succeeded.
func (h *host) run(script string, args ...string) (string, bool) {
	h.t.Helper()
	binds := `set -e
mount --bind "$ETC" /etc/claw
mount --bind "$STATE" /var/lib/claw
mount --bind "$HOME_" /home/claw
exec "$@"`
	command := exec.Command("unshare", append([]string{"-rm", "bash", "-c", binds, "_", filepath.Join(h.repo, "blocks", script)}, args...)...)
	command.Env = append(os.Environ(), "ETC="+h.etc, "STATE="+h.state, "HOME_="+h.home, "PATH="+h.shims+":"+os.Getenv("PATH"),
		"REAL_CLAW="+realClaw(h.t), "CLAW=")
	command.Env = append(command.Env, "SUDO_USER=")
	output, err := command.CombinedOutput()
	return string(output), err == nil
}

func (h *host) mustRun(script string, args ...string) string {
	h.t.Helper()
	output, ok := h.run(script, args...)
	if !ok {
		h.t.Fatalf("%s %v failed:\n%s", script, args, output)
	}
	return output
}

// on is a path as the scripts see it, here.
func (h *host) on(path string) string {
	for prefix, dir := range map[string]string{"/etc/claw": h.etc, "/var/lib/claw": h.state, "/home/claw": h.home} {
		if rest, ok := strings.CutPrefix(path, prefix); ok {
			return filepath.Join(dir, rest)
		}
	}
	h.t.Fatalf("%s is not under a folder the scripts see", path)
	return ""
}

func (h *host) has(path string) bool {
	_, err := os.Lstat(h.on(path))
	return err == nil
}

func (h *host) receipt(name string) string {
	h.t.Helper()
	return string(read(h.t, h.on("/var/lib/claw/blocks/"+name+".installed")))
}

func wantLines(t *testing.T, text string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains(text, line) {
			t.Errorf("lacks %q:\n%s", line, text)
		}
	}
}

func TestTheInstallerWritesAReceiptOfWhatItPlaced(t *testing.T) {
	h := newHost(t)
	h.mustRun("install", "notes")
	h.mustRun("install", "atlas")

	notes := h.receipt("notes")
	wantLines(t, notes,
		"step\t/etc/claw/boxes/protected/recipe.d/notes.sh\n",
		"step-files\t/etc/claw/boxes/protected/recipe.d/notes\n",
		"box-part\t/etc/claw/boxes/protected/box.d/notes.yaml\n",
		"skill\t/etc/claw/skills/notes-guide\n",
		"job\t/etc/claw/jobs/notes-daily.yaml\t",
		"job\t/etc/claw/jobs/notes-weekly.yaml\t",
		"ability\t/etc/claw/abilities/notes.yaml\t",
		"secret\tnotes_token\n")
	wantLines(t, h.receipt("atlas"), "box\t/etc/claw/boxes/atlas\n", "skill\t/etc/claw/skills/atlas-guide\n")
	// The secret its ability names and its secrets.yaml asks for is
	// listed once, and asked for.
	if count := strings.Count(notes, "secret\tnotes_token\n"); count != 1 {
		t.Errorf("the receipt lists notes_token %d times, want once:\n%s", count, notes)
	}
	if !h.has("/var/lib/claw/secret-requests/notes_token") {
		t.Error("the installer filed no request for the secret its secrets.yaml asks for")
	}

	// Root's alone.
	if info, _ := os.Stat(h.on("/var/lib/claw/blocks")); info.Mode().Perm() != 0o700 {
		t.Errorf("the receipts' folder is %o, want 700", info.Mode().Perm())
	}
	if info, _ := os.Stat(h.on("/var/lib/claw/blocks/notes.installed")); info.Mode().Perm() != 0o600 {
		t.Errorf("a receipt is %o, want 600", info.Mode().Perm())
	}
}

func TestAJobTheInstallerKeptIsInTheReceiptAsKept(t *testing.T) {
	h := newHost(t)
	h.write(h.on("/etc/claw/jobs/notes-daily.yaml"), "name: notes-daily\n# mine\n")
	h.write(h.on("/etc/claw/jobs/notes-weekly.yaml"), "")
	h.mustRun("install", "notes")
	wantLines(t, h.receipt("notes"), "kept-job\t/etc/claw/jobs/notes-daily.yaml\n", "kept-job\t/etc/claw/jobs/notes-weekly.yaml\n")
}

func TestReinstallingRemovesWhatTheBlockNoLongerShips(t *testing.T) {
	h := newHost(t)
	h.mustRun("install", "notes")
	// The owner edits one job; the next version ships neither job, nor
	// the step's files.
	h.write(h.on("/etc/claw/jobs/notes-weekly.yaml"), "name: notes-weekly\n# mine\n")
	notes := filepath.Join(h.repo, "blocks", "notes")
	os.RemoveAll(filepath.Join(notes, "jobs"))
	os.RemoveAll(filepath.Join(notes, "src"))

	output := h.mustRun("install", "notes")
	wantLines(t, output, "removed  job /etc/claw/jobs/notes-daily.yaml", "kept     job /etc/claw/jobs/notes-weekly.yaml: yours differs")
	if h.has("/etc/claw/jobs/notes-daily.yaml") || h.has("/etc/claw/boxes/protected/recipe.d/notes") {
		t.Error("what the block no longer ships is still in place")
	}
	if !h.has("/etc/claw/jobs/notes-weekly.yaml") || !h.has("/etc/claw/abilities/notes.yaml") || !h.has("/etc/claw/skills/notes-guide") {
		t.Error("the reinstall removed what it should have kept")
	}
	if receipt := h.receipt("notes"); strings.Contains(receipt, "jobs/") || strings.Contains(receipt, "step-files") {
		t.Errorf("the new receipt still lists what is gone:\n%s", receipt)
	}
}

func TestUninstallRemovesOnlyWhatTheReceiptListsAndKeepsTheOwners(t *testing.T) {
	h := newHost(t)
	h.mustRun("install", "notes")
	h.mustRun("install", "atlas")
	h.write(h.on("/etc/claw/jobs/notes-weekly.yaml"), "") // switched off since
	h.write(h.on("/etc/claw/jobs/other.yaml"), "name: other\n")
	h.write(h.on("/etc/claw/skills/mine/SKILL.md"), "mine\n")

	output := h.mustRun("uninstall", "notes")
	for _, gone := range []string{"/etc/claw/abilities/notes.yaml", "/etc/claw/boxes/protected/recipe.d/notes.sh",
		"/etc/claw/boxes/protected/recipe.d/notes", "/etc/claw/boxes/protected/box.d/notes.yaml",
		"/etc/claw/skills/notes-guide", "/etc/claw/jobs/notes-daily.yaml", "/var/lib/claw/blocks/notes.installed",
		"/var/lib/claw/secret-requests/notes_token"} {
		if h.has(gone) {
			t.Errorf("%s is still there", gone)
		}
	}
	for _, kept := range []string{"/etc/claw/jobs/notes-weekly.yaml", "/etc/claw/jobs/other.yaml", "/etc/claw/skills/mine",
		"/etc/claw/boxes/protected/box.yaml", "/etc/claw/boxes/atlas", "/etc/claw/skills/atlas-guide", "/var/lib/claw/blocks/atlas.installed"} {
		if !h.has(kept) {
			t.Errorf("%s was removed", kept)
		}
	}
	wantLines(t, output,
		"kept     job /etc/claw/jobs/notes-weekly.yaml: yours differs",
		"removed  the request for notes_token",
		"sudo claw secret remove notes_token",
		"It rebuilds the protected box without the block's step",
		"blocks/uninstall: notes uninstalled, every step ok")
}

func TestUninstallKeepsTheBlocksDataUnlessPurged(t *testing.T) {
	h := newHost(t)
	state, share := "/home/claw/.claw/state/atlas", "/home/claw/.claw/share/atlas"
	h.mustRun("install", "atlas")
	h.write(h.on(state+"/profile"), "logins")
	h.write(h.on(share+"/export.pdf"), "pdf")

	output := h.mustRun("uninstall", "atlas")
	if h.has("/etc/claw/boxes/atlas") || !h.has(state+"/profile") || !h.has(share+"/export.pdf") {
		t.Errorf("without --purge the box goes and its data stays:\n%s", output)
	}
	wantLines(t, output, "kept     data "+state, "It deletes the instance of the atlas box")

	h.mustRun("install", "atlas")
	output = h.mustRun("uninstall", "atlas", "--purge")
	if h.has(state) || h.has(share) {
		t.Errorf("--purge left the data:\n%s", output)
	}
}

func TestUninstallDryRunChangesNothing(t *testing.T) {
	h := newHost(t)
	h.mustRun("install", "notes")
	before := h.receipt("notes")
	output := h.mustRun("uninstall", "notes", "--dry-run", "--purge")
	wantLines(t, output, "would    remove ability /etc/claw/abilities/notes.yaml", "dry run: nothing was changed")
	if !h.has("/etc/claw/abilities/notes.yaml") || !h.has("/etc/claw/skills/notes-guide") || h.receipt("notes") != before {
		t.Error("a dry run changed something")
	}
}

func TestUninstallWithoutAReceiptRefuses(t *testing.T) {
	h := newHost(t)
	h.write(h.on("/etc/claw/skills/notes-guide/SKILL.md"), "installed before receipts\n")
	output, ok := h.run("uninstall", "notes")
	if ok || !strings.Contains(output, "run sudo claw install notes once, then this again") {
		t.Errorf("uninstall without a receipt: ok=%v\n%s", ok, output)
	}
	if !h.has("/etc/claw/skills/notes-guide") {
		t.Error("it removed something without a receipt")
	}
}

func TestUninstallRefusesAReceiptThatNamesWhatInstallNeverWrites(t *testing.T) {
	h := newHost(t)
	h.mustRun("install", "atlas")
	h.write(h.on("/home/claw/precious"), "keep")
	for _, entry := range []string{"skill\t/home/claw/precious", "skill\t/etc/claw/skills/../../../home/claw/precious", "job\t/etc/claw/jobs/../config.yaml"} {
		path := h.on("/var/lib/claw/blocks/atlas.installed")
		os.WriteFile(path, []byte("box\t/etc/claw/boxes/atlas\n"+entry+"\n"), 0o600)
		if output, ok := h.run("uninstall", "atlas"); ok || !strings.Contains(output, "is not something blocks/install writes") {
			t.Errorf("a receipt with %q: ok=%v\n%s", entry, ok, output)
		}
		if !h.has("/etc/claw/boxes/atlas") || !h.has("/home/claw/precious") {
			t.Fatalf("a receipt with %q removed something", entry)
		}
	}
}

// A skill, a job or an ability belongs to one block: a second block that
// ships one of the same name is refused before it installs anything, so
// that uninstalling one never takes the other's. Reinstalling the block
// that owns it is not a conflict.
func TestTheInstallerRefusesANameAnotherBlockOwns(t *testing.T) {
	h := newHost(t)
	h.mustRun("install", "notes")
	h.mustRun("install", "notes")

	for part, file := range map[string]string{
		"skill notes-guide": filepath.Join("skills", "notes-guide", "SKILL.md"),
		"job notes-daily":   filepath.Join("jobs", "notes-daily.yaml"),
	} {
		other := filepath.Join(h.repo, "blocks", "jotter")
		os.RemoveAll(other)
		h.write(filepath.Join(other, "skills", "jotter-guide", "SKILL.md"), "---\nname: jotter-guide\ndescription: The guide\n---\n")
		h.write(filepath.Join(other, file), "theirs\n")
		output, ok := h.run("install", "jotter")
		if ok || !strings.Contains(output, "Cannot install jotter: its "+part+" is the block notes's") ||
			!strings.Contains(output, "sudo claw uninstall notes") {
			t.Errorf("a second block with the %s: ok=%v\n%s", part, ok, output)
		}
		if h.has("/etc/claw/skills/jotter-guide") || h.has("/var/lib/claw/blocks/jotter.installed") {
			t.Errorf("the refused block installed something")
		}
	}
	if !strings.Contains(string(read(t, h.on("/etc/claw/skills/notes-guide/SKILL.md"))), "The guide") {
		t.Error("the owning block's skill was replaced")
	}
}

// Claw's own skills and boxes are bootstrap's: a block that ships a skill
// named like one of Claw's, or a box/ named like one of Claw's boxes, is
// refused before it installs anything, and Claw's stays as it was.
func TestTheInstallerRefusesClawsOwnSkillAndBoxNames(t *testing.T) {
	h := newHost(t)
	// One of Claw's own skills, in the repository and as bootstrap
	// installs it.
	claws := "---\nname: using-jobs\ndescription: Claw's own\n---\n"
	h.write(filepath.Join(h.repo, "etc", "skills", "using-jobs", "SKILL.md"), claws)
	h.write(h.on("/etc/claw/skills/using-jobs/SKILL.md"), claws)

	skill := filepath.Join(h.repo, "blocks", "jotter")
	h.write(filepath.Join(skill, "skills", "jotter-guide", "SKILL.md"), "---\nname: jotter-guide\ndescription: The guide\n---\n")
	h.write(filepath.Join(skill, "skills", "using-jobs", "SKILL.md"), "---\nname: using-jobs\ndescription: Theirs\n---\n")
	output, ok := h.run("install", "jotter")
	if ok || !strings.Contains(output, "Cannot install jotter: its skill using-jobs is named like one of Claw's own skills (/etc/claw/skills/using-jobs)") {
		t.Errorf("a block with a skill named like Claw's: ok=%v\n%s", ok, output)
	}
	if h.has("/etc/claw/skills/jotter-guide") || h.has("/var/lib/claw/blocks/jotter.installed") {
		t.Error("the refused block installed something")
	}
	if got := string(read(t, h.on("/etc/claw/skills/using-jobs/SKILL.md"))); got != claws {
		t.Errorf("Claw's own skill was replaced: %q", got)
	}

	box := filepath.Join(h.repo, "blocks", "protected")
	h.write(filepath.Join(box, "box", "box.yaml"), "type: container\nimage: images:debian/13\n")
	h.write(filepath.Join(box, "box", "recipe.sh"), "true\n")
	h.write(filepath.Join(box, "skills", "protected-guide", "SKILL.md"), "---\nname: protected-guide\ndescription: The guide\n---\n")
	output, ok = h.run("install", "protected")
	if ok || !strings.Contains(output, "Cannot install protected: its box/ would replace Claw's own box protected") {
		t.Errorf("a block with a box named like Claw's: ok=%v\n%s", ok, output)
	}
	if h.has("/etc/claw/skills/protected-guide") || h.has("/etc/claw/boxes/protected/recipe.sh") || h.has("/var/lib/claw/blocks/protected.installed") {
		t.Error("the refused block installed something")
	}
	if got := string(read(t, h.on("/etc/claw/boxes/protected/box.yaml"))); !strings.Contains(got, "secrets: allowed") {
		t.Errorf("Claw's own box was replaced: %q", got)
	}
}
