package atomicfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func openRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root, dir
}

func fileNames(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return strings.Join(names, ",")
}

func TestWriteCreatesAndReplaces(t *testing.T) {
	root, dir := openRoot(t)
	for _, content := range []string{"first", "second, longer", ""} {
		if err := Write(root, "note.md", []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, "note.md")); string(got) != content {
			t.Errorf("file holds %q, want %q", got, content)
		}
	}
	if info, _ := os.Stat(filepath.Join(dir, "note.md")); info.Mode().Perm() != 0o644 {
		t.Errorf("file mode = %v, want 0644", info.Mode().Perm())
	}
	if names := fileNames(t, dir); names != "note.md" {
		t.Errorf("directory holds %q, want no temporary file left", names)
	}
}

func TestAFailedCopyKeepsTheOldFile(t *testing.T) {
	root, dir := openRoot(t)
	if err := Write(root, "doc.pdf", []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	broken := iotest.TimeoutReader(strings.NewReader("half of the new content"))
	err := Copy(root, "doc.pdf", iotest.OneByteReader(broken), 0o644)
	if !errors.Is(err, iotest.ErrTimeout) {
		t.Fatalf("Copy from a failing reader: err = %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "doc.pdf")); string(got) != "original" {
		t.Errorf("after a failed copy the file holds %q, want the old content", got)
	}
	if names := fileNames(t, dir); names != "doc.pdf" {
		t.Errorf("a failed copy left %q behind", names)
	}
}

func TestWriteReplacesALinkInsteadOfFollowingIt(t *testing.T) {
	root, dir := openRoot(t)
	target := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(target, []byte("untouched"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "note.md")); err != nil {
		t.Fatal(err)
	}

	if err := Write(root, "note.md", []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(target); string(got) != "untouched" {
		t.Errorf("the link's target now holds %q", got)
	}
	if info, err := os.Lstat(filepath.Join(dir, "note.md")); err != nil || !info.Mode().IsRegular() {
		t.Errorf("note.md is %v, %v; want a regular file in place of the link", info.Mode(), err)
	}
	if err := Write(root, "../escape.md", []byte("x"), 0o644); err == nil {
		t.Error("a name outside the directory was written")
	}
}
