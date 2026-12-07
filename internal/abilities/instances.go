package abilities

import (
	"context"
	"errors"
	"io"
	"os/exec"
)

// ErrInstanceMismatch is what Instances.Ensure returns when an instance
// exists but differs from its box's definition: another type, another
// network, or no workspace mount.
var ErrInstanceMismatch = errors.New("the instance does not match its box definition")

// Instances is what the ability system needs from the instance manager
// (internal/vm). Keeping it an interface lets tests run without Incus.
type Instances interface {
	// Ensure makes the box's instance exist and run. created reports
	// that a new instance was made and still needs its recipe. An existing
	// instance that differs from spec is left alone and reported with
	// ErrInstanceMismatch.
	Ensure(ctx context.Context, box string, spec InstanceSpec) (created bool, err error)
	// Restart restarts the instance; force does not wait for a clean
	// shutdown, which is what recovers a frozen virtual machine.
	Restart(ctx context.Context, box string, force bool) error
	// Delete removes the instance. A missing instance is not an error.
	Delete(ctx context.Context, box string) error
	// Exec runs a command inside the instance and waits for it. A non-zero
	// exit status is reported in the output, not as an error.
	Exec(ctx context.Context, box string, request ExecRequest) (ExecOutput, error)
	// Command prepares a long-running command inside the instance whose
	// standard streams the caller wires up, for stdio MCP servers.
	Command(ctx context.Context, box string, request ExecRequest) *exec.Cmd
	// Address returns the instance's IPv4 address.
	Address(ctx context.Context, box string) (string, error)
	// SetInternet moves the instance between the network with outside
	// access and the one without.
	SetInternet(ctx context.Context, box string, on bool) error
	// Finished removes the mark a new instance carries until its box is
	// built. An instance that still carries it is never taken for a
	// finished one: Ensure makes a mismatching one afresh, and the build
	// removes it only just before writing the built mark.
	Finished(ctx context.Context, box string) error
}

// ExecRequest is a command to run inside an instance.
type ExecRequest struct {
	Argv []string
	// Root runs the command as root, for recipes. Everything else runs as
	// the agent user.
	Root  bool
	Env   map[string]string
	Dir   string
	Stdin io.Reader
}

// ExecOutput is what a command produced.
type ExecOutput struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}
