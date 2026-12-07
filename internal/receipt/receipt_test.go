package receipt

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// mine trusts what the test's own account owns: it stands in for root.
func mine() Trust {
	trust := System()
	trust.Root = os.Getuid()
	return trust
}

func writeReceipt(t *testing.T, content string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "blocks")
	os.MkdirAll(dir, 0o700)
	file := filepath.Join(dir, "notes.installed")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestAReceiptIsTrustedOnlyWhenItAndItsFolderAreRootsAlone(t *testing.T) {
	file := writeReceipt(t, "skill\t/etc/claw/skills/notes-guide\n")
	if err := mine().Check(file); err != nil {
		t.Fatalf("a receipt root's alone: %v", err)
	}
	if err := (Trust{Owner: mine().Owner, Root: os.Getuid() + 1}).Check(file); !errors.Is(err, ErrNotTrusted) {
		t.Errorf("a receipt of another account: %v", err)
	}
	os.Chmod(file, 0o666)
	if err := mine().Check(file); !errors.Is(err, ErrNotTrusted) {
		t.Errorf("a receipt others may write: %v", err)
	}
	os.Chmod(file, 0o600)
	os.Chmod(filepath.Dir(file), 0o755)
	if err := mine().Check(file); !errors.Is(err, ErrNotTrusted) {
		t.Errorf("a folder that is not 700: %v", err)
	}
	os.Chmod(filepath.Dir(file), 0o700)
	link := filepath.Join(filepath.Dir(file), "link.installed")
	os.Symlink(file, link)
	if err := mine().Check(link); !errors.Is(err, ErrNotTrusted) {
		t.Errorf("a receipt through a link: %v", err)
	}
	if err := mine().Check(filepath.Join(filepath.Dir(file), "none.installed")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no receipt: %v", err)
	}
}

// A receipt with one entry its installer never writes is not used at all:
// nothing of it is removed.
func TestAReceiptWithAnEntryOutsideItsInstallersPlacesIsNotUsed(t *testing.T) {
	for _, entry := range []string{"skill\t/home/claw/precious", "skill\t/etc/claw/skills/../../../home/claw/precious",
		"job\t/etc/claw/jobs/../config.yaml", "box\t/etc/claw/boxes//atlas", "secret\tnot a name"} {
		file := writeReceipt(t, "box\t/etc/claw/boxes/atlas\n"+entry+"\n")
		var misplaced *MisplacedError
		if _, err := Read(file, mine(), Blocks("/etc/claw")); !errors.As(err, &misplaced) {
			t.Errorf("a receipt with %q: %v", entry, err)
		}
	}
	file := writeReceipt(t, "# a comment\nbox\t/etc/claw/boxes/atlas\njob\t/etc/claw/jobs/atlas-daily.yaml\tabc\nsecret\tatlas_token\n")
	entries, err := Read(file, mine(), Blocks("/etc/claw"))
	if err != nil || len(entries) != 3 || entries[1].Sum != "abc" {
		t.Errorf("a good receipt: %+v, %v", entries, err)
	}
	if Claws("/etc/claw")(File, "/etc/claw") || !Claws("/etc/claw")(Folder, "/etc/claw/skills/research") || Claws("/etc/claw")(File, "/etc/clawx/a") {
		t.Error("Claw's own places are anything inside /etc/claw, and only that")
	}
}

func TestDropRemovesWhatIsUnchangedAndKeepsWhatChanged(t *testing.T) {
	dir := t.TempDir()
	same, edited := filepath.Join(dir, "same"), filepath.Join(dir, "edited")
	os.WriteFile(same, []byte("shipped"), 0o644)
	os.WriteFile(edited, []byte("shipped"), 0o644)
	sum, _ := Sum(same)
	os.WriteFile(edited, []byte("the owner's"), 0o644)

	if outcome, _ := Drop(same, Entry{What: File, Path: same, Sum: sum}, false, true); outcome != Would {
		t.Errorf("dry run: %s", outcome)
	}
	if outcome, _ := Drop(same, Entry{What: File, Path: same, Sum: sum}, false, false); outcome != Removed {
		t.Errorf("unchanged: %s", outcome)
	}
	if outcome, _ := Drop(edited, Entry{What: File, Path: edited, Sum: sum}, false, false); outcome != Kept {
		t.Errorf("edited: %s", outcome)
	}
	if outcome, _ := Drop(same, Entry{What: File, Path: same, Sum: sum}, false, false); outcome != Gone {
		t.Errorf("gone: %s", outcome)
	}
	// A folder goes only when empty.
	if outcome, _ := Drop(dir, Entry{What: Folder, Path: dir}, true, false); outcome != NotEmpty {
		t.Errorf("a folder with a file in it: %s", outcome)
	}
	os.Remove(edited)
	if outcome, _ := Drop(dir, Entry{What: Folder, Path: dir}, true, false); outcome != Removed {
		t.Errorf("an empty folder: %s", outcome)
	}
}

func TestWriteMakesAReceiptRootsAlone(t *testing.T) {
	file := filepath.Join(t.TempDir(), "bootstrap", "installed")
	if err := Write(file, "test", []Entry{{What: File, Path: "/etc/claw/a", Sum: "abc"}, {What: Folder, Path: "/etc/claw/b"}}); err != nil {
		t.Fatal(err)
	}
	if err := mine().Check(file); err != nil {
		t.Errorf("a receipt Write made is not trusted: %v", err)
	}
	entries, err := Read(file, mine(), Claws("/etc/claw"))
	if err != nil || len(entries) != 2 || entries[0].Sum != "abc" || entries[1].Sum != "" {
		t.Errorf("read back: %+v, %v", entries, err)
	}
}
