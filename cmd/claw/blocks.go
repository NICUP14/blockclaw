package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
)

// exitStatus ends claw with a script's own exit status. The script has
// said why already, so claw adds nothing.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// blocksCommand runs the blocks' own script, install or uninstall, from
// dir, with the owner's arguments unchanged, and keeps its output and
// exit status: the scripts hold everything a block's install is, and
// claw only finds them. `claw install` with no name lists the blocks.
func blocksCommand(dir, script string, args []string, root bool, stdout, stderr io.Writer) error {
	if script == "install" && len(args) == 0 {
		return listBlocks(dir, stdout)
	}
	if !root {
		return fmt.Errorf("blocks belong to root; run it with sudo: sudo claw %s <name>", script)
	}
	cmd := exec.Command(filepath.Join(dir, script), args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
	// The scripts call claw back (claw receipt, claw abilities add, claw
	// secret request): this one, whatever else is on the PATH.
	if self, err := os.Executable(); err == nil {
		cmd.Env = append(os.Environ(), "CLAW="+self)
	}
	// Not tied to claw's context: Ctrl-C reaches the script from the
	// terminal, and claw waits for it to clean up and exit.
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if code := exit.ExitCode(); code > 0 {
			return exitStatus(code)
		}
		return exitStatus(1)
	}
	if err != nil {
		return fmt.Errorf("running %s: %w", cmd.Path, err)
	}
	return nil
}

// listBlocks prints the blocks there are to install: the folders of dir.
func listBlocks(dir string, out io.Writer) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("listing the blocks: %w", err)
	}
	fmt.Fprintf(out, "Blocks in %s:\n", dir)
	for _, entry := range entries {
		if entry.IsDir() {
			fmt.Fprintf(out, "  %s\n", entry.Name())
		}
	}
	fmt.Fprintln(out, "Install one: sudo claw install <name>. What each adds is in its README.md there.")
	return nil
}
