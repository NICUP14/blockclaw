// Package vm runs the boxes: the Incus instances the agent's tools live
// in, one container or virtual machine per tool box.
//
// It is the only package that talks to Incus, and it does so by running the
// incus command line client. The kernel is an unprivileged member of the
// restricted incus group, so Incus confines it to its own project, which is
// also the client's current project; nothing here ever names a project.
//
// Every instance is called Prefix + box and has the agent's workspace
// mounted at the same path as on the host, so a path means the same thing
// everywhere. Tools run inside under the same numeric user and group as the
// kernel, which is what keeps their results usable on the host.
//
// The workspace is shared read-only: every instance reads it, and writes
// only its box's own state and share folder. The folder of box
// states shows each instance only its own, and instances cannot reach each
// other over the network (see mounts.go).
package vm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Instance types, spelled as in a box's box.yaml.
const (
	// TypeContainer is a system container: fast to start, shares the host's
	// kernel.
	TypeContainer = "container"
	// TypeVM is a virtual machine, for tools that need their own kernel or a
	// stronger boundary. Where Incus cannot run one (no KVM), a hardened
	// container stands in for it (machines.go).
	TypeVM = "vm"
)

// DefaultPrefix is put in front of a box to form its instance name.
const DefaultPrefix = "claw-"

// Errors that callers tell apart with errors.Is.
var (
	// ErrNotFound means the box has no instance.
	ErrNotFound = errors.New("instance not found")
	// ErrNotRunning means the instance exists but is stopped or frozen.
	ErrNotRunning = errors.New("instance is not running")
	// ErrNotReady means the instance runs but cannot execute commands: a
	// virtual machine whose agent is not up yet, or whose guest hangs. A
	// forced Restart recovers the second case.
	ErrNotReady = errors.New("instance is not ready to run commands")
	// ErrMismatch means an existing instance differs from its spec in a way
	// that cannot be changed in place, so the box has to be rebuilt.
	ErrMismatch = errors.New("instance does not match its spec")
)

// Options configures a Manager.
type Options struct {
	// ConfDir is the Incus client's configuration directory, handed to
	// every incus command as INCUS_CONF. It must lie outside the workspace,
	// which the agent can write to. It is created with mode 0700 if missing.
	ConfDir string
	// Workspace is the host directory mounted into every instance at the
	// same path, such as /home/claw/.claw, read-only unless a spec
	// asks otherwise. Inside it, the folder of box states
	// (paths.Layout.BoxState) shows an instance only its own
	// box's state, which it may write, as it may its own folder of
	// the share folder (paths.Layout.Share); the other states are hidden.
	Workspace string
	// ReadOnly lists folders inside Workspace that instances may read but
	// not change even where the workspace is writable, such as those the
	// kernel writes on the host. Each is created if it is missing.
	ReadOnly []string
	// Mounts are folders on the host outside Workspace that every instance
	// sees read-only, each at a path of its own.
	Mounts []Mount
	// UID and GID are the numeric ids tools run as inside instances. They
	// are the kernel's own ids on the host, so files created inside belong
	// to the kernel outside.
	UID, GID int
	// OnlineNetwork is the bridge for boxes with internet access.
	OnlineNetwork string
	// OfflineNetwork is the bridge for boxes without. When it is
	// empty, Ensure refuses a spec without internet rather than quietly
	// putting it online.
	OfflineNetwork string
	// Prefix starts every instance name; the box follows it. It
	// defaults to DefaultPrefix.
	Prefix string
	// Run replaces the real incus client. It exists for tests; nil runs
	// the incus binary found on PATH.
	Run Runner
	// Logger receives what the manager does. Nil discards it.
	Logger *slog.Logger
}

// Manager creates, runs and removes box instances. It keeps no state
// besides its options, so it can be used from many goroutines at once;
// operations that change one box's instance wait for each other.
type Manager struct {
	confDir        string
	workspace      string
	readOnly       []string
	mounts         []Mount
	uid, gid       int
	onlineNetwork  string
	offlineNetwork string
	prefix         string
	run            Runner
	log            *slog.Logger
	locks          boxLocks
	// machines is whether Incus runs virtual machines here, once it was
	// asked (machines.go).
	machines struct {
		sync.Mutex
		known, yes bool
	}

	// pollStart and pollMax bound the pause between two looks at an
	// instance that is starting up. They are fields so tests can shorten
	// them.
	pollStart, pollMax time.Duration
}

var (
	// validBox is the same rule the ability loader applies. A
	// box becomes part of an instance name and of command arguments,
	// so nothing outside this alphabet is let through.
	validBox = regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`)
	// validPrefix keeps Prefix + box a legal Incus instance name: at
	// most 63 characters, starting with a letter.
	validPrefix = regexp.MustCompile(`^[a-z][a-z0-9-]{0,21}$`)
	// validNetwork matches Linux network interface names.
	validNetwork = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,14}$`)
)

// New checks the options and returns a Manager. It prepares ConfDir but does
// not contact Incus.
func New(opts Options) (*Manager, error) {
	m := &Manager{
		confDir:        opts.ConfDir,
		workspace:      opts.Workspace,
		readOnly:       slices.Clone(opts.ReadOnly),
		mounts:         slices.Clone(opts.Mounts),
		uid:            opts.UID,
		gid:            opts.GID,
		onlineNetwork:  opts.OnlineNetwork,
		offlineNetwork: opts.OfflineNetwork,
		prefix:         opts.Prefix,
		run:            opts.Run,
		log:            opts.Logger,
		pollStart:      200 * time.Millisecond,
		pollMax:        2 * time.Second,
	}
	if m.prefix == "" {
		m.prefix = DefaultPrefix
	}
	if m.log == nil {
		m.log = slog.New(slog.DiscardHandler)
	}
	if m.run == nil {
		m.run = m.runIncus
	}
	if err := m.checkOptions(); err != nil {
		return nil, err
	}
	if err := prepareConfDir(m.confDir, m.workspace); err != nil {
		return nil, err
	}
	return m, nil
}

// checkOptions rejects settings that would later fail in a less obvious
// way, or that would weaken the separation between the agent and the host.
func (m *Manager) checkOptions() error {
	switch {
	case !isCleanAbs(m.confDir):
		return fmt.Errorf("ConfDir %q must be an absolute, clean path", m.confDir)
	case !isCleanAbs(m.workspace) || m.workspace == "/":
		return fmt.Errorf("Workspace %q must be an absolute, clean path below the root", m.workspace)
	case m.uid <= 0 || m.gid <= 0:
		// Zero is what a forgotten field holds, and it would silently run
		// every tool as root.
		return fmt.Errorf("UID %d and GID %d must be the ids of an unprivileged user", m.uid, m.gid)
	case !validNetwork.MatchString(m.onlineNetwork):
		return fmt.Errorf("OnlineNetwork %q is not a network name", m.onlineNetwork)
	case m.offlineNetwork != "" && !validNetwork.MatchString(m.offlineNetwork):
		return fmt.Errorf("OfflineNetwork %q is not a network name", m.offlineNetwork)
	case m.offlineNetwork == m.onlineNetwork:
		return fmt.Errorf("OfflineNetwork and OnlineNetwork are both %q: boxes without internet need a bridge of their own", m.onlineNetwork)
	case !validPrefix.MatchString(m.prefix):
		return fmt.Errorf("Prefix %q must be lower-case letters, digits and dashes, starting with a letter, at most 22 characters", m.prefix)
	}
	return m.checkMountOptions()
}

func isCleanAbs(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path
}

// prepareConfDir creates the client configuration directory and makes sure
// the agent cannot plant aliases or remotes in it: it has to lie outside the
// workspace and be writable by its owner only.
func prepareConfDir(confDir, workspace string) error {
	if isInside(confDir, workspace) {
		return fmt.Errorf("ConfDir %s lies inside the workspace %s, where the agent could change it", confDir, workspace)
	}
	if err := os.MkdirAll(confDir, 0o700); err != nil {
		return fmt.Errorf("creating ConfDir: %w", err)
	}
	// The same check again with symbolic links followed, now that the
	// directory exists.
	if isInside(resolved(confDir), resolved(workspace)) {
		return fmt.Errorf("ConfDir %s resolves to a place inside the workspace %s, where the agent could change it", confDir, workspace)
	}
	info, err := os.Stat(confDir)
	if err != nil {
		return fmt.Errorf("checking ConfDir: %w", err)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("ConfDir %s is writable by others (mode %04o): make it 0700", confDir, info.Mode().Perm())
	}
	return nil
}

// isInside reports whether path is parent or lies below it.
func isInside(path, parent string) bool {
	rel, err := filepath.Rel(parent, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// resolved follows symbolic links where it can. A path that does not exist
// yet has no links to follow and is returned as it is.
func resolved(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}

// instanceName returns the name of a box's instance, refusing
// boxes that are not safe to put into one.
func (m *Manager) instanceName(box string) (string, error) {
	if !validBox.MatchString(box) {
		return "", fmt.Errorf("invalid box name %q: use lower-case letters, digits and dashes, starting with a letter", box)
	}
	return m.prefix + box, nil
}

// boxLocks serialises the operations that change one box's
// instance, so two callers cannot both find it missing and create it twice.
// Unlike a sync.Mutex, waiting for a turn gives up when the context ends.
type boxLocks struct {
	mu    sync.Mutex
	turns map[string]chan struct{}
}

// acquire waits for the box's turn and returns the function that ends
// it.
func (l *boxLocks) acquire(ctx context.Context, box string) (release func(), err error) {
	l.mu.Lock()
	if l.turns == nil {
		l.turns = make(map[string]chan struct{})
	}
	turn, known := l.turns[box]
	if !known {
		// One slot: whoever fills it holds the lock. The entries are
		// kept; there are only ever as many as there are boxes.
		turn = make(chan struct{}, 1)
		l.turns[box] = turn
	}
	l.mu.Unlock()

	select {
	case turn <- struct{}{}:
		return func() { <-turn }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for another operation on box %s: %w", box, ctx.Err())
	}
}
