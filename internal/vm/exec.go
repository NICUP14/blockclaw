package vm

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ExecOptions says how a command runs inside an instance.
type ExecOptions struct {
	// Root runs the command as root, which recipes need to install things.
	// The default is the agent user: the UID and GID from Options.
	Root bool
	// Env adds environment variables. Incus sets little else: for the
	// agent user not even HOME, unless the image configures it.
	Env map[string]string
	// Dir is the working directory. When it is empty the agent user starts
	// in the box's state, the one folder it may write, and root in
	// its home. A directory that is missing
	// in the instance is not reported as such: a container runs the
	// command in / instead, and a virtual machine fails it with exit
	// status 127.
	Dir string
	// Stdin is fed to the command; nil gives it an empty input.
	Stdin io.Reader
}

// ExecResult is the outcome of a command that ran.
type ExecResult struct {
	// Stdout and Stderr hold everything the command wrote.
	Stdout, Stderr []byte
	// ExitCode is the command's exit status. Following the shell's custom,
	// Incus reports 127 for a command that was not found, 126 for one that
	// could not be executed and 128+n for one killed by signal n.
	ExitCode int
}

// validEnvName keeps an environment variable's name from running into its
// value in the NAME=value form that incus takes.
var validEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// execArgs builds the "incus exec" command. Non-interactive mode is forced
// so that incus never allocates a terminal, which would merge the two output
// streams and rewrite line endings.
func (m *Manager) execArgs(box string, opts ExecOptions, command []string) ([]string, error) {
	name, err := m.instanceName(box)
	if err != nil {
		return nil, err
	}
	if len(command) == 0 || command[0] == "" {
		return nil, errors.New("no command to run")
	}
	uid, gid, dir := m.uid, m.gid, opts.Dir
	if opts.Root {
		uid, gid = 0, 0
	} else if dir == "" {
		// Incus's own default is root's home. The box's state is
		// the agent user's home and the one folder it may write.
		dir = m.home(box)
	}

	args := []string{"exec", name, "--force-noninteractive", "--user", strconv.Itoa(uid), "--group", strconv.Itoa(gid)}
	if dir != "" {
		args = append(args, "--cwd", dir)
	}
	// Sorted, so that the same options always give the same command.
	for _, key := range slices.Sorted(maps.Keys(opts.Env)) {
		if !validEnvName.MatchString(key) {
			return nil, fmt.Errorf("invalid environment variable name %q", key)
		}
		args = append(args, "--env", key+"="+opts.Env[key])
	}
	// Everything after "--" is the command, even if it starts with a dash.
	return append(append(args, "--"), command...), nil
}

// Exec runs a command in a box's instance and waits for it.
//
// A command that ran and failed is not a Go error: its exit status is in
// ExitCode, next to its output, so the caller can show both to the model.
// The error is for a command that could not be run or did not finish:
// ErrNotFound, ErrNotRunning or ErrNotReady for the instance, Incus being
// unreachable, or the context ending. In the last case the command is
// terminated, though processes it left in the background are not.
//
// The whole output is kept in memory; for a long-lived or chatty process use
// Command. A context without a deadline gets one of 30 minutes.
func (m *Manager) Exec(ctx context.Context, box string, opts ExecOptions, command ...string) (ExecResult, error) {
	name, err := m.instanceName(box)
	if err != nil {
		return ExecResult{}, err
	}
	args, err := m.execArgs(box, opts, command)
	if err != nil {
		return ExecResult{}, err
	}
	ctx, cancel := withDefaultTimeout(ctx, execTimeout)
	defer cancel()

	started := time.Now()
	stdout, stderr, err := m.run(ctx, opts.Stdin, args...)
	result := ExecResult{Stdout: stdout, Stderr: stderr}
	m.log.Debug("exec", "instance", name, "command", command[0], "took", time.Since(started), "err", err)

	var exit *ExitError
	switch {
	case err == nil:
		return result, nil
	case !errors.As(err, &exit):
		return result, fmt.Errorf("running %s in %s: %w", command[0], name, err)
	}
	result.ExitCode = exit.Code
	if !maybeIncusFailure(exit.Code, stderr) {
		return result, nil
	}
	return result, m.explainFailure(ctx, box, stderr)
}

// maybeIncusFailure reports whether a failed "incus exec" could be incus's
// own failure rather than the command's. The two share one exit status and
// one error stream: incus fails with status 1 (255 when a virtual machine's
// agent is down) and an "Error:" line at the end. A command can do exactly
// the same, so this is only a reason to look closer.
func maybeIncusFailure(code int, stderr []byte) bool {
	return (code == 1 || code == 255) && strings.HasPrefix(lastLine(stderr), errorPrefix)
}

// explainFailure decides whether an ambiguous failure was the instance's,
// by asking Incus about the instance. It returns nil when the instance is
// fine, which leaves the command itself as the one that failed.
func (m *Manager) explainFailure(ctx context.Context, box string, stderr []byte) error {
	status, err := m.runningStatus(ctx, box)
	if err != nil {
		return err
	}
	if status.Type == TypeVM && strings.Contains(lastLine(stderr), agentDownMessage) {
		return fmt.Errorf("%s: %w: its agent does not answer", status.Name, ErrNotReady)
	}
	return nil
}

// Command returns a command that, once started, runs inside a box's
// instance, with standard input, output and error left for the caller to
// connect. It is how the kernel speaks to a stdio MCP server that lives in
// an instance. Only opts.Stdin, if set, is connected already.
//
// The result is the incus client itself, so it does not go through the
// Runner from Options and tests cannot fake it. It does get the kernel's
// private INCUS_CONF, like every other incus call. No deadline is added:
// the process lives until it exits or ctx ends, at which point it is asked
// to terminate and, a few seconds later, killed. Its exit status is the
// command's, with the ambiguity described at Exec left to the caller.
//
// An invalid box or option surfaces as the error of Start or Run.
func (m *Manager) Command(ctx context.Context, box string, opts ExecOptions, command ...string) *exec.Cmd {
	args, err := m.commandArgs(box, opts, command)
	cmd := m.incusCommand(ctx, args...)
	if err != nil {
		cmd.Err = err
	}
	if opts.Stdin != nil {
		cmd.Stdin = opts.Stdin
	}
	return cmd
}

func (m *Manager) commandArgs(box string, opts ExecOptions, command []string) ([]string, error) {
	return m.execArgs(box, opts, command)
}

// CheckWorkspace proves that the workspace is shared with a box's
// instance in a way that keeps results usable: a file the agent user writes
// inside, in the box's state, must appear on the host, owned by the
// kernel's UID and GID and readable. The probe file is removed again.
// "claw doctor" runs this.
func (m *Manager) CheckWorkspace(ctx context.Context, box string) error {
	name, err := m.instanceName(box)
	if err != nil {
		return err
	}
	token := rand.Text()
	probe := filepath.Join(m.home(box), ".claw-probe-"+token)

	// The file name is passed as an argument, never spliced into the
	// script, and the content arrives on standard input.
	result, err := m.Exec(ctx, box, ExecOptions{Stdin: strings.NewReader(token)}, "sh", "-c", `cat > "$1"`, "sh", probe)
	defer m.removeProbe(ctx, box, probe)
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("the agent user (uid %d) cannot write to %s inside %s: %s", m.uid, m.home(box), name, bytes.TrimSpace(result.Stderr))
	}
	return m.checkProbe(probe, token, name)
}

// checkProbe looks at the probe file from the host's side.
func (m *Manager) checkProbe(probe, want, name string) error {
	info, err := os.Lstat(probe)
	if err != nil {
		return fmt.Errorf("a file written to %s inside %s does not appear on the host: %w", filepath.Dir(probe), name, err)
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); ok && (int(owner.Uid) != m.uid || int(owner.Gid) != m.gid) {
		return fmt.Errorf("a file written inside %s as %d:%d belongs to %d:%d on the host: the instance's id mapping does not pass the agent user through",
			name, m.uid, m.gid, owner.Uid, owner.Gid)
	}
	got, err := os.ReadFile(probe)
	if err != nil {
		return fmt.Errorf("a file written inside %s cannot be read on the host: %w", name, err)
	}
	if string(got) != want {
		return fmt.Errorf("a file written inside %s reads differently on the host", name)
	}
	return nil
}

// removeProbe deletes the probe file. When the host may not (the ownership
// came out wrong, which is the very case the check is for), root inside the
// instance does it.
func (m *Manager) removeProbe(ctx context.Context, box, probe string) {
	if err := os.Remove(probe); err == nil || errors.Is(err, os.ErrNotExist) {
		return
	}
	if _, err := m.Exec(ctx, box, ExecOptions{Root: true}, "rm", "-f", "--", probe); err != nil {
		m.log.Warn("could not remove the workspace probe", "file", probe, "err", err)
	}
}
