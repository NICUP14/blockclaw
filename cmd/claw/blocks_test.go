package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeBlocks is a blocks folder with two blocks and an install and an
// uninstall script that print their arguments and exit with status 3.
func fakeBlocks(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, block := range []string{"alpha", "beta"} {
		if err := os.Mkdir(filepath.Join(dir, block), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, script := range []string{"install", "uninstall"} {
		body := "#!/bin/sh\necho \"" + script + ": $*\"\necho \"to stderr\" >&2\nexit 3\n"
		if err := os.WriteFile(filepath.Join(dir, script), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestInstallAndUninstallRunTheBlocksScriptsWithTheOwnersArguments(t *testing.T) {
	dir := fakeBlocks(t)
	for script, args := range map[string][]string{
		"install":   {"alpha"},
		"uninstall": {"alpha", "--dry-run", "--purge"},
	} {
		var stdout, stderr bytes.Buffer
		err := blocksCommand(dir, script, args, true, &stdout, &stderr)
		var status exitStatus
		if !errors.As(err, &status) || status != 3 {
			t.Errorf("%s: %v; want the script's own exit status 3", script, err)
		}
		if want := script + ": " + strings.Join(args, " ") + "\n"; stdout.String() != want {
			t.Errorf("%s printed %q, want %q", script, stdout.String(), want)
		}
		if stderr.String() != "to stderr\n" {
			t.Errorf("%s: the script's errors were not passed on: %q", script, stderr.String())
		}
	}
}

func TestInstallAndUninstallRefuseWithoutRoot(t *testing.T) {
	dir := fakeBlocks(t)
	for _, script := range []string{"install", "uninstall"} {
		var stdout bytes.Buffer
		err := blocksCommand(dir, script, []string{"alpha"}, false, &stdout, &stdout)
		if err == nil || !strings.Contains(err.Error(), "run it with sudo") {
			t.Errorf("%s without root: %v; want a refusal that says to use sudo", script, err)
		}
		if stdout.Len() != 0 {
			t.Errorf("%s ran its script without root: %q", script, stdout.String())
		}
	}
}

func TestInstallWithoutANameListsTheBlocks(t *testing.T) {
	dir := fakeBlocks(t)
	var stdout bytes.Buffer
	if err := blocksCommand(dir, "install", nil, false, &stdout, &stdout); err != nil {
		t.Fatal(err)
	}
	text := stdout.String()
	if !strings.Contains(text, "  alpha\n  beta\n") || !strings.Contains(text, "sudo claw install <name>") {
		t.Errorf("the list:\n%s", text)
	}
	if strings.Contains(text, "install:") || strings.Contains(text, "  install\n") {
		t.Errorf("listing ran the script or listed it as a block:\n%s", text)
	}
}
