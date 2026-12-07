package blockclaw

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The retention script never follows a link out of the workspace, leaves
// a task it is told is unfinished alone, empties the archive only when it
// is asked to, and clears old shared files but not the share folders.
func TestRetentionScriptStaysInsideTheWorkspaceAndOffUnfinishedTasks(t *testing.T) {
	workspace, outside := t.TempDir(), t.TempDir()
	precious := filepath.Join(outside, "precious.txt")
	if err := os.WriteFile(precious, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	folder := func(path string, daysOld int, files ...string) {
		t.Helper()
		full := filepath.Join(workspace, path)
		if err := os.MkdirAll(full, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if err := os.WriteFile(filepath.Join(full, file), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			age(t, filepath.Join(full, file), daysOld)
		}
		age(t, full, daysOld)
	}
	link := func(path string, daysOld string) {
		t.Helper()
		if err := os.Symlink(outside, filepath.Join(workspace, path)); err != nil {
			t.Fatal(err)
		}
		// The link itself is old too, so only following it could tell.
		run(t, workspace, "touch", "-h", "-d", daysOld, filepath.Join(workspace, path))
	}
	folder("tasks", 0)
	// A task folder that is a link: cleaning it would empty what it
	// points to.
	link("tasks/7", "10 days ago")
	// A task whose scratch holds a link: it goes as a link.
	folder("tasks/8", 10, "notes.md")
	link("tasks/8/linked", "10 days ago")
	age(t, filepath.Join(workspace, "tasks/8"), 10)
	folder("tasks/9", 10, "notes.md") // waiting for the owner
	folder("archive/4", 400, "old.txt")
	folder("archive/5", 10, "recent.txt")
	// Shared files: old ones go, recent ones and the box's own
	// folder stay.
	folder("share/web", 40, "old.pdf")
	folder("share/doc", 1, "new.pdf")

	script := filepath.Join("etc", "skills", "retention", "scripts", "retention.sh")
	t.Setenv("KEEP_TASKS", "9 12")
	output := run(t, workspace, "bash", script)
	t.Setenv("PURGE_DAYS", "365")
	output += run(t, workspace, "bash", script)

	exists := func(path string) bool {
		_, err := os.Lstat(filepath.Join(workspace, path))
		return err == nil
	}
	for path, want := range map[string]bool{
		"tasks/7":           true,  // a link is not a task folder
		"archive/7":         false, //
		"tasks/8/notes.md":  false, // scratch goes...
		"tasks/8/linked":    false, // ...and a link in it goes as a link
		"tasks/9/notes.md":  true,  // an unfinished task is left alone
		"archive/4":         false, // past PURGE_DAYS
		"archive/5":         true,
		"share/web/old.pdf": false, // past SHARE_DAYS
		"share/web":         true,  // where web's instance mounts it
		"share/doc/new.pdf": true,
	} {
		if exists(path) != want {
			t.Errorf("%s exists = %v, want %v\n%s", path, exists(path), want, output)
		}
	}
	if _, err := os.Stat(precious); err != nil {
		t.Errorf("a file outside the workspace was touched: %v\n%s", err, output)
	}
	if !strings.Contains(output, "retention: 0 scratch entries removed, 0 task folders archived, 1 deleted from the archive") {
		t.Errorf("summary lines:\n%s", output)
	}
}
