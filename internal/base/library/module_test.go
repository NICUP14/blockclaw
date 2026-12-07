package library

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestTheSettingsFileChangesTheLimitsWithoutARestart(t *testing.T) {
	host := hosttest.New(t)
	var text strings.Builder
	for i := range 8 {
		fmt.Fprintf(&text, "# Article %d\nThe permit covers the roof.\n", i)
	}
	os.WriteFile(filepath.Join(host.Workspace(), "permit.md"), []byte(text.String()), 0o644)
	host.WriteSettings(t, "search:\n  default: 3\n")
	opened, err := open(host)
	if err != nil {
		t.Fatal(err)
	}
	library := opened.(*Library)
	defer library.Close()
	found := func() int {
		result, err := library.Call(context.Background(), "search", json.RawMessage(`{"query":"roof"}`))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(result.Text(), "permit.md#")
	}
	if n := found(); n != 3 {
		t.Errorf("search found %d sections with search.default 3", n)
	}

	host.WriteSettings(t, "search:\n  default: 6\n")
	if n := found(); n != 6 {
		t.Errorf("search found %d sections after search.default became 6", n)
	}

	host.WriteSettings(t, "search:\n  default: 60\n")
	if n := found(); n != 6 {
		t.Errorf("a bad file replaced the last good settings: %d sections", n)
	}
	if health := strings.Join(library.Health(context.Background()), "\n"); !strings.Contains(health, "search.default is more than search.most") {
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
