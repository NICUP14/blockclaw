package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInWorkspace(t *testing.T) {
	root := t.TempDir()
	layout := Under(root)
	mustMkdir(t, filepath.Join(layout.Workspace(), "tasks"))
	mustMkdir(t, layout.Etc)

	// A link inside the workspace that points outside of it.
	if err := os.Symlink(layout.Etc, filepath.Join(layout.Workspace(), "escape")); err != nil {
		t.Fatal(err)
	}

	home, err := filepath.EvalSymlinks(layout.Workspace())
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		path    string
		want    string
		wantErr bool
	}{
		{name: "relative path is taken from the workspace", path: "tasks/1/out/a.pdf", want: filepath.Join(home, "tasks/1/out/a.pdf")},
		{name: "absolute path inside", path: filepath.Join(layout.Workspace(), "tasks"), want: filepath.Join(home, "tasks")},
		{name: "the workspace itself", path: layout.Workspace(), want: home},
		{name: "file that does not exist yet", path: filepath.Join(layout.Workspace(), "new", "file.txt"), want: filepath.Join(home, "new", "file.txt")},
		{name: "absolute path outside", path: "/etc/passwd", wantErr: true},
		{name: "dot-dot escape", path: "../etc/config.yaml", wantErr: true},
		{name: "sibling with the same prefix", path: layout.Workspace() + "-other/file", wantErr: true},
		{name: "symlink leading outside", path: "escape/config.yaml", wantErr: true},
		{name: "empty", path: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := layout.InWorkspace(tt.path)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("InWorkspace(%q) = %q, want an error", tt.path, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("InWorkspace(%q): %v", tt.path, err)
			}
			if got != tt.want {
				t.Errorf("InWorkspace(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

func TestDefaultHonoursEnvironment(t *testing.T) {
	t.Setenv("CLAW_ETC", "/tmp/custom-etc")
	t.Setenv("CLAW_STATE", "")
	layout := Default()
	if layout.Etc != "/tmp/custom-etc" {
		t.Errorf("Etc = %q, want the override", layout.Etc)
	}
	if layout.State != "/var/lib/claw" {
		t.Errorf("State = %q, want the default", layout.State)
	}
	if got, want := layout.DB("core"), "/var/lib/claw/db/core.db"; got != want {
		t.Errorf("DB(core) = %q, want %q", got, want)
	}
}

func mustMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}
