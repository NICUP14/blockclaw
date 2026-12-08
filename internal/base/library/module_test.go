package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blockclaw/internal/base/internal/hosttest"
	"blockclaw/internal/contract"
	"blockclaw/internal/settings"
)

func TestTheModuleKeepsDocumentsInItsWorkspaceFolder(t *testing.T) {
	host := hosttest.New(t)
	os.WriteFile(filepath.Join(host.Workspace(), "permit.md"), []byte("# Permit\nValid until 2027.\n"), 0o644)
	opened, err := open(host)
	if err != nil {
		t.Fatal(err)
	}
	library := opened.(*Library)
	defer library.Close()
	if _, err := os.Stat(filepath.Join(host.Dir(), "library.db")); err != nil {
		t.Errorf("the record is not in the module's folder: %v", err)
	}
	var _ contract.Closer = library
}

// The settings file is read again without a restart: a file with a key
// the library no longer has is not used, and its health says so.
func TestTheSettingsFileIsReadAgainAndABadOneIsReported(t *testing.T) {
	host := hosttest.New(t)
	host.WriteSettings(t, "search:\n  heading_weight: 8\n")
	opened, err := open(host)
	if err != nil {
		t.Fatal(err)
	}
	library := opened.(*Library)
	defer library.Close()
	if weight := library.limits().Search.HeadingWeight; weight != 8 {
		t.Errorf("heading_weight = %v, want the file's 8", weight)
	}
	if health := library.Health(context.Background()); len(health) != 0 {
		t.Errorf("a good file is reported: %q", health)
	}

	host.WriteSettings(t, "search:\n  default: 3\n")
	if weight := library.limits().Search.HeadingWeight; weight != 8 {
		t.Errorf("a bad file replaced the last good settings: heading_weight %v", weight)
	}
	if health := strings.Join(library.Health(context.Background()), "\n"); !strings.Contains(health, `search has no setting "default"`) {
		t.Errorf("health = %q", health)
	}
}

func TestTheShippedSettingsAreTheDefaults(t *testing.T) {
	data, err := os.ReadFile("../../../etc/library/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Same(data, Defaults()); err != nil {
		t.Error(err)
	}
}
