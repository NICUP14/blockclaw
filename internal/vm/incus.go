package vm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Runner runs the incus client with the given arguments and standard input,
// waits for it and returns what it wrote. Tests replace it.
//
// When incus ran and exited with a non-zero status, the error must be an
// *ExitError (or wrap one) carrying that status; any other error means incus
// could not be run at all or was cut short.
type Runner func(ctx context.Context, stdin io.Reader, args ...string) (stdout, stderr []byte, err error)

// ExitError is the error a Runner returns when incus exits with a non-zero
// status.
type ExitError struct {
	// Code is the exit status. For "incus exec" it is the status of the
	// command that ran inside the instance, unless incus itself failed.
	Code int
}

// Error implements error.
func (e *ExitError) Error() string { return fmt.Sprintf("incus exited with status %d", e.Code) }

// Deadlines for incus calls whose context has none, so that a stuck daemon
// can never block the kernel for good.
const (
	// queryTimeout covers reading state, which Incus answers at once.
	queryTimeout = 60 * time.Second
	// lifecycleTimeout covers creating, starting, restarting and deleting.
	// It is generous because the first creation downloads the image.
	lifecycleTimeout = 10 * time.Minute
	// readyTimeout covers waiting for a started instance to answer.
	readyTimeout = 5 * time.Minute
	// execTimeout covers a command inside an instance. Callers that know
	// better, such as a recipe installing large packages, pass their own
	// deadline.
	execTimeout = 30 * time.Minute
	// cleanupTimeout covers removing a half-made instance after a failure.
	cleanupTimeout = 2 * time.Minute
)

// stopGrace is how long a cancelled incus client gets to pass the
// termination on and exit before it is killed.
const stopGrace = 5 * time.Second

// withDefaultTimeout applies timeout only to a context without a deadline:
// a caller's own deadline, shorter or longer, always wins.
func withDefaultTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if _, has := ctx.Deadline(); has {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

// incusCommand prepares an incus invocation. Its environment is built from
// scratch rather than inherited: without HOME or XDG variables the client
// cannot fall back to a configuration under the kernel user's home, which is
// the agent's workspace, so aliases or remotes written there never change
// what the kernel runs. INCUS_CONF points at the kernel's private directory
// instead, and LC_ALL=C keeps incus's messages in the English this package
// recognises.
func (m *Manager) incusCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "incus", args...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"LC_ALL=C",
		"INCUS_CONF=" + m.confDir,
	}
	// On cancellation ask the client to stop instead of killing it. For
	// "incus exec" it forwards the signal to the command in the instance,
	// which gets the chance to clean up. If the client is still there after
	// the grace period it is killed, and Incus then kills the command too.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = stopGrace
	return cmd
}

// runIncus is the real Runner. A nil stdin becomes /dev/null, which matters:
// "incus init" reads instance configuration from its standard input and
// would wait for ever on an open one.
func (m *Manager) runIncus(ctx context.Context, stdin io.Reader, args ...string) ([]byte, []byte, error) {
	cmd := m.incusCommand(ctx, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &stdout, &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), runError(ctx, cmd, err)
}

// runError turns the outcome of running incus into the Runner contract.
func runError(ctx context.Context, cmd *exec.Cmd, err error) error {
	if err == nil {
		return nil
	}
	// A cancelled client usually exits with a status of its own; what the
	// caller needs to hear is that the time ran out.
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	// ErrWaitDelay only says the caller's stdin reader was still blocked
	// after incus had finished; the exit status is the real result.
	if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
		if code := cmd.ProcessState.ExitCode(); code != 0 {
			return &ExitError{Code: code}
		}
		if errors.Is(err, exec.ErrWaitDelay) {
			return nil
		}
	}
	return fmt.Errorf("running incus: %w", err)
}

// incus runs one incus command that is expected to succeed and returns its
// standard output. A failure carries incus's own message, and is ErrNotFound
// when incus says the instance does not exist.
func (m *Manager) incus(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := withDefaultTimeout(ctx, timeout)
	defer cancel()

	started := time.Now()
	stdout, stderr, err := m.run(ctx, nil, args...)
	m.log.Debug("incus", "args", args, "took", time.Since(started), "err", err)
	if err == nil {
		return stdout, nil
	}

	command := "incus " + strings.Join(args, " ")
	var exit *ExitError
	if !errors.As(err, &exit) {
		return stdout, fmt.Errorf("%s: %w", command, err)
	}
	message := incusMessage(stderr)
	if strings.Contains(message, notFoundMessage) {
		return stdout, fmt.Errorf("%s: %w", command, ErrNotFound)
	}
	return stdout, fmt.Errorf("%s: %s (%w)", command, message, err)
}

// What incus prints for the failures this package tells apart.
const (
	errorPrefix      = "Error: "
	notFoundMessage  = "Instance not found"
	agentDownMessage = "VM agent isn't currently running"
)

// lastLine returns the last non-empty line of incus's error output, which is
// where the client reports its own failures.
func lastLine(stderr []byte) string {
	lines := strings.Split(strings.TrimSpace(string(stderr)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// incusMessage extracts incus's own error message from its error output.
func incusMessage(stderr []byte) string {
	message := strings.TrimPrefix(lastLine(stderr), errorPrefix)
	if message == "" {
		return "no error message"
	}
	return message
}
