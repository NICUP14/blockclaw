package vm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"blockclaw/internal/paths"
)

// What an instance sees of the host, and of the other instances.
//
// Every instance mounts the workspace read-only, unless its spec asks for
// a writable one (WritableWorkspace, which only boxes in root's
// folder may). On top of it:
//
//   - the folder of box states is covered by a read-only view that
//     holds nothing but the box's own (empty) mount point, and the
//     box's state is mounted on that, writable. A program in one
//     instance can therefore neither read another box's logins nor
//     plant a startup file there that would run in the other instance;
//   - the box's own folder in the share folder is mounted writable;
//     the rest of the share folder is read through the workspace;
//   - the folders in Options.ReadOnly are mounted over themselves
//     read-only, which matters where the workspace is writable;
//   - each of Options.Mounts appears read-only at its path;
//   - each port in the spec's Expose is offered on the host's 127.0.0.1: a
//     container's by a proxy device, a virtual machine's by Relay, which
//     the kernel runs.
//
// These are mounts inside the instance, so they bind the agent's user and
// whatever runs as it. Root inside an instance can unmount them and reach
// what lies below: the other boxes' states, read-only like the rest
// of the workspace. Whether root can also remount the workspace writable
// is up to Incus, not this package; the integration test records what it
// finds. Recipes run as root, so a recipe is trusted with every box's
// state; tools run as the agent's user.
//
// Each instance's network port is isolated on its bridge, so instances
// cannot reach each other, while the host still reaches every one of them.

// Mount is a folder on the host that every instance sees read-only.
type Mount struct {
	// Source is the folder on the host, outside the workspace. It must
	// exist.
	Source string
	// Path is where instances see it, also outside the workspace.
	Path string
}

// Names of the devices this package gives an instance. Read-only folders,
// mounts and exposed ports are named after their path or port, so a name
// never changes its meaning.
const (
	workspaceDevice = "workspace"
	// stateDevice covers the folder of box states with the
	// box's view of it.
	stateDevice = "state"
	// homeDevice mounts the box's state onto its place in that view.
	homeDevice = "home"
	// shareDevice mounts the box's own share folder writable.
	shareDevice    = "share"
	readOnlyPrefix = "readonly-"
	mountPrefix    = "mount-"
	exposePrefix   = "expose-"
)

// viewsFolder holds, inside the folder of box states, the view each
// box gets of that folder: views/<box>/<box>/, an empty
// mount point. A box name never starts with a dot, so it cannot clash.
const viewsFolder = ".views"

// portIsolation keeps an instance's port on the bridge from exchanging
// anything with other isolated ports, which every instance's port is.
const portIsolation = "security.port_isolation"

// device is one disk or proxy device, as Incus takes it and lists it.
type device struct {
	name, kind string
	// settings are the device's keys, without its type.
	settings map[string]string
}

// args spells the device for "incus config device add".
func (d device) args() []string {
	var args []string
	for _, key := range []string{"source", "path", "readonly", "listen", "connect", "bind", "nat"} {
		if value, set := d.settings[key]; set {
			args = append(args, key+"="+value)
		}
	}
	return args
}

// matches reports whether a listed device is this one: every key this
// package sets has its value, and neither boolean it may set (readonly,
// nat) is on where it should be off. Other keys are left alone.
func (d device) matches(listed map[string]string) bool {
	if listed["type"] != d.kind {
		return false
	}
	for key, want := range d.settings {
		if listed[key] != want {
			return false
		}
	}
	for _, flag := range []string{"readonly", "nat"} {
		if _, set := d.settings[flag]; !set && listed[flag] == "true" {
			return false
		}
	}
	return true
}

func disk(name, source, path string, readOnly bool) device {
	settings := map[string]string{"source": source, "path": path}
	if readOnly {
		settings["readonly"] = "true"
	}
	return device{name: name, kind: "disk", settings: settings}
}

// proxy offers a container's port on the host's 127.0.0.1, at the same
// number, connecting to the port on the container's own loopback. A
// virtual machine's ports are relayed by the kernel instead (Relay).
func proxy(port int) device {
	settings := map[string]string{"listen": fmt.Sprintf("tcp:127.0.0.1:%d", port), "connect": fmt.Sprintf("tcp:127.0.0.1:%d", port), "bind": "host"}
	return device{name: fmt.Sprintf("%s%d", exposePrefix, port), kind: "proxy", settings: settings}
}

// home returns a box's state in the workspace.
func (m *Manager) home(box string) string {
	return filepath.Join(m.homes(), box)
}

// homes returns the folder that holds every box's state.
func (m *Manager) homes() string { return filepath.Join(m.workspace, paths.StatesFolder) }

// share returns the one share folder a box's instance may write.
func (m *Manager) share(box string) string { return filepath.Join(m.shares(), box) }

// shares returns the folder that holds every box's share folder.
func (m *Manager) shares() string { return filepath.Join(m.workspace, paths.SharesFolder) }

// view returns the folder a box's instance sees in place of homes().
func (m *Manager) view(box string) string {
	return filepath.Join(m.homes(), viewsFolder, box)
}

// devices lists the devices a spec's instance has, the workspace first.
// Incus mounts disks in the order of their paths, a folder before what
// lies inside it, whatever the order they were added in.
func (m *Manager) devices(spec Spec) []device {
	box := spec.Box
	devices := []device{
		disk(workspaceDevice, m.workspace, m.workspace, !spec.WritableWorkspace),
		disk(stateDevice, m.view(box), m.homes(), true),
		disk(homeDevice, m.home(box), m.home(box), false),
		disk(shareDevice, m.share(box), m.share(box), false),
	}
	for _, folder := range m.readOnly {
		devices = append(devices, disk(deviceName(readOnlyPrefix, folder), folder, folder, true))
	}
	for _, mount := range m.mounts {
		devices = append(devices, disk(deviceName(mountPrefix, mount.Path), mount.Source, mount.Path, true))
	}
	// A virtual machine's ports are offered by Relay instead (relay.go).
	if spec.Type != TypeVM {
		for _, port := range spec.Expose {
			devices = append(devices, proxy(port))
		}
	}
	return devices
}

// deviceName names a device after the path it mounts.
func deviceName(prefix, path string) string {
	sum := sha256.Sum256([]byte(path))
	return prefix + hex.EncodeToString(sum[:6])
}

// ours reports whether a device is one this package manages, so that one
// it no longer wants can be removed.
func ours(name string) bool {
	switch name {
	case workspaceDevice, stateDevice, homeDevice, shareDevice:
		return true
	}
	return strings.HasPrefix(name, readOnlyPrefix) || strings.HasPrefix(name, mountPrefix) || strings.HasPrefix(name, exposePrefix)
}

// changes lists the incus commands that give an instance the devices this
// version wants: stale or altered devices removed, missing ones added, and
// its network port isolated. Nothing is listed for an instance that is up
// to date.
func (m *Manager) changes(found instance, spec Spec) [][]string {
	wanted := m.devices(spec)
	var changes [][]string
	for _, name := range slices.Sorted(maps.Keys(found.ExpandedDevices)) {
		if !ours(name) {
			continue
		}
		at := slices.IndexFunc(wanted, func(d device) bool { return d.name == name })
		if at < 0 || !wanted[at].matches(found.ExpandedDevices[name]) {
			changes = append(changes, []string{"config", "device", "remove", found.Name, name})
		}
	}
	for _, d := range wanted {
		if listed, has := found.ExpandedDevices[d.name]; has && d.matches(listed) {
			continue
		}
		changes = append(changes, append([]string{"config", "device", "add", found.Name, d.name, d.kind}, d.args()...))
	}
	if nic := found.interfaceDevice(); nic != "" && found.ExpandedDevices[nic][portIsolation] != "true" {
		changes = append(changes, []string{"config", "device", "set", found.Name, nic, portIsolation + "=true"})
	}
	return changes
}

// prepareFolders makes sure every folder an instance of the box mounts
// is there, and that none inside the workspace is reached through a
// symbolic link: Incus would follow one, and the agent could have planted
// it to mount, say, another box's home in place of a read-only folder.
func (m *Manager) prepareFolders(box string) error {
	inside := append([]string{m.home(box), filepath.Join(m.view(box), box), m.share(box)}, m.readOnly...)
	workspace, err := os.OpenRoot(m.workspace)
	if err != nil {
		return fmt.Errorf("opening the workspace: %w", err)
	}
	defer workspace.Close()
	realWorkspace := resolved(m.workspace)
	for _, folder := range inside {
		relative, err := filepath.Rel(m.workspace, folder)
		if err != nil {
			return err
		}
		// Through the root, a link cannot make this create anything
		// outside the workspace.
		if err := workspace.MkdirAll(relative, 0o755); err != nil {
			return fmt.Errorf("creating %s for the instances: %w", folder, err)
		}
		if real := resolved(folder); real != filepath.Join(realWorkspace, relative) {
			return fmt.Errorf("%s leads to %s through a symbolic link, so it cannot be mounted: replace the link with a folder", folder, real)
		}
	}
	for _, mount := range m.mounts {
		if info, err := os.Stat(mount.Source); err != nil || !info.IsDir() {
			return fmt.Errorf("%s, which every instance sees at %s, is not a folder on the host (%v); run claw bootstrap", mount.Source, mount.Path, err)
		}
	}
	return nil
}

// checkMountOptions refuses read-only folders and mounts that would not do
// what they say, or that would hand an instance more than they should.
func (m *Manager) checkMountOptions() error {
	for _, folder := range m.readOnly {
		switch {
		case !isCleanAbs(folder) || folder == m.workspace || !isInside(folder, m.workspace):
			return fmt.Errorf("ReadOnly folder %q must be an absolute, clean path inside the workspace %s", folder, m.workspace)
		case isInside(folder, m.homes()) || isInside(m.homes(), folder):
			return fmt.Errorf("ReadOnly folder %s overlaps the box states in %s, which every instance sees its own way", folder, m.homes())
		case isInside(folder, m.shares()) || isInside(m.shares(), folder):
			return fmt.Errorf("ReadOnly folder %s overlaps the share folder %s, where every instance writes its own", folder, m.shares())
		}
	}
	seen := map[string]bool{}
	for _, mount := range m.mounts {
		switch {
		case !isCleanAbs(mount.Source) || !isCleanAbs(mount.Path) || mount.Source == "/" || mount.Path == "/":
			return fmt.Errorf("mount %s at %s: both must be absolute, clean paths below the root", mount.Source, mount.Path)
		case isInside(mount.Source, m.workspace) || isInside(m.workspace, mount.Source):
			return fmt.Errorf("mount %s overlaps the workspace %s; list a folder inside it under ReadOnly", mount.Source, m.workspace)
		case isInside(m.confDir, mount.Source):
			return fmt.Errorf("mount %s holds the Incus client configuration %s, which no instance may see", mount.Source, m.confDir)
		case isInside(mount.Path, m.workspace) || isInside(m.workspace, mount.Path):
			return fmt.Errorf("mount %s at %s would cover part of the workspace %s", mount.Source, mount.Path, m.workspace)
		case seen[mount.Path]:
			return fmt.Errorf("two mounts at %s", mount.Path)
		}
		seen[mount.Path] = true
	}
	return nil
}

// apply runs the commands changes listed, then starts the instance and waits
// until it can be used. A running instance is stopped first: a virtual
// machine mounts folders added while it runs in the order they came, which
// can put a folder over one meant to lie on top of it.
func (m *Manager) apply(ctx context.Context, found instance, changes [][]string) error {
	if found.Status == incusRunning || found.Status == incusFrozen {
		if err := m.stop(ctx, found.Name); err != nil {
			return err
		}
	}
	for _, change := range changes {
		if _, err := m.incus(ctx, lifecycleTimeout, change...); err != nil {
			return err
		}
	}
	if _, err := m.incus(ctx, lifecycleTimeout, "start", found.Name); err != nil {
		return err
	}
	return m.waitReady(ctx, found.Name)
}

// stop shuts an instance down, cleanly if it can, so an application writing
// in its home is not cut off mid-write, and forcibly if it does not stop.
func (m *Manager) stop(ctx context.Context, name string) error {
	if _, err := m.incus(ctx, lifecycleTimeout, "stop", name, "--timeout", "60"); err == nil {
		return nil
	}
	_, err := m.incus(ctx, lifecycleTimeout, "stop", name, "--force")
	return err
}
