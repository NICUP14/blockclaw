package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// The receipt of Claw's own files (receipt.go): what bootstrap installed
// in /etc/claw, so an update removes what is no longer shipped and
// --remove removes Claw's own, and nothing of the owner's.

const ownReceipt = "/var/lib/claw/bootstrap/installed"

func (m *machine) has(path string) bool {
	_, err := os.Lstat(filepath.Join(m.root, path))
	return err == nil
}

// ship adds files to what the binary carries, or with "" takes them out.
func (m *machine) ship(files map[string]string) {
	tree := m.host.Files.(fstest.MapFS)
	for path, content := range files {
		if content == "" {
			delete(tree, path)
			continue
		}
		tree[path] = &fstest.MapFile{Data: []byte(content)}
	}
}

func TestBootstrapWritesAReceiptOfClawsOwnFilesNeverTheOwners(t *testing.T) {
	m := newMachine(t)
	m.write("/etc/claw/prompts/finder.md", "the owner's own version") // there before, and different
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	receipt := m.read(t, ownReceipt)
	wantLines(t, receipt,
		"file\t/etc/claw/prompts/classifier.md\t",
		"file\t/etc/claw/boxes/default/recipe.sh\t",
		"file\t/etc/claw/prompts/memory/keep.md\t",
		"file\t/etc/claw/skills/claw-guide/docs/security.md\t",
		"folder\t/etc/claw/skills/research\n",
		"folder\t/etc/claw/skills/claw-guide/docs\n")
	for _, never := range []string{"config.yaml\t", "rules.yaml\t", "litellm.yaml\t", "/etc/claw/jobs/evening.yaml",
		"/etc/claw/kernel/config.yaml", "/etc/claw/prompts/finder.md"} {
		if strings.Contains(receipt, never) {
			t.Errorf("the receipt lists %s, which is the owner's:\n%s", never, receipt)
		}
	}
	// Root's alone, as a block's receipt.
	file := filepath.Join(m.root, ownReceipt)
	if owner := m.owners[file]; owner != [2]int{0, 0} {
		t.Errorf("the receipt belongs to %v, want root", owner)
	}
	if info, _ := os.Stat(file); info.Mode().Perm() != 0o600 {
		t.Errorf("the receipt is %o, want 600", info.Mode().Perm())
	}
	if info, _ := os.Stat(filepath.Dir(file)); info.Mode().Perm() != 0o700 {
		t.Errorf("its folder is %o, want 700", info.Mode().Perm())
	}
}

// What a version stops shipping goes with the next update, while it is
// what bootstrap installed: a file the owner changed stays, and so does
// what bootstrap never installed, the owner's configuration among it.
func TestAnUpdateRemovesWhatIsNoLongerShippedAndKeepsWhatIsTheOwners(t *testing.T) {
	m := newMachine(t)
	m.ship(map[string]string{
		"etc/skills/old/SKILL.md":         "---\nname: old\ndescription: Old\n---\n",
		"etc/skills/old/template.yaml":    "old template\n",
		"etc/prompts/retired.md":          "RETIRED",
		"etc/prompts/edited-then-gone.md": "SHIPPED",
	})
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/etc/claw/prompts/edited-then-gone.md", "the owner's edit")
	m.write("/etc/claw/skills/mine/SKILL.md", "the owner's own skill")
	m.write("/etc/claw/skills/research/notes.md", "the owner's file in a shipped folder")
	m.write("/etc/claw/config.yaml", "shell_box: home\n")
	m.ship(map[string]string{"etc/skills/old/SKILL.md": "", "etc/skills/old/template.yaml": "", "etc/prompts/retired.md": "",
		"etc/prompts/edited-then-gone.md": "", "etc/config.yaml": "", "etc/skills/research/SKILL.md": ""})

	// A plain run removes nothing, and keeps them listed for the update.
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	if !m.has("/etc/claw/prompts/retired.md") || !strings.Contains(m.read(t, ownReceipt), "/etc/claw/prompts/retired.md") {
		t.Fatal("a plain bootstrap removed, or forgot, what is no longer shipped")
	}

	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"/etc/claw/prompts/retired.md", "/etc/claw/skills/old/SKILL.md", "/etc/claw/skills/old/template.yaml",
		"/etc/claw/skills/old", "/etc/claw/skills/research/SKILL.md"} {
		if m.has(gone) {
			t.Errorf("%s, no longer shipped and unchanged, is still there", gone)
		}
	}
	for _, kept := range []string{"/etc/claw/prompts/edited-then-gone.md", "/etc/claw/skills/mine/SKILL.md",
		"/etc/claw/skills/research/notes.md", "/etc/claw/config.yaml"} {
		if !m.has(kept) {
			t.Errorf("%s, the owner's, was removed", kept)
		}
	}
	if m.read(t, "/etc/claw/config.yaml") != "shell_box: home\n" {
		t.Error("the owner's config.yaml changed")
	}
	wantLines(t, m.out.String(),
		"removed /etc/claw/prompts/retired.md: this version no longer ships it",
		"kept /etc/claw/prompts/edited-then-gone.md: this version no longer ships it, but yours differs from what bootstrap installed; to remove it too: sudo rm /etc/claw/prompts/edited-then-gone.md",
		"kept /etc/claw/skills/research: this version no longer ships it, but it holds files that are not Claw's")
	if receipt := m.read(t, ownReceipt); strings.Contains(receipt, "retired.md") || strings.Contains(receipt, "edited-then-gone.md") {
		t.Errorf("the new receipt still lists what is gone or the owner's:\n%s", receipt)
	}
}

// Without a receipt (a host bootstrapped before receipts existed),
// nothing is removed: what was there before is not known to be Claw's.
func TestWithoutAReceiptAnUpdateRemovesNothing(t *testing.T) {
	m := newMachine(t)
	m.write("/etc/claw/skills/claw-guide/templates/block.yaml", "an older version's template")
	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err != nil {
		t.Fatal(err)
	}
	if !m.has("/etc/claw/skills/claw-guide/templates/block.yaml") {
		t.Error("an update without a receipt removed a file it never listed")
	}
}

// A receipt that is not root's alone is not used: the update stops before
// it removes anything, and says what to do.
func TestAReceiptNotRootsAloneRemovesNothing(t *testing.T) {
	m := newMachine(t)
	m.ship(map[string]string{"etc/prompts/retired.md": "RETIRED"})
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.ship(map[string]string{"etc/prompts/retired.md": ""})
	file := filepath.Join(m.root, ownReceipt)
	m.owners[file] = [2]int{testUID, testGID} // the kernel's user's
	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err == nil || !strings.Contains(m.out.String(), "not root's alone, so it is not trusted") {
		t.Errorf("an untrusted receipt was used: %v\n%s", err, m.out.String())
	}
	if !m.has("/etc/claw/prompts/retired.md") {
		t.Error("an untrusted receipt removed a file")
	}
}

// --remove takes away Claw's own files and nothing else; --dry-run only
// says what it would do.
func TestRemoveTakesAwayClawsOwnFilesAndKeepsTheOwners(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/etc/claw/prompts/classifier.md", "the owner's edit")
	m.write("/etc/claw/skills/mine/SKILL.md", "the owner's own skill")
	m.write("/etc/claw/jobs/evening.yaml", "name: evening\n# mine\n")

	m.out.Reset()
	if err := m.host.RemoveOwnFiles(true); err != nil {
		t.Fatal(err)
	}
	wantLines(t, m.out.String(), "would    remove /etc/claw/prompts/system.md", "dry run: nothing was changed")
	if !m.has("/etc/claw/prompts/system.md") || !m.has(ownReceipt) {
		t.Fatal("a dry run removed something")
	}

	m.out.Reset()
	if err := m.host.RemoveOwnFiles(false); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"/etc/claw/prompts/system.md", "/etc/claw/boxes/default/recipe.sh", "/etc/claw/skills/research",
		"/etc/claw/skills/claw-guide/docs/security.md", "/etc/claw/prompts/memory/keep.md", ownReceipt} {
		if m.has(gone) {
			t.Errorf("%s is still there", gone)
		}
	}
	for _, kept := range []string{"/etc/claw/config.yaml", "/etc/claw/rules.yaml", "/etc/claw/litellm.yaml", "/etc/claw/kernel/config.yaml",
		"/etc/claw/jobs/evening.yaml", "/etc/claw/prompts/classifier.md", "/etc/claw/skills/mine/SKILL.md"} {
		if !m.has(kept) {
			t.Errorf("%s, the owner's, was removed", kept)
		}
	}
	wantLines(t, m.out.String(), "kept     /etc/claw/prompts/classifier.md: yours differs", "removed  receipt "+ownReceipt)

	if err := m.host.RemoveOwnFiles(false); err == nil || !strings.Contains(err.Error(), "no receipt") {
		t.Errorf("a second --remove: %v", err)
	}
}

func wantLines(t *testing.T, text string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains(text, line) {
			t.Errorf("lacks %q:\n%s", line, text)
		}
	}
}
