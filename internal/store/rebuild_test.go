package store

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func TestABrokenIndexIsDeletedAndOpenedAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	os.WriteFile(path, []byte("garbage"), 0o600)
	attempts := 0
	opened, err := OpenOrRebuild(slog.New(slog.DiscardHandler), path, func(path string) (string, error) {
		attempts++
		if _, err := os.Stat(path); err == nil {
			return "", errors.New("not a database")
		}
		return "fresh", nil
	})
	if err != nil || opened != "fresh" || attempts != 2 {
		t.Errorf("Open = %q, %v after %d attempts", opened, err, attempts)
	}
}
