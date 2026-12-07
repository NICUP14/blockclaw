package abilities

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnpackArchiveRefusesEscapes(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "source")
	os.MkdirAll(outside, 0o755)
	os.WriteFile(filepath.Join(outside, "a.txt"), []byte("a"), 0o644)
	os.Symlink("/etc/passwd", filepath.Join(outside, "link"))
	if _, err := PackSource(outside); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("packing a folder with a link: %v", err)
	}
	if _, err := unpackArchive([]byte("not an archive"), dir); err == nil {
		t.Error("garbage was unpacked")
	}
}
