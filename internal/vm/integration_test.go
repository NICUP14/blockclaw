package vm

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The tests below drive the real Incus on this machine. They are skipped
// under -short and wherever "incus list" does not work for the current user.
// Each run uses instance names of its own and deletes what it created, also
// when it fails.

// integrationImage is cached on the development machine in both its
// container and its virtual machine variant.
const integrationImage = "images:debian/13"

// newIntegrationManager returns a Manager for the real Incus, with a fresh
// client configuration and a workspace of its own, and arranges the cleanup.
func newIntegrationManager(t *testing.T, adjust ...func(workspace string, o *Options)) *Manager {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping the tests against a real Incus in short mode")
	}
	if out, err := exec.Command("incus", "list", "--format", "csv").CombinedOutput(); err != nil {
		t.Skipf("Incus is not usable here: %v: %s", err, bytes.TrimSpace(out))
	}

	// A restricted project may only mount directories below the user's
	// home, so the usual temporary directory will not do for the workspace.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(home, ".cache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	workspace, err := os.MkdirTemp(cache, "claw-vmtest-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(workspace) })

	poisonHome(t)

	network := os.Getenv("CLAW_TEST_NETWORK")
	if network == "" {
		// The bridge Incus makes for a restricted user's project.
		network = fmt.Sprintf("incusbr-%d", os.Getuid())
	}
	opts := Options{
		ConfDir:       filepath.Join(t.TempDir(), "incus"),
		Workspace:     workspace,
		UID:           os.Getuid(),
		GID:           os.Getgid(),
		OnlineNetwork: network,
		Prefix:        "cptest-" + strings.ToLower(rand.Text()[:6]) + "-",
	}
	for _, change := range adjust {
		change(workspace, &opts)
	}
	m, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteEverything(t, m) })
	return m
}

// poisonHome points HOME at a client configuration that breaks "incus list"
// with an alias, as the agent could write one into the kernel's home. Every
// test that still passes proves the manager's incus calls ignore it.
func poisonHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	config := filepath.Join(home, ".config", "incus", "config.yml")
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("default-remote: local\naliases:\n  list: version\n  exec: version\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
}

// deleteEverything removes every instance carrying the manager's prefix and
// fails the test if one survives.
func deleteEverything(t *testing.T, m *Manager) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// Every instance of the run's own prefix, also one List leaves out
	// because it never got its workspace mount.
	names, err := m.incus(ctx, queryTimeout, "list", "^"+m.prefix, "--columns=n", "--format=csv")
	if err != nil {
		t.Errorf("cleanup: listing the test instances: %v", err)
	}
	for _, name := range strings.Fields(string(names)) {
		if err := m.Delete(ctx, strings.TrimPrefix(name, m.prefix)); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}
	if left, err := m.incus(ctx, queryTimeout, "list", "^"+m.prefix, "--columns=n", "--format=csv"); err != nil || len(strings.TrimSpace(string(left))) != 0 {
		t.Errorf("cleanup left instances behind: %s, %v", left, err)
	}
}

// mustExec runs a command that is expected to succeed and returns its
// output without the trailing newline.
func mustExec(t *testing.T, ctx context.Context, m *Manager, box string, opts ExecOptions, command ...string) string {
	t.Helper()
	result, err := m.Exec(ctx, box, opts, command...)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("%v in %s: exit %d, err %v, stderr %q", command, box, result.ExitCode, err, result.Stderr)
	}
	return strings.TrimSuffix(string(result.Stdout), "\n")
}

func TestIntegrationContainer(t *testing.T) {
	m := newIntegrationManager(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	const box = "box"
	name := m.prefix + box
	spec := Spec{Box: box, Type: TypeContainer, Image: integrationImage, Internet: true, CPU: 1, Memory: "512MiB", Disk: "4GiB"}
	agent := ExecOptions{}

	// A client configuration that lost the image server must not stop the
	// creation: Ensure puts it back.
	if _, err := m.incus(ctx, queryTimeout, "remote", "remove", "images"); err != nil {
		t.Fatal(err)
	}

	if status, err := m.Status(ctx, box); err != nil || status.Exists || status.Name != name {
		t.Fatalf("Status before creation = %+v, %v", status, err)
	}
	created, err := m.Ensure(ctx, spec)
	if err != nil || !created {
		t.Fatalf("first Ensure = %v, %v; want a new instance", created, err)
	}
	created, err = m.Ensure(ctx, spec)
	if err != nil || created {
		t.Fatalf("second Ensure = %v, %v; want the existing instance", created, err)
	}
	if _, err := os.Stat(filepath.Join(m.confDir, "config.yml")); err != nil {
		t.Errorf("incus did not use the private configuration directory: %v", err)
	}

	t.Run("Status, List and Address", func(t *testing.T) {
		status, err := m.Status(ctx, box)
		want := Status{Box: box, Name: name, Exists: true, Running: true, Type: TypeContainer, IPv4: status.IPv4, Network: m.onlineNetwork}
		if err != nil || status != want || status.IPv4 == "" {
			t.Errorf("Status = %+v, %v\nwant %+v with an address", status, err, want)
		}
		if address, err := m.Address(ctx, box); err != nil || address != status.IPv4 {
			t.Errorf("Address = %q, %v; want %q", address, err, status.IPv4)
		}
		// Ensure returned, so the address must answer already.
		if out, err := exec.CommandContext(ctx, "ping", "-c", "1", "-W", "3", status.IPv4).CombinedOutput(); err != nil {
			t.Errorf("the instance does not answer at %s: %v: %s", status.IPv4, err, out)
		}
		list, err := m.List(ctx)
		if err != nil || len(list) != 1 || list[0] != status {
			t.Errorf("List = %+v, %v; want just %s", list, err, name)
		}
	})

	t.Run("Exec as the agent user", func(t *testing.T) {
		if got, want := mustExec(t, ctx, m, box, agent, "id", "-u"), fmt.Sprint(os.Getuid()); got != want {
			t.Errorf("id -u = %s, want %s", got, want)
		}
		if got, want := mustExec(t, ctx, m, box, agent, "id", "-g"), fmt.Sprint(os.Getgid()); got != want {
			t.Errorf("id -g = %s, want %s", got, want)
		}
		if got := mustExec(t, ctx, m, box, agent, "pwd"); got != m.home(box) {
			t.Errorf("the agent user starts in %s, want its box's state %s", got, m.home(box))
		}
		opts := ExecOptions{Dir: "/tmp", Env: map[string]string{"GREETING": "hello world", "EQUATION": "a=b"}}
		if got := mustExec(t, ctx, m, box, opts, "sh", "-c", `echo "$PWD|$GREETING|$EQUATION"`); got != "/tmp|hello world|a=b" {
			t.Errorf("working directory and environment came through as %q", got)
		}
	})

	t.Run("Exec as root", func(t *testing.T) {
		if got := mustExec(t, ctx, m, box, ExecOptions{Root: true}, "sh", "-c", "id -u; id -g; pwd"); got != "0\n0\n/root" {
			t.Errorf("root ran as %q", got)
		}
	})

	t.Run("Exec reports the exit status and both streams", func(t *testing.T) {
		result, err := m.Exec(ctx, box, agent, "sh", "-c", "echo out; echo err >&2; exit 7")
		if err != nil || result.ExitCode != 7 || string(result.Stdout) != "out\n" || string(result.Stderr) != "err\n" {
			t.Errorf("Exec = %+v, %v", result, err)
		}
		// Incus's words and status for its own failures, from a command.
		result, err = m.Exec(ctx, box, agent, "sh", "-c", `echo "Error: Instance not found" >&2; exit 1`)
		if err != nil || result.ExitCode != 1 {
			t.Errorf("a command imitating an incus failure: Exec = %+v, %v; want exit 1 and no error", result, err)
		}
		result, err = m.Exec(ctx, box, agent, "no-such-command")
		if err != nil || result.ExitCode != 127 {
			t.Errorf("a missing command: Exec = %+v, %v; want exit 127", result, err)
		}
	})

	t.Run("Exec passes standard input", func(t *testing.T) {
		result, err := m.Exec(ctx, box, ExecOptions{Stdin: strings.NewReader("line one\nline two\n")}, "wc", "-l")
		if err != nil || strings.TrimSpace(string(result.Stdout)) != "2" {
			t.Errorf("wc -l = %q, %v", result.Stdout, err)
		}
		// Without input a reading command sees the end at once.
		if got := mustExec(t, ctx, m, box, agent, "cat"); got != "" {
			t.Errorf("cat without input printed %q", got)
		}
	})

	t.Run("Exec stops the command when the context ends", func(t *testing.T) {
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		started := time.Now()
		_, err := m.Exec(short, box, agent, "sleep", "600")
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 20*time.Second {
			t.Errorf("Exec returned %v after %s, want a timeout after about 2s", err, time.Since(started))
		}
		// pgrep exits with 1 when it finds nothing.
		if result, err := m.Exec(ctx, box, agent, "pgrep", "-x", "sleep"); err != nil || result.ExitCode != 1 {
			t.Errorf("the command survived its timeout: pgrep = %+v, %v", result, err)
		}
	})

	t.Run("limits are applied", func(t *testing.T) {
		if got := mustExec(t, ctx, m, box, agent, "nproc"); got != "1" {
			t.Errorf("nproc = %s, want the limit of 1", got)
		}
	})

	t.Run("the workspace is shared with matching ownership", func(t *testing.T) {
		inside := filepath.Join(m.home(box), "made-inside.txt")
		mustExec(t, ctx, m, box, agent, "sh", "-c", `echo from inside > "$1"`, "sh", inside)
		info, err := os.Stat(inside)
		if err != nil {
			t.Fatalf("a file written inside is missing on the host: %v", err)
		}
		if owner := info.Sys().(*syscall.Stat_t); int(owner.Uid) != os.Getuid() || int(owner.Gid) != os.Getgid() {
			t.Errorf("the file belongs to %d:%d on the host, want %d:%d", owner.Uid, owner.Gid, os.Getuid(), os.Getgid())
		}
		if content, err := os.ReadFile(inside); err != nil || string(content) != "from inside\n" {
			t.Errorf("reading it on the host: %q, %v", content, err)
		}

		if err := os.WriteFile(filepath.Join(m.workspace, "made-outside.txt"), []byte("from outside"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := mustExec(t, ctx, m, box, agent, "cat", filepath.Join(m.workspace, "made-outside.txt")); got != "from outside" {
			t.Errorf("the agent user read %q from a file the host wrote", got)
		}

		if err := m.CheckWorkspace(ctx, box); err != nil {
			t.Errorf("CheckWorkspace: %v", err)
		}
		if probes, _ := filepath.Glob(filepath.Join(m.home(box), ".claw-probe-*")); len(probes) != 0 {
			t.Errorf("CheckWorkspace left %v behind", probes)
		}
	})

	t.Run("Command speaks to a process over its pipes", func(t *testing.T) {
		cmd := m.Command(ctx, box, agent, "cat")
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		// Two exchanges, to show the process stays up between them as a
		// stdio MCP server does.
		for _, message := range []string{"first\n", "second\n"} {
			if _, err := io.WriteString(stdin, message); err != nil {
				t.Fatal(err)
			}
			reply := make([]byte, len(message))
			if _, err := io.ReadFull(stdout, reply); err != nil || string(reply) != message {
				t.Fatalf("sent %q, got back %q, %v", message, reply, err)
			}
		}
		stdin.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("cat ended with %v after its input was closed", err)
		}
	})

	t.Run("Restart", func(t *testing.T) {
		mustExec(t, ctx, m, box, ExecOptions{Root: true}, "touch", "/run/before-restart")
		for _, force := range []bool{false, true} {
			if err := m.Restart(ctx, box, force); err != nil {
				t.Fatalf("Restart(force=%v): %v", force, err)
			}
			// /run does not survive a restart, and the instance must be
			// usable again as soon as Restart returns.
			if result, err := m.Exec(ctx, box, agent, "test", "-e", "/run/before-restart"); err != nil || result.ExitCode != 1 {
				t.Errorf("after Restart(force=%v): Exec = %+v, %v; want the marker gone", force, result, err)
			}
			if _, err := m.Address(ctx, box); err != nil {
				t.Errorf("after Restart(force=%v): %v", force, err)
			}
		}
	})

	t.Run("a stopped instance", func(t *testing.T) {
		if _, err := m.incus(ctx, lifecycleTimeout, "stop", "--force", name); err != nil {
			t.Fatal(err)
		}
		if status, err := m.Status(ctx, box); err != nil || !status.Exists || status.Running || status.IPv4 != "" {
			t.Errorf("Status = %+v, %v; want it to exist and not run", status, err)
		}
		if _, err := m.Exec(ctx, box, agent, "true"); !errors.Is(err, ErrNotRunning) {
			t.Errorf("Exec: err = %v, want ErrNotRunning", err)
		}
		if _, err := m.Address(ctx, box); !errors.Is(err, ErrNotRunning) {
			t.Errorf("Address: err = %v, want ErrNotRunning", err)
		}
		// A forced restart is the recovery for anything; it must also
		// work when the instance happens to be down.
		if err := m.Restart(ctx, box, true); err != nil {
			t.Fatalf("Restart: %v", err)
		}
		mustExec(t, ctx, m, box, agent, "true")

		if _, err := m.incus(ctx, lifecycleTimeout, "stop", "--force", name); err != nil {
			t.Fatal(err)
		}
		if err := m.Start(ctx, box); err != nil {
			t.Fatalf("Start: %v", err)
		}
		mustExec(t, ctx, m, box, agent, "true")
		if err := m.Start(ctx, box); err != nil {
			t.Errorf("Start of a running instance: %v", err)
		}

		if _, err := m.incus(ctx, lifecycleTimeout, "stop", "--force", name); err != nil {
			t.Fatal(err)
		}
		if created, err := m.Ensure(ctx, spec); err != nil || created {
			t.Fatalf("Ensure = %v, %v; want the stopped instance started", created, err)
		}
		mustExec(t, ctx, m, box, agent, "true")
	})

	t.Run("a frozen instance", func(t *testing.T) {
		if _, err := m.incus(ctx, lifecycleTimeout, "pause", name); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Exec(ctx, box, agent, "true"); !errors.Is(err, ErrNotRunning) {
			t.Errorf("Exec: err = %v, want ErrNotRunning", err)
		}
		if err := m.Restart(ctx, box, true); err != nil {
			t.Fatalf("Restart: %v", err)
		}
		mustExec(t, ctx, m, box, agent, "true")
	})

	t.Run("a spec that no longer fits", func(t *testing.T) {
		// A built box's instance no longer carries the building mark; one
		// that still does is unfinished, and Ensure would make it afresh.
		if err := m.Finished(ctx, box); err != nil {
			t.Fatalf("Finished: %v", err)
		}
		asVM := spec
		asVM.Type = TypeVM
		if created, err := m.Ensure(ctx, asVM); created || !errors.Is(err, ErrMismatch) {
			t.Errorf("Ensure = %v, %v; want ErrMismatch", created, err)
		}
	})

	t.Run("Delete", func(t *testing.T) {
		for range 2 { // deleting what is gone is fine
			if err := m.Delete(ctx, box); err != nil {
				t.Fatalf("Delete: %v", err)
			}
		}
		if status, err := m.Status(ctx, box); err != nil || status.Exists {
			t.Errorf("Status after Delete = %+v, %v", status, err)
		}
		if _, err := m.Exec(ctx, box, agent, "true"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Exec: err = %v, want ErrNotFound", err)
		}
		if err := m.Start(ctx, box); !errors.Is(err, ErrNotFound) {
			t.Errorf("Start: err = %v, want ErrNotFound", err)
		}
		if list, err := m.List(ctx); err != nil || len(list) != 0 {
			t.Errorf("List = %+v, %v; want nothing", list, err)
		}
		if _, err := os.Stat(filepath.Join(m.home(box), "made-inside.txt")); err != nil {
			t.Errorf("deleting the instance must leave its state alone: %v", err)
		}
	})
}

// A creation that fails after the instance was made must leave nothing
// behind. The mount is what fails here: Incus refuses a workspace outside
// the directories the restricted project may mount.
func TestIntegrationFailedCreationIsCleanedUp(t *testing.T) {
	m := newIntegrationManager(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// A real folder, but not one the restricted project may mount.
	m.workspace = t.TempDir()

	created, err := m.Ensure(ctx, Spec{Box: "doomed", Type: TypeContainer, Image: integrationImage, Internet: true})
	if created || err == nil || !strings.Contains(err.Error(), "config device add") {
		t.Fatalf("Ensure = %v, %v; want the mount to fail", created, err)
	}
	t.Logf("Ensure failed as it should: %v", err)
	if status, err := m.Status(ctx, "doomed"); err != nil || status.Exists {
		t.Errorf("the half-made instance is still there: %+v, %v", status, err)
	}
}

// A virtual machine takes a while until its agent runs commands. Ensure and
// Restart have to wait for it, and the workspace has to be shared there too,
// where it goes over virtiofs instead of a bind mount.
func TestIntegrationVM(t *testing.T) {
	m := newIntegrationManager(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	const box = "vmbox"
	spec := Spec{Box: box, Type: TypeVM, Image: integrationImage, Internet: true, CPU: 2, Memory: "1GiB"}
	agent := ExecOptions{}

	created, err := m.Ensure(ctx, spec)
	if err != nil || !created {
		t.Fatalf("Ensure = %v, %v; want a new instance", created, err)
	}
	// No waiting here: Ensure promised the VM is usable.
	if got, want := mustExec(t, ctx, m, box, agent, "id", "-u"), fmt.Sprint(os.Getuid()); got != want {
		t.Errorf("id -u = %s, want %s", got, want)
	}
	if got := mustExec(t, ctx, m, box, agent, "nproc"); got != "2" {
		t.Errorf("nproc = %s, want the limit of 2", got)
	}
	status, err := m.Status(ctx, box)
	if err != nil || !status.Running || status.Type != TypeVM || status.IPv4 == "" {
		t.Errorf("Status = %+v, %v", status, err)
	}

	if err := m.CheckWorkspace(ctx, box); err != nil {
		t.Errorf("CheckWorkspace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(m.workspace, "made-outside.txt"), []byte("from outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := mustExec(t, ctx, m, box, agent, "cat", filepath.Join(m.workspace, "made-outside.txt")); got != "from outside" {
		t.Errorf("the agent user read %q from a file the host wrote", got)
	}

	short, cancelShort := context.WithTimeout(ctx, 2*time.Second)
	defer cancelShort()
	if _, err := m.Exec(short, box, agent, "sleep", "600"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Exec past its deadline: err = %v", err)
	}
	if result, err := m.Exec(ctx, box, agent, "pgrep", "-x", "sleep"); err != nil || result.ExitCode != 1 {
		t.Errorf("the command survived its timeout: pgrep = %+v, %v", result, err)
	}

	// The forced restart is the recovery for a VM that hangs.
	if err := m.Restart(ctx, box, true); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if got := mustExec(t, ctx, m, box, agent, "cat", filepath.Join(m.workspace, "made-outside.txt")); got != "from outside" {
		t.Errorf("after the restart the workspace reads %q", got)
	}

	if err := m.Delete(ctx, box); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if status, err := m.Status(ctx, box); err != nil || status.Exists {
		t.Errorf("Status after Delete = %+v, %v", status, err)
	}
}

// What an instance sees of the workspace and the host, in a container and in
// a virtual machine (where the folders go over virtiofs): the workspace
// read-only, its own state and share folder writable, no other box's
// state at all, read-only folders and mounts it cannot change, and no way
// to reach another instance over the network. A box with a writable
// workspace still cannot change the read-only folders or see another
// state. An instance made without these is brought up to date by the next
// Ensure. Root inside may remount; what it manages is only recorded.
func TestIntegrationMountsAndIsolation(t *testing.T) {
	for _, kind := range []string{TypeContainer, TypeVM} {
		t.Run(kind, func(t *testing.T) {
			var shared string
			m := newIntegrationManager(t, func(workspace string, o *Options) {
				// Restricted projects mount only below the user's home, so
				// the outside folder sits next to the workspace.
				shared = workspace + "-shared"
				if err := os.Mkdir(shared, 0o755); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.RemoveAll(shared) })
				o.ReadOnly = []string{filepath.Join(workspace, "modules", "memory")}
				o.Mounts = []Mount{{Source: shared, Path: "/opt/claw/shared"}}
			})
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
			defer cancel()
			w := m.workspace
			for path, content := range map[string]string{
				"state/other/.bashrc": "the other box's", "modules/memory/note.md": "a note",
				"share/other/report.txt": "shared by another", "tasks/1/in/offer.txt": "an input",
			} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(w, path)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(w, path), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(shared, "skill.md"), []byte("a skill"), 0o644); err != nil {
				t.Fatal(err)
			}

			spec := Spec{Box: "box", Type: kind, Image: integrationImage, Internet: true, CPU: 1, Memory: "1GiB"}
			if created, err := m.Ensure(ctx, spec); err != nil || !created {
				t.Fatalf("Ensure = %v, %v", created, err)
			}
			agent := ExecOptions{Dir: w}
			refused := func(t *testing.T, box string, paths ...string) {
				t.Helper()
				for _, path := range paths {
					if result, err := m.Exec(ctx, box, agent, "touch", path); err != nil || result.ExitCode == 0 {
						t.Errorf("touch %s in %s: %+v, %v; want it refused", path, box, result, err)
					}
				}
			}
			check := func(t *testing.T) {
				t.Helper()
				mustExec(t, ctx, m, "box", agent, "sh", "-c", `echo mine > state/box/settings && echo out > share/box/result.txt`)
				if got := mustExec(t, ctx, m, "box", agent, "ls", "-A", "state"); got != "box" {
					t.Errorf("state shows %q inside, want only the box's own", got)
				}
				if got := mustExec(t, ctx, m, "box", agent, "cat", "modules/memory/note.md", "/opt/claw/shared/skill.md", "share/other/report.txt", "tasks/1/in/offer.txt"); got != "a notea skillshared by anotheran input" {
					t.Errorf("the readable folders read %q", got)
				}
				refused(t, "box", "planted", "tasks/1/in/planted", "tasks/planted", "share/other/planted", "share/planted",
					"state/planted", "modules/memory/planted", "/opt/claw/shared/planted")
				for _, path := range []string{"state/box/settings", "share/box/result.txt"} {
					info, err := os.Stat(filepath.Join(w, path))
					if err != nil || int(info.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
						t.Errorf("%s on the host: %v, %v; want it owned by uid %d", path, info, err, os.Getuid())
					}
				}
				if err := m.CheckWorkspace(ctx, "box"); err != nil {
					t.Errorf("CheckWorkspace: %v", err)
				}
			}
			check(t)

			// Root may take the mounts down. This is a documented
			// limit, not something the test holds Incus to.
			remount := "mount -o remount,rw " + w + " && touch " + w + "/root-was-here"
			if result, err := m.Exec(ctx, "box", ExecOptions{Root: true}, "sh", "-c", remount); err == nil {
				_, written := os.Stat(filepath.Join(w, "root-was-here"))
				t.Logf("%s: root remounting the workspace writable: exit %d, %s; a file reached the host: %v",
					kind, result.ExitCode, bytes.TrimSpace(result.Stderr), written == nil)
				os.Remove(filepath.Join(w, "root-was-here"))
			}

			// An instance from before: no other mounts, no isolation. It is
			// stopped for the change, as a virtual machine loses track of
			// a folder taken away while it runs.
			name := m.prefix + "box"
			if _, err := m.incus(ctx, lifecycleTimeout, "stop", "--force", name); err != nil {
				t.Fatal(err)
			}
			for _, d := range m.devices(spec)[1:] {
				if _, err := m.incus(ctx, queryTimeout, "config", "device", "remove", name, d.name); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := m.incus(ctx, queryTimeout, "config", "device", "set", name, "eth0", portIsolation+"=false"); err != nil {
				t.Fatal(err)
			}
			if err := m.Start(ctx, "box"); err != nil {
				t.Fatal(err)
			}
			if got := mustExec(t, ctx, m, "box", agent, "ls", "-A", "state"); !strings.Contains(got, "other") {
				t.Fatalf("without its mounts the instance sees %q in state", got)
			}
			if created, err := m.Ensure(ctx, spec); err != nil || created {
				t.Fatalf("Ensure of the older instance = %v, %v", created, err)
			}
			check(t)

			if kind != TypeContainer {
				return
			}
			// A box with a writable workspace, which a second
			// instance is: it writes the workspace, but not the read-only
			// folders, and sees no other state. It cannot reach the first
			// instance; the host can.
			peer := Spec{Box: "peer", Type: TypeContainer, Image: integrationImage, Internet: true, WritableWorkspace: true}
			if created, err := m.Ensure(ctx, peer); err != nil || !created {
				t.Fatalf("Ensure peer = %v, %v", created, err)
			}
			mustExec(t, ctx, m, "peer", agent, "sh", "-c", "echo sorted > tasks/1/in/sorted.txt && touch share/box/from-peer")
			if got := mustExec(t, ctx, m, "peer", agent, "ls", "-A", "state"); got != "peer" {
				t.Errorf("state shows %q in the writable box, want only its own", got)
			}
			refused(t, "peer", "modules/memory/planted", "state/planted", "/opt/claw/shared/planted")
			address, err := m.Address(ctx, "box")
			if err != nil {
				t.Fatal(err)
			}
			if out, err := exec.CommandContext(ctx, "ping", "-c", "1", "-W", "3", address).CombinedOutput(); err != nil {
				t.Errorf("the host cannot reach the instance at %s: %v: %s", address, err, out)
			}
			if result, err := m.Exec(ctx, "peer", ExecOptions{Root: true}, "ping", "-c", "2", "-W", "2", address); err != nil || result.ExitCode == 0 {
				t.Errorf("another instance reached %s: %+v, %v", address, result, err)
			}
		})
	}
}

// A port a spec exposes answers on the host's 127.0.0.1, in a container
// (a proxy device) and in a virtual machine (the kernel's relay). Incus
// refuses proxy devices in a restricted project unless
// restricted.devices.proxy allows them, which bootstrap sets for Claw's
// project; where the test's project does not, the container's case is
// skipped. The relay needs no device, so the virtual machine's always runs.
func TestIntegrationExpose(t *testing.T) {
	for _, kind := range []string{TypeContainer, TypeVM} {
		t.Run(kind, func(t *testing.T) {
			m := newIntegrationManager(t)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
			defer cancel()
			port := 20000 + int(time.Now().UnixNano()%20000)
			spec := Spec{Box: "view", Type: kind, Image: integrationImage, Internet: true, CPU: 1, Memory: "1GiB", Expose: []int{port}}
			if _, err := m.Ensure(ctx, spec); err != nil {
				if strings.Contains(err.Error(), "proxy") && strings.Contains(strings.ToLower(err.Error()), "forbid") ||
					strings.Contains(err.Error(), "restricted") {
					t.Skipf("this Incus project does not allow proxy devices (restricted.devices.proxy): %v", err)
				}
				t.Fatalf("Ensure: %v", err)
			}
			if kind == TypeVM {
				// A virtual machine's port is the kernel's relay, not a
				// proxy device, so this project can test it too.
				relayed, stopRelay := context.WithCancel(ctx)
				defer stopRelay()
				go m.Relay(relayed, "view", port)
			}
			// A one-line server on every address of the instance.
			mustExec(t, ctx, m, "view", ExecOptions{Root: true}, "systemd-run", "--unit=exposed",
				"systemd-socket-activate", "--listen="+strconv.Itoa(port), "--accept", "--inetd", "echo", "exposed")
			var got string
			deadline := time.Now().Add(time.Minute)
			for time.Now().Before(deadline) {
				conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 3*time.Second)
				if err == nil {
					conn.SetReadDeadline(time.Now().Add(3 * time.Second))
					reply, _ := io.ReadAll(conn)
					conn.Close()
					if got = strings.TrimSpace(string(reply)); got == "exposed" {
						return
					}
				}
				time.Sleep(time.Second)
			}
			t.Errorf("127.0.0.1:%d answered %q, want the instance's reply", port, got)
		})
	}
}
