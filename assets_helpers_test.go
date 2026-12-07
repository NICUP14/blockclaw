package blockclaw

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

// age sets a path's modification time to a number of days in the past.
func age(t *testing.T, path string, days int) {
	t.Helper()
	then := time.Now().AddDate(0, 0, -days)
	if err := os.Chtimes(path, then, then); err != nil {
		t.Fatal(err)
	}
}

// run executes a command with the workspace in its environment and
// returns what it printed.
func run(t *testing.T, workspace, name string, args ...string) string {
	t.Helper()
	command := exec.Command(name, args...)
	command.Env = append(os.Environ(), "CLAW_WORKSPACE="+workspace)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, output)
	}
	return string(output)
}
