// Package setup prepares a host for Claw and checks that it is sound.
//
// Bootstrap sets up a fresh host, Arch-based or Debian 13 and later, in
// one run: packages, the claw user, the filesystem split, AppArmor
// profiles, the Incus project and the service unit. Every step looks at the current state first, so a
// second run changes nothing.
//
// Doctor verifies the same things without changing any of them.
package setup

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"blockclaw/internal/config"
	"blockclaw/internal/paths"
	"blockclaw/internal/secrets"
	"blockclaw/internal/vm"
)

// Names fixed by the design.
const (
	// ServiceUser is the one unprivileged user the whole stack runs as.
	ServiceUser = "claw"
	// BinaryPath is where bootstrap installs the kernel's binary from a
	// checkout, owned by root.
	BinaryPath = "/usr/local/bin/claw"
	// PackagedBinary is where the distribution package puts the binary.
	// When it is there, the package manager owns the binary and the
	// units, and bootstrap leaves both to it (Host.Packaged).
	PackagedBinary = "/usr/bin/claw"
	// PackagedUnitDir holds the units the distribution package installs.
	PackagedUnitDir = "/usr/lib/systemd/system"
	// PackagedBlocks holds the blocks the distribution package ships,
	// with their install and uninstall scripts: root's, read-only.
	PackagedBlocks = "/usr/share/blockclaw/blocks"
	// LiteLLMDir is where the pinned model gateway is installed, owned by root.
	LiteLLMDir = "/usr/local/lib/claw/litellm"
	// AppArmorDir holds the profiles AppArmor loads at boot.
	AppArmorDir = "/etc/apparmor.d"
	// UnitDir holds the system units.
	UnitDir = "/etc/systemd/system"
	// lsmFile lists the security modules the running kernel has active.
	lsmFile = "/sys/kernel/security/lsm"
	// rootIDRange lets root map the ids of unprivileged containers.
	rootIDRange = "root:1000000:1000000000"
)

// Host is everything bootstrap and doctor touch on the machine. The zero
// value plus NewHost is the real machine; tests point Root at a temporary
// folder and replace Run.
type Host struct {
	// Root is put in front of every path. It is "" on a real host.
	Root string
	// Run executes a command and returns its combined output.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Chown changes a path's owner. Tests replace it with a recorder.
	Chown func(path string, uid, gid int) error
	// Owner returns the uid and gid a path belongs to.
	Owner func(path string) (uid, gid int, err error)
	// Lookup returns the uid and gid of a user, or ok=false.
	Lookup func(name string) (uid, gid int, ok bool)
	// Files is the tree of shipped files (the root package's Files).
	Files fs.FS
	// Docs is Claw's documentation (the root package's Docs), installed
	// as the guide skill's reference files.
	Docs fs.FS
	// Layout names Claw's folders.
	Layout paths.Layout
	// Features lists the names config.yaml can switch under features
	// (kernel.Features). Doctor checks config.yaml against it.
	Features []string
	// ModulePrompts are the modules' own instructions files, by module
	// (kernel.ModulePrompts): bootstrap installs each module's to
	// /etc/claw/prompts/<module>, as it installs etc/prompts, and doctor
	// checks that they are there.
	ModulePrompts map[string]fs.FS
	// CheckChannel reports what is wrong with a chat channel's entry in
	// config.yaml, by its adapter (kernel.CheckChatChannel). Doctor runs
	// it on every channel.
	CheckChannel func(name string, settings config.Channel) error
	// Secrets is the credential store, sealed to the TPM. Tests point it
	// at a folder and stand in for systemd-creds.
	Secrets *secrets.Sealer
	// AsRoot reports whether the checks run as root; nil means the real
	// effective user. Tests set it.
	AsRoot func() bool
	// Out receives the progress report.
	Out io.Writer
}

// NewHost returns the real machine.
func NewHost(files, docs fs.FS, layout paths.Layout, out io.Writer) *Host {
	h := &Host{Files: files, Docs: docs, Layout: layout, Out: out, Run: runCommand, Chown: os.Chown, Owner: ownerOf, Lookup: lookupUser,
		Secrets: secrets.NewSealer()}
	return h
}

// ownerOf reads a path's owner from the filesystem.
func ownerOf(path string) (int, int, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("the owner of %s cannot be read on this system", path)
	}
	return int(stat.Uid), int(stat.Gid), nil
}

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	output, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

func lookupUser(name string) (int, int, bool) {
	found, err := user.Lookup(name)
	if err != nil {
		return 0, 0, false
	}
	uid, _ := strconv.Atoi(found.Uid)
	gid, _ := strconv.Atoi(found.Gid)
	return uid, gid, true
}

// at returns a path on the host, below Root.
func (h *Host) at(path string) string { return filepath.Join(h.Root, path) }

// Packaged reports whether Claw was installed by the distribution
// package: its binary is at PackagedBinary.
func (h *Host) Packaged() bool {
	_, err := os.Stat(h.at(PackagedBinary))
	return err == nil
}

// BlocksDir is the folder whose install and uninstall scripts `claw
// install` and `claw uninstall` run: the blocks of the build that runs.
// A binary built in a checkout (bin/claw) has the checkout's blocks/
// beside it; the package's has PackagedBlocks.
func (h *Host) BlocksDir(executable string) (string, error) {
	dir := filepath.Join(filepath.Dir(filepath.Dir(executable)), "blocks")
	if _, err := os.Stat(filepath.Join(dir, "install")); err == nil {
		return dir, nil
	}
	if h.Packaged() {
		return h.at(PackagedBlocks), nil
	}
	return "", fmt.Errorf("no blocks beside %s, and BlockClaw was not installed from a package; "+
		"from the repository's checkout run: sudo bin/claw install <name>", executable)
}

// binaryPath is where the kernel's binary is on this host.
func (h *Host) binaryPath() string {
	if h.Packaged() {
		return PackagedBinary
	}
	return BinaryPath
}

// BootstrapOptions adjusts a bootstrap run.
type BootstrapOptions struct {
	// Update also replaces shipped prompts, skills, recipes and manifests
	// that differ from this binary's. The files the owner edits
	// (ownerEdits: config.yaml, rules.yaml, litellm.yaml, the kernel's and
	// each module's settings and the shipped jobs) are never replaced; one
	// missing is installed. From the kernel's and each module's settings it
	// removes the keys the shipped ones no longer have, keeping the owner's
	// file as <name>.before-update (removeUnknownKeys), unless Force
	// replaces the file anyway.
	Update bool
	// Force replaces every shipped file that differs, the owner's too:
	// the files the owner edits and the AppArmor profiles. Each
	// file it replaces is kept beside it as <name>.before-force. Data and
	// secrets are never touched.
	Force bool
	// Binary is the running executable, to be installed at BinaryPath.
	Binary string
}

// step is one part of the bootstrap. It reports whether it changed anything.
type step struct {
	name string
	run  func(ctx context.Context) (changed bool, err error)
}

// Bootstrap sets the host up. It keeps going after a failed step, so one
// run shows everything that needs attention, and returns an error if any
// step failed.
func (h *Host) Bootstrap(ctx context.Context, opts BootstrapOptions) error {
	// A host Claw cannot run on stops here, before anything is changed.
	if _, err := h.checkSystem(ctx); err != nil {
		fmt.Fprintf(h.Out, "FAIL     system: %v\n", err)
		return errors.New("this host cannot run Claw: see the line above")
	}
	steps := []step{
		{"packages", h.installPackages},
		{"AppArmor is active", h.checkAppArmorActive},
		{"user " + ServiceUser, h.createUser},
		{"id mappings", h.allowIDMappings},
		{"folders", h.createFolders},
		{"secret requests", func(context.Context) (bool, error) {
			return false, secrets.CheckRequestFolder(h.at(h.Layout.SecretRequests()))
		}},
		{"configuration in " + h.Layout.Etc, func(ctx context.Context) (bool, error) { return h.installConfiguration(opts) }},
		{"binary", func(context.Context) (bool, error) { return h.installBinary(opts.Binary) }},
		{"model gateway (pinned)", h.installLiteLLM},
		{"model gateway key", h.createGatewayKey},
		{"AppArmor profiles", h.installProfiles},
		{"Incus", h.setUpIncus},
		{"offline network", h.setUpOfflineNetwork},
		{"firewall", h.openFirewall},
		{"service units", h.installUnits},
		{"model gateway secrets", h.SyncGatewayCredentials},
	}
	if opts.Force {
		// Right after the configuration step, so the steps that read
		// config.yaml and litellm.yaml read the shipped ones.
		at := slices.IndexFunc(steps, func(s step) bool { return strings.HasPrefix(s.name, "configuration") }) + 1
		steps = slices.Insert(steps, at, step{"shipped files replaced (--force)", h.forceShippedFiles})
	}

	failed := 0
	for _, step := range steps {
		changed, err := step.run(ctx)
		var warned warning
		switch {
		case errors.As(err, &warned):
			fmt.Fprintf(h.Out, "warn     %s: %v\n", step.name, warned.error)
		case err != nil:
			failed++
			fmt.Fprintf(h.Out, "FAIL     %s: %v\n", step.name, err)
		case changed:
			fmt.Fprintf(h.Out, "changed  %s\n", step.name)
		default:
			fmt.Fprintf(h.Out, "ok       %s\n", step.name)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d step(s) failed; fix them and run bootstrap again", failed)
	}
	return nil
}

// appArmorActive reports whether the running kernel has AppArmor on.
func (h *Host) appArmorActive() (bool, error) {
	modules, err := os.ReadFile(h.at(lsmFile))
	if err != nil {
		return false, fmt.Errorf("cannot read %s: %w", lsmFile, err)
	}
	return strings.Contains(","+strings.TrimSpace(string(modules))+",", ",apparmor,"), nil
}

// appArmorOff is what bootstrap and doctor say where AppArmor is off.
const appArmorOff = "not active, so Claw and its gateway run without their AppArmor profiles (systemd's sandbox still applies). " +
	"On Debian it is on by default; on Arch add the kernel parameter lsm=landlock,lockdown,yama,integrity,apparmor,bpf " +
	"to the bootloader (tools/deploy/host-prep.sh does this for GRUB) and reboot; where the bootloader is not yours to change, as on many a VPS, Claw runs without them"

// checkAppArmorActive never changes anything. Turning AppArmor on means
// editing the bootloader, which bootstrap deliberately leaves to the owner,
// and which is not always the owner's to change (a VPS). Without it the
// profiles are installed but not loaded: a warning, not a failure.
func (h *Host) checkAppArmorActive(context.Context) (bool, error) {
	active, err := h.appArmorActive()
	if err != nil {
		return false, err
	}
	if !active {
		return false, warning{errors.New(appArmorOff)}
	}
	return false, nil
}

// warning is a step's error that is reported, as warn, but does not fail
// the bootstrap: what it says works, but not as intended.
type warning struct{ error }

func (h *Host) createUser(ctx context.Context) (bool, error) {
	changed := false
	if _, _, exists := h.Lookup(ServiceUser); !exists {
		// The account can never be logged into: administration happens
		// from the owner's own account, so nothing in this user's home is
		// ever run on the host. Its home gets no skeleton files: the
		// folders step makes it, holding only the workspace.
		if _, err := h.Run(ctx, "useradd", "--no-create-home", "--home-dir", h.Layout.Home,
			"--user-group", "--shell", "/usr/bin/nologin", ServiceUser); err != nil {
			return false, err
		}
		changed = true
	}

	groups, err := h.Run(ctx, "id", "--groups", "--name", ServiceUser)
	if err != nil {
		return changed, err
	}
	member := map[string]bool{}
	for _, group := range strings.Fields(string(groups)) {
		member[group] = true
	}
	// incus only, never incus-admin: that group is root in all but name.
	if member["incus-admin"] {
		return changed, errors.New(ServiceUser + " is in the incus-admin group, which would let it escape its project; remove it: gpasswd --delete claw incus-admin")
	}
	if !member["incus"] {
		if _, err := h.Run(ctx, "usermod", "--append", "--groups", "incus", ServiceUser); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// allowIDMappings lets Incus map the service user's own id straight into
// containers, which is what makes files in the shared workspace belong to
// the same user on both sides.
func (h *Host) allowIDMappings(context.Context) (bool, error) {
	uid, gid, ok := h.Lookup(ServiceUser)
	if !ok {
		return false, errors.New("the " + ServiceUser + " user does not exist yet")
	}
	changed := false
	for file, entries := range map[string][]string{
		"/etc/subuid": {rootIDRange, fmt.Sprintf("root:%d:1", uid)},
		"/etc/subgid": {rootIDRange, fmt.Sprintf("root:%d:1", gid)},
	} {
		for _, entry := range entries {
			added, err := appendLine(h.at(file), entry)
			if err != nil {
				return changed, err
			}
			changed = changed || added
		}
	}
	return changed, nil
}

// appendLine adds a line to a file unless it is already there.
func appendLine(path, line string) (bool, error) {
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	for _, present := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(present) == line {
			return false, nil
		}
	}
	if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
		existing = append(existing, '\n')
	}
	return true, os.WriteFile(path, append(existing, []byte(line+"\n")...), 0o644)
}

// createFolders lays out the filesystem split.
func (h *Host) createFolders(ctx context.Context) (bool, error) {
	uid, gid, ok := h.Lookup(ServiceUser)
	if !ok {
		return false, errors.New("the " + ServiceUser + " user does not exist yet")
	}
	layout := h.Layout
	changed := false
	ensure := func(dir string, mode os.FileMode, owner, group int) error {
		path := h.at(dir)
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			if err := os.MkdirAll(path, mode); err != nil {
				return err
			}
			changed = true
		} else if err != nil {
			return err
		} else {
			uid, gid, err := h.Owner(path)
			if err == nil && info.Mode().Perm() == mode && uid == owner && gid == group {
				return nil
			}
			changed = true
		}
		if err := os.Chmod(path, mode); err != nil {
			return err
		}
		return h.Chown(path, owner, group)
	}

	// Configuration: root's, readable by the kernel, never writable by it.
	for _, dir := range []string{layout.Etc, layout.ProtectedAbilities(), layout.EtcSkills(), layout.EtcBoxes(), filepath.Join(layout.Etc, "prompts")} {
		if err := ensure(dir, 0o755, 0, 0); err != nil {
			return changed, err
		}
	}
	// State: the kernel's alone. No instance ever sees it.
	for _, dir := range []string{layout.State, layout.DBDir(), layout.ModulesDir(), layout.StateBoxes(), layout.StateSkills(), layout.IncusConf(), layout.SecretRequests()} {
		if err := ensure(dir, 0o700, uid, gid); err != nil {
			return changed, err
		}
	}
	// The claw user's home holds the workspace and nothing else. The
	// workspace is the agent's, read by every instance; each box
	// writes only its own folder of state and of share.
	// Modules make their own folders in it when they first open, and the
	// kernel each box's.
	for _, dir := range []string{layout.Home, layout.Workspace(), layout.TasksDir(), layout.ArchiveDir(),
		layout.Inbox(), layout.SharesDir(), layout.StatesDir(), layout.ModulesWorkspace()} {
		if err := ensure(dir, 0o755, uid, gid); err != nil {
			return changed, err
		}
	}
	moved, err := h.moveModuleFolders()
	if err != nil {
		return changed, err
	}
	changed = changed || moved

	// Safety net for ownership: whoever creates a file in the workspace,
	// the kernel's user can read and write it.
	acl := fmt.Sprintf("user:%s:rwX", ServiceUser)
	current, err := h.Run(ctx, "getfacl", "--absolute-names", "--default", h.at(layout.Workspace()))
	if err != nil || !givesDefaultACL(string(current), ServiceUser) {
		// The default ACL only: an entry in the folder's own ACL would
		// widen its group bits to the ACL mask (775), and the next run
		// would put 755 back and report a change.
		if _, err := h.Run(ctx, "setfacl", "--default", "--modify", acl, h.at(layout.Workspace())); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// givesDefaultACL reports whether getfacl's output for a folder's default
// ACL gives user every right. Asked for the default ACL alone (--default),
// getfacl prints its entries without the "default:" prefix.
func givesDefaultACL(getfacl, user string) bool {
	want := "user:" + user + ":rwx"
	for _, line := range strings.Split(getfacl, "\n") {
		line, _, _ = strings.Cut(line, "#")
		if line = strings.TrimSpace(line); line == want || line == "default:"+want {
			return true
		}
	}
	return false
}

// moveModuleFolders moves a module's folder from where versions before the
// workspace moved into .claw kept it (/home/claw/<module>) to its
// place in the workspace, unless that is there already. Whatever else
// those versions left in the home stays where it is, for the owner to
// delete (docs/operations.md).
func (h *Host) moveModuleFolders() (bool, error) {
	moved := false
	for _, name := range h.Features {
		old, current := h.at(filepath.Join(h.Layout.Home, name)), h.at(h.Layout.ModuleWorkspace(name))
		info, err := os.Lstat(old)
		if err != nil || !info.IsDir() {
			continue
		}
		if _, err := os.Lstat(current); err == nil {
			continue
		}
		if err := os.Rename(old, current); err != nil {
			return moved, fmt.Errorf("moving %s to %s: %w", old, current, err)
		}
		moved = true
	}
	return moved, nil
}

// ownerEdits reports whether a shipped file of etc/, by its path there, is
// one the owner edits in place, which an update leaves alone: Claw's
// configuration, policy and gateway configuration, the kernel's and each
// module's settings (kernel/config.yaml, <module>/config.yaml), and the
// jobs Claw ships (jobs/*.yaml), which the owner changes or switches off
// where they are installed.
func ownerEdits(relative string) bool {
	switch relative = filepath.ToSlash(relative); {
	case relative == "config.yaml", relative == "rules.yaml", relative == "litellm.yaml":
		return true
	case isSettings(relative):
		return true
	}
	return path.Dir(relative) == "jobs" && path.Ext(relative) == ".yaml"
}

// isSettings reports whether a shipped file of etc/, by its path there, is
// the kernel's or a module's settings file (kernel/config.yaml,
// <module>/config.yaml).
func isSettings(relative string) bool {
	relative = filepath.ToSlash(relative)
	return path.Base(relative) == paths.SettingsFile && strings.Count(relative, "/") == 1
}

// guide is where the documentation goes: the claw-guide skill's
// folder, which ships in etc/skills. The documents keep the layout they
// have in the repository (README.md at the top, the rest in docs/), so
// the links between them still lead somewhere.
const guide = "claw-guide"

// shippedTree is a folder of shipped files and where it goes on the host.
type shippedTree struct {
	files   fs.FS
	shipped string // the folder in files
	target  string
	// configuration marks Claw's configuration, where the files the
	// owner edits are kept on an update (ownerEdits).
	configuration bool
}

// shippedTrees are the shipped folders that go into /etc/claw: the etc/
// and boxes/ trees, and each module's prompts.
func (h *Host) shippedTrees() []shippedTree {
	trees := []shippedTree{
		{files: h.Files, shipped: "etc", target: h.Layout.Etc, configuration: true},
		{files: h.Files, shipped: "boxes", target: h.Layout.EtcBoxes()},
	}
	modules := make([]string, 0, len(h.ModulePrompts))
	for module := range h.ModulePrompts {
		modules = append(modules, module)
	}
	slices.Sort(modules)
	for _, module := range modules {
		trees = append(trees, shippedTree{files: h.ModulePrompts[module], shipped: ".", target: h.Layout.ModulePrompts(module)})
	}
	return trees
}

// installConfiguration copies the shipped trees into /etc/claw
// (shippedTrees), and the documentation into the guide skill's folder. A
// file that already exists is kept, unless Update is set and the file is
// one the owner does not edit.
func (h *Host) installConfiguration(opts BootstrapOptions) (bool, error) {
	update := opts.Update
	changed := false
	for _, tree := range h.shippedTrees() {
		installed, err := h.copyTree(tree, update, update && !opts.Force)
		if err != nil {
			return changed, err
		}
		changed = changed || installed
	}
	installed, err := h.installDocs(update)
	return changed || installed, err
}

// copyTree copies a shipped folder to the host as root-owned files. In
// Claw's configuration, the files the owner edits are kept on an
// update, and said so when they differ; with removeUnknown, the keys the
// shipped settings files no longer have are taken out of the owner's
// first (removeUnknownKeys).
func (h *Host) copyTree(tree shippedTree, update, removeUnknown bool) (bool, error) {
	changed := false
	shipped, target := tree.shipped, tree.target
	err := fs.WalkDir(tree.files, shipped, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(shipped, path)
		if err != nil {
			return err
		}
		destination := h.at(filepath.Join(target, relative))
		if entry.IsDir() {
			return os.MkdirAll(destination, 0o755)
		}
		content, err := fs.ReadFile(tree.files, path)
		if err != nil {
			return err
		}
		owners := tree.configuration && ownerEdits(relative)
		if removeUnknown && tree.configuration && isSettings(relative) {
			removed, err := h.removeUnknownKeys(destination, filepath.Join(target, relative), content)
			if err != nil {
				return err
			}
			changed = changed || removed
		}
		if owners && update {
			if existing, err := os.ReadFile(destination); err == nil && !bytes.Equal(existing, content) {
				fmt.Fprintf(h.Out, "         kept %s: yours differs from the shipped one; bootstrap --force takes the shipped one and keeps yours as %s\n",
					filepath.Join(target, relative), filepath.Base(relative)+ForceSuffix)
			}
		}
		installed, err := h.installFile(destination, content, update && !owners)
		changed = changed || installed
		return err
	})
	return changed, err
}

// installDocs puts every document into the guide skill's folder, at the
// same relative path it has in the repository.
func (h *Host) installDocs(update bool) (bool, error) {
	if h.Docs == nil {
		return false, nil
	}
	target := h.at(filepath.Join(h.Layout.EtcSkills(), guide))
	changed := false
	err := fs.WalkDir(h.Docs, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := fs.ReadFile(h.Docs, path)
		if err != nil {
			return err
		}
		destination := filepath.Join(target, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return err
		}
		installed, err := h.installFile(destination, content, update)
		changed = changed || installed
		return err
	})
	if err != nil {
		return changed, err
	}
	// The docs/ folder is Claw's own, not the owner's: a document the
	// binary no longer ships goes, so the agent never reads outdated text
	// (README.md an older bootstrap put there among them).
	stale, err := filepath.Glob(filepath.Join(target, "docs", "*.md"))
	if err != nil {
		return changed, err
	}
	for _, path := range stale {
		if _, err := fs.Stat(h.Docs, "docs/"+filepath.Base(path)); err == nil {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// installFile writes one shipped file as root's. A file already there is
// kept unless replace is set.
func (h *Host) installFile(destination string, content []byte, replace bool) (bool, error) {
	existing, err := os.ReadFile(destination)
	switch {
	case err == nil && bytes.Equal(existing, content):
		return false, nil
	case err == nil && !replace:
		return false, nil // the owner's version stays
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return false, err
	}
	mode := os.FileMode(0o644)
	if strings.HasSuffix(destination, ".sh") {
		mode = 0o755
	}
	if err := os.WriteFile(destination, content, mode); err != nil {
		return false, err
	}
	return true, h.Chown(destination, 0, 0)
}

// ForceSuffix marks the owner's copy of a file that bootstrap --force
// replaced, kept beside the new one.
const ForceSuffix = ".before-force"

// forceShippedFiles replaces every shipped file on the host that differs
// from this binary's: the configuration trees and the AppArmor profiles,
// which a plain run or --update keeps as the owner's. The replaced file is
// kept as <name>.before-force, so nothing is lost, and a replaced profile
// is loaded at once. What does not ship (data, secrets, jobs a block
// installed) is left alone.
func (h *Host) forceShippedFiles(ctx context.Context) (bool, error) {
	changed := false
	for _, tree := range h.shippedTrees() {
		err := fs.WalkDir(tree.files, tree.shipped, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			relative, err := filepath.Rel(tree.shipped, path)
			if err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if strings.HasSuffix(path, ".sh") {
				mode = 0o755
			}
			replaced, err := h.forceFile(tree.files, path, filepath.Join(tree.target, relative), mode)
			changed = changed || replaced
			return err
		})
		if err != nil {
			return changed, err
		}
	}
	for _, name := range profiles {
		target := filepath.Join(AppArmorDir, name)
		replaced, err := h.forceFile(h.Files, "tools/deploy/apparmor/"+name, target, 0o644)
		if err != nil {
			return changed, err
		}
		if !replaced {
			continue
		}
		changed = true
		if active, _ := h.appArmorActive(); !active {
			continue // loaded at the boot that has AppArmor on
		}
		if _, err := h.Run(ctx, "apparmor_parser", "--replace", h.at(target)); err != nil {
			return changed, fmt.Errorf("loading the shipped %s profile: %w", name, err)
		}
	}
	return changed, nil
}

// forceFile puts a shipped file in place of a different one on the host,
// keeping the old one as <target>.before-force. A file that is not on the
// host, or is the same already, is left to the other steps.
func (h *Host) forceFile(files fs.FS, shipped, target string, mode os.FileMode) (bool, error) {
	content, err := fs.ReadFile(files, shipped)
	if err != nil {
		return false, err
	}
	destination := h.at(target)
	existing, err := os.ReadFile(destination)
	switch {
	case errors.Is(err, fs.ErrNotExist), err == nil && bytes.Equal(existing, content):
		return false, nil
	case err != nil:
		return false, err
	}
	if err := os.Rename(destination, destination+ForceSuffix); err != nil {
		return false, err
	}
	fmt.Fprintf(h.Out, "         replaced %s; yours is %s%s\n", target, target, ForceSuffix)
	if err := os.WriteFile(destination, content, mode); err != nil {
		return true, err
	}
	return true, h.Chown(destination, 0, 0)
}

// installBinary copies the running executable to its root-owned place.
// A packaged binary is the package manager's: nothing to copy, and the
// copy a checkout's bootstrap put at BinaryPath before the package came
// is removed.
func (h *Host) installBinary(binary string) (bool, error) {
	if h.Packaged() {
		return h.removeCheckoutBinary()
	}
	if binary == "" {
		return false, errors.New("the path of the running binary is unknown")
	}
	source, err := os.ReadFile(binary)
	if err != nil {
		return false, err
	}
	target := h.at(BinaryPath)
	if installed, err := os.ReadFile(target); err == nil && bytes.Equal(installed, source) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return false, err
	}
	// Written beside the target and renamed, so a running kernel keeps
	// the old file until it restarts.
	temporary := target + ".new"
	if err := os.WriteFile(temporary, source, 0o755); err != nil {
		return false, err
	}
	if err := os.Rename(temporary, target); err != nil {
		return false, err
	}
	return true, h.Chown(target, 0, 0)
}

// installLiteLLM installs the pinned model gateway into its own virtual
// environment, from binary wheels only and with every hash checked, so the
// code that holds the provider keys is exactly the locked one and is never
// fetched again at start. Its start script is replaced when it changed.
//
// A new pin is built beside the running one, in a folder named after the
// lock's hash, and "venv" is then switched to it in one rename. A build
// that fails leaves the running gateway as it was. A running gateway is
// restarted onto the new code.
func (h *Host) installLiteLLM(ctx context.Context) (bool, error) {
	target := h.at(LiteLLMDir)
	if err := os.MkdirAll(target, 0o755); err != nil {
		return false, err
	}
	script, err := fs.ReadFile(h.Files, "tools/deploy/litellm/run")
	if err != nil {
		return false, err
	}
	changed := false
	if existing, err := os.ReadFile(filepath.Join(target, "run")); err != nil || !bytes.Equal(existing, script) {
		if err := os.WriteFile(filepath.Join(target, "run"), script, 0o755); err != nil {
			return false, err
		}
		changed = true
	}

	lock, err := fs.ReadFile(h.Files, "tools/deploy/litellm/requirements.txt")
	if err != nil {
		return changed, err
	}
	sum := sha256.Sum256(lock)
	wanted := hex.EncodeToString(sum[:])
	marker := filepath.Join(target, ".installed-lock")
	if installed, err := os.ReadFile(marker); err != nil || string(installed) != wanted {
		if err := h.buildGatewayVenv(ctx, lock, wanted); err != nil {
			return changed, err
		}
		if err := os.WriteFile(marker, []byte(wanted), 0o644); err != nil {
			return true, err
		}
		changed = true
	}
	if changed {
		if err := h.restartIfActive(ctx, "claw-litellm.service"); err != nil {
			return changed, err
		}
	}
	return changed, h.removeOldGatewayVenvs(wanted)
}

// gatewayVenv is the folder of the gateway's environment for a lock hash.
func gatewayVenv(lockHash string) string {
	return filepath.Join(LiteLLMDir, "venv-"+lockHash[:16])
}

// buildGatewayVenv installs the lock into a fresh environment of its own
// and points "venv" at it.
func (h *Host) buildGatewayVenv(ctx context.Context, lock []byte, lockHash string) error {
	venv := gatewayVenv(lockHash)
	requirements := venv + ".requirements.txt"
	if err := os.WriteFile(h.at(requirements), lock, 0o644); err != nil {
		return err
	}
	// --clear: a build that failed halfway before starts over.
	if _, err := h.Run(ctx, "python3", "-m", "venv", "--clear", venv); err != nil {
		return err
	}
	if _, err := h.Run(ctx, filepath.Join(venv, "bin", "python"), "-m", "pip", "install", "--quiet", "--no-input",
		"--require-hashes", "--only-binary=:all:", "--no-deps", "--requirement", requirements); err != nil {
		return err
	}

	// A link renamed over the old one switches in one step. A "venv" that
	// is still a folder (from before environments were kept apart) is moved
	// aside first; it is removed with the other old ones.
	current := h.at(filepath.Join(LiteLLMDir, "venv"))
	if info, err := os.Lstat(current); err == nil && info.IsDir() {
		if err := os.Rename(current, h.at(filepath.Join(LiteLLMDir, "venv-previous"))); err != nil {
			return err
		}
	}
	link := current + ".new"
	os.Remove(link)
	if err := os.Symlink(filepath.Base(venv), link); err != nil {
		return err
	}
	return os.Rename(link, current)
}

// removeOldGatewayVenvs deletes the environments "venv" no longer points at.
func (h *Host) removeOldGatewayVenvs(lockHash string) error {
	keep := filepath.Base(gatewayVenv(lockHash))
	if pointed, err := os.Readlink(h.at(filepath.Join(LiteLLMDir, "venv"))); err != nil || pointed != keep {
		return nil // not switched yet: keep everything
	}
	old, _ := filepath.Glob(h.at(filepath.Join(LiteLLMDir, "venv-*")))
	for _, path := range old {
		if name := filepath.Base(path); name == keep || name == keep+".requirements.txt" {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}

// restartIfActive restarts a unit that is running, so it picks up what
// changed; one that is not running starts with it anyway.
func (h *Host) restartIfActive(ctx context.Context, unit string) error {
	if _, err := h.Run(ctx, "systemctl", "--quiet", "is-active", unit); err != nil {
		return nil
	}
	_, err := h.Run(ctx, "systemctl", "restart", unit)
	return err
}

// gatewayKey is the secret Claw and its model gateway share. Nobody
// types it: bootstrap makes it once.
const gatewayKey = "litellm_key"

// createGatewayKey seals a random key for the gateway, unless one is
// sealed already. Its targets are the gateway, which Claw reaches its
// models through.
func (h *Host) createGatewayKey(ctx context.Context) (bool, error) {
	if _, err := os.Stat(h.Secrets.Path(gatewayKey)); err == nil {
		return false, nil
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return false, err
	}
	key := secrets.Secret{Name: gatewayKey, Kind: secrets.KindSecret, Value: hex.EncodeToString(raw[:]),
		Targets: []secrets.Target{{Kind: secrets.TargetGateway}}, About: "the key Claw and its model gateway share"}
	if err := h.Secrets.Seal(ctx, key); err != nil {
		return false, err
	}
	return true, nil
}

// GatewayCredentialsFile is the drop-in that hands the model gateway its
// secrets: one LoadCredentialEncrypted= line for each secret litellm.yaml
// names whose targets include the gateway, and no other.
const GatewayCredentialsFile = UnitDir + "/claw-litellm.service.d/credentials.conf"

// gatewayCredentials returns the drop-in for the secrets litellm.yaml
// names now. Reading their targets needs root.
func (h *Host) gatewayCredentials(ctx context.Context) ([]byte, error) {
	// A configuration that cannot be read must not leave the gateway
	// with no secrets at all.
	data, err := os.ReadFile(h.at(h.Layout.GatewayConfig()))
	if err != nil {
		return nil, err
	}
	names := parseGatewaySecrets(data)
	slices.Sort(names)
	gateway := secrets.Destination{Kind: secrets.TargetGateway}
	var out bytes.Buffer
	out.WriteString("# Written by Claw from /etc/claw/litellm.yaml: the model gateway gets\n" +
		"# the secrets its configuration names whose targets include the gateway, and\n" +
		"# no other. Do not edit: setting a secret (sudo claw secret set <name>) or\n" +
		"# running bootstrap writes it again.\n" +
		"[Service]\n")
	for _, name := range slices.Compact(names) {
		secret, err := h.Secrets.Read(ctx, name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// Not set yet: named all the same, as the gateway's start
			// script says how to set it.
		case err != nil:
			return nil, fmt.Errorf("reading the secret %s: %w", name, err)
		case secret.Disabled || !secret.Allows(gateway):
			continue
		}
		fmt.Fprintf(&out, "LoadCredentialEncrypted=%s%s\n", secrets.Prefix, name)
	}
	return out.Bytes(), nil
}

// SyncGatewayCredentials makes the gateway's credentials drop-in match
// litellm.yaml, and restarts a running gateway when it changed.
func (h *Host) SyncGatewayCredentials(ctx context.Context) (bool, error) {
	content, err := h.gatewayCredentials(ctx)
	if err != nil {
		return false, fmt.Errorf("reading the gateway's configuration: %w", err)
	}
	target := h.at(GatewayCredentialsFile)
	if existing, err := os.ReadFile(target); err == nil && bytes.Equal(existing, content) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(target+".new", content, 0o644); err != nil {
		return false, err
	}
	if err := os.Rename(target+".new", target); err != nil {
		return false, err
	}
	if _, err := h.Run(ctx, "systemctl", "daemon-reload"); err != nil {
		return true, err
	}
	return true, h.restartIfActive(ctx, "claw-litellm.service")
}

// profiles are the AppArmor profiles that ship with Claw.
var profiles = []string{"claw", "claw-litellm"}

// installProfiles puts the shipped profiles in AppArmorDir and loads them.
// Where AppArmor is off they are only put in place: apparmor.service
// loads them at the first boot with it on.
func (h *Host) installProfiles(ctx context.Context) (bool, error) {
	active, err := h.appArmorActive()
	if err != nil {
		return false, err
	}
	changed := false
	for _, name := range profiles {
		content, err := fs.ReadFile(h.Files, "tools/deploy/apparmor/"+name)
		if err != nil {
			return changed, err
		}
		target := h.at(filepath.Join(AppArmorDir, name))
		// A profile already in place is kept: the owner switches it from
		// complain to enforce there. If it is not loaded, the owner's own
		// file is loaded, so the service it confines can start.
		if _, err := os.Stat(target); err == nil {
			if !active || h.profileLoaded(name) {
				continue
			}
			if _, err := h.Run(ctx, "apparmor_parser", "--replace", target); err != nil {
				return changed, fmt.Errorf("loading the %s profile that is in place: %w", name, err)
			}
			changed = true
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return changed, err
		}
		if err := os.WriteFile(target, content, 0o644); err != nil {
			return changed, err
		}
		changed = true
		if !active {
			continue
		}
		if _, err := h.Run(ctx, "apparmor_parser", "--replace", target); err != nil {
			return changed, fmt.Errorf("loading the %s profile: %w", name, err)
		}
	}
	if changed {
		if _, err := h.Run(ctx, "systemctl", "--quiet", "enable", "apparmor.service"); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

// loadedProfiles lists the AppArmor profiles the kernel has loaded, one per
// line, such as "claw (complain)".
const loadedProfiles = "/sys/kernel/security/apparmor/profiles"

// profileLoaded reports whether AppArmor has a profile of that name loaded.
// When the list cannot be read, AppArmor is off (an earlier step says so)
// and loading could not work anyway, so it reports true.
func (h *Host) profileLoaded(name string) bool {
	loaded, err := os.ReadFile(h.at(loadedProfiles))
	if err != nil {
		return true
	}
	for _, line := range strings.Split(string(loaded), "\n") {
		if strings.HasPrefix(line, name+" (") {
			return true
		}
	}
	return false
}

// setUpIncus initialises Incus the first time (its sockets, a storage
// pool and a bridge, with Incus's minimal defaults) and confines Claw's
// project. Root's id range for unprivileged containers is the id
// mappings step's.
func (h *Host) setUpIncus(ctx context.Context) (bool, error) {
	uid, gid, ok := h.Lookup(ServiceUser)
	if !ok {
		return false, errors.New("the " + ServiceUser + " user does not exist yet")
	}
	changed := false

	// Each socket on its own: systemctl is-enabled and is-active succeed
	// when any one of the units they are given is.
	var sockets []string
	for _, socket := range []string{"incus.socket", "incus-user.socket"} {
		_, notEnabled := h.Run(ctx, "systemctl", "--quiet", "is-enabled", socket)
		_, notActive := h.Run(ctx, "systemctl", "--quiet", "is-active", socket)
		if notEnabled != nil || notActive != nil {
			sockets = append(sockets, socket)
		}
	}
	if len(sockets) > 0 {
		if _, err := h.Run(ctx, "systemctl", append([]string{"--quiet", "enable", "--now"}, sockets...)...); err != nil {
			return changed, err
		}
		changed = true
	}
	if _, err := h.Run(ctx, "incus", "admin", "waitready", "--timeout=120"); err != nil {
		return changed, err
	}
	// A host whose Incus was never initialised has no storage pool; one
	// that was is left as its owner set it up.
	pools, err := h.Run(ctx, "incus", "storage", "list", "--format=csv")
	if err != nil {
		return changed, err
	}
	if strings.TrimSpace(string(pools)) == "" {
		if _, err := h.Run(ctx, "incus", "admin", "init", "--minimal"); err != nil {
			return changed, err
		}
		if _, err := h.Run(ctx, "incus", "admin", "waitready", "--timeout=120"); err != nil {
			return changed, err
		}
		changed = true
	}

	// Incus creates the restricted project the first time its user talks
	// to it. Its own client configuration lives outside the workspace.
	project := vm.UserProjectName(uid)
	if _, err := h.Run(ctx, "incus", "project", "show", project); err != nil {
		if _, err := h.Run(ctx, "runuser", "--user", ServiceUser, "--", "env",
			"INCUS_CONF="+h.Layout.IncusConf(), "incus", "list", "--format=csv"); err != nil {
			return changed, fmt.Errorf("creating Claw's Incus project: %w", err)
		}
		changed = true
	}

	// The settings that make the shared workspace possible, and nothing
	// more: the mountable paths, one mappable id.
	wanted := map[string]string{
		"restricted.devices.disk":       "allow",
		"restricted.devices.disk.paths": mountablePaths(h.Layout),
		"restricted.idmap.uid":          strconv.Itoa(uid),
		"restricted.idmap.gid":          strconv.Itoa(gid),
		"restricted.networks.access":    vm.UserNetworkName(uid) + "," + vm.OfflineNetworkName,
		// For the ports a box in /etc/claw/boxes exposes on
		// the host's 127.0.0.1; Claw adds no other proxy device.
		"restricted.devices.proxy": "allow",
	}
	for key, value := range wanted {
		current, err := h.Run(ctx, "incus", "project", "get", project, key)
		if err != nil {
			return changed, err
		}
		if strings.TrimSpace(string(current)) == value {
			continue
		}
		if _, err := h.Run(ctx, "incus", "project", "set", project, key+"="+value); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// mountablePaths are the host folders Claw's project may mount into an
// instance: the claw user's home, which holds only the workspace (and
// is what instances made before the workspace moved into it mount), and
// the two skill folders every instance sees read-only (the kernel's
// vm.Options.Mounts).
func mountablePaths(layout paths.Layout) string {
	return strings.Join([]string{layout.Home, layout.EtcSkills(), layout.StateSkills()}, ",")
}

// offlineDNS is the bridge's raw.dnsmasq for the offline network: its
// dnsmasq hands out addresses but asks no server upstream, so a name
// looked up there cannot carry data out.
const offlineDNS = "no-resolv"

// setUpOfflineNetwork creates the bridge for boxes without internet
// access. It hands out addresses but does no address translation and
// resolves no outside names, and the firewall table installed with the
// units drops whatever would be routed through it.
func (h *Host) setUpOfflineNetwork(ctx context.Context) (bool, error) {
	// Before raw.dnsmasq is set: with it, Incus's dnsmasq reads files the
	// distribution's profile for dnsmasq may not let it read.
	changed, err := h.allowIncusDnsmasq(ctx)
	if err != nil {
		return changed, err
	}
	if _, err := h.Run(ctx, "incus", "network", "show", vm.OfflineNetworkName); err != nil {
		_, err := h.Run(ctx, "incus", "network", "create", vm.OfflineNetworkName,
			"ipv4.address=auto", "ipv4.nat=false", "ipv6.address=none", "raw.dnsmasq="+offlineDNS)
		return changed || err == nil, err
	}
	current, err := h.Run(ctx, "incus", "network", "get", vm.OfflineNetworkName, "raw.dnsmasq")
	if err != nil {
		return changed, err
	}
	if strings.TrimSpace(string(current)) == offlineDNS {
		return changed, nil
	}
	_, err = h.Run(ctx, "incus", "network", "set", vm.OfflineNetworkName, "raw.dnsmasq="+offlineDNS)
	return changed || err == nil, err
}

// Arch's apparmor package ships an enforcing profile for dnsmasq that
// allows LXD's network files but not Incus's. Its local file is where the
// owner (and so bootstrap) adds rules; the package never replaces it.
const (
	dnsmasqProfile = AppArmorDir + "/usr.sbin.dnsmasq"
	dnsmasqLocal   = AppArmorDir + "/local/usr.sbin.dnsmasq"
	dnsmasqComment = "# Incus's network files, as the profile allows LXD's (added by Claw)."
)

// dnsmasqRules let dnsmasq read Incus's network files, as the profile
// lets it read LXD's.
var dnsmasqRules = []string{
	"/var/lib/incus/networks/*/dnsmasq.* r,",
	"/var/lib/incus/networks/*/dnsmasq.leases rw,",
	"/var/lib/incus/networks/*/dnsmasq.pid rw,",
	"/var/lib/incus/networks/*/dnsmasq.hosts/ r,",
	"/var/lib/incus/networks/*/dnsmasq.hosts/* r,",
}

// missingDnsmasqRules lists the rules the dnsmasq profile's local file
// lacks. With no such profile there is nothing to allow.
func (h *Host) missingDnsmasqRules() ([]string, error) {
	if _, err := os.Stat(h.at(dnsmasqProfile)); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	existing, err := os.ReadFile(h.at(dnsmasqLocal))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	present := map[string]bool{}
	for _, line := range strings.Split(string(existing), "\n") {
		present[strings.TrimSpace(line)] = true
	}
	var missing []string
	for _, rule := range dnsmasqRules {
		if !present[rule] {
			missing = append(missing, rule)
		}
	}
	return missing, nil
}

// allowIncusDnsmasq adds the rules missing from the dnsmasq profile's local
// file, keeping every other line there, and reloads the profile.
func (h *Host) allowIncusDnsmasq(ctx context.Context) (bool, error) {
	missing, err := h.missingDnsmasqRules()
	if err != nil || len(missing) == 0 {
		return false, err
	}
	local := h.at(dnsmasqLocal)
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		return false, err
	}
	_, statErr := os.Stat(local)
	for _, line := range append([]string{dnsmasqComment}, missing...) {
		if _, err := appendLine(local, line); err != nil {
			return true, err
		}
	}
	if errors.Is(statErr, fs.ErrNotExist) {
		if err := h.Chown(local, 0, 0); err != nil {
			return true, err
		}
	}
	if active, _ := h.appArmorActive(); !active {
		return true, nil // loaded at the boot that has AppArmor on
	}
	if _, err := h.Run(ctx, "apparmor_parser", "-r", h.at(dnsmasqProfile)); err != nil {
		return true, fmt.Errorf("reloading the dnsmasq profile: %w", err)
	}
	return true, nil
}

// openFirewall lets the boxes' bridges through ufw, when ufw is in use.
// The online bridge gets full access; the offline one may only ask the
// host for an address (etc/offline.nft drops anything else it sends the
// host, whatever ufw allows).
func (h *Host) openFirewall(ctx context.Context) (bool, error) {
	uid, _, ok := h.Lookup(ServiceUser)
	if !ok {
		return false, errors.New("the " + ServiceUser + " user does not exist yet")
	}
	status, err := h.Run(ctx, "ufw", "status")
	if err != nil || !strings.HasPrefix(string(status), "Status: active") {
		return false, nil // no ufw, or not active: nothing to open
	}
	online := vm.UserNetworkName(uid)
	rules := [][]string{
		{"allow", "in", "on", online},
		{"route", "allow", "in", "on", online},
		{"route", "allow", "out", "on", online},
		{"allow", "in", "on", vm.OfflineNetworkName, "to", "any", "port", "67", "proto", "udp"},
	}
	changed := false
	for _, rule := range rules {
		output, err := h.Run(ctx, "ufw", rule...)
		if err != nil {
			return changed, err
		}
		if !strings.Contains(string(output), "Skipping") {
			changed = true
		}
	}
	// Rules earlier versions added that would now let more through than
	// is meant.
	for _, rule := range retiredUfwRules(string(status)) {
		if _, err := h.Run(ctx, "ufw", append([]string{"delete"}, rule...)...); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// retiredUfwRules returns the rules of earlier versions still listed in
// `ufw status`. The offline bridge once could ask the host for names
// (port 53); its instances look up nothing now.
func retiredUfwRules(status string) [][]string {
	var rules [][]string
	for _, line := range strings.Split(status, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == "53" && fields[1] == "on" && fields[2] == vm.OfflineNetworkName {
			return append(rules, []string{"allow", "in", "on", vm.OfflineNetworkName, "to", "any", "port", "53"})
		}
	}
	return rules
}

// units are the systemd units that ship with Claw.
var units = []string{"claw.service", "claw-offline-net.service", "claw-litellm.service"}

// installUnits writes the units to UnitDir, enables them and loads the
// firewall table. A package installs its units in PackagedUnitDir and
// updates them itself, so then they are only enabled: a copy in UnitDir
// would hide the package's next version, and one a checkout's bootstrap
// wrote there before the package came is removed.
func (h *Host) installUnits(ctx context.Context) (bool, error) {
	changed := false
	var err error
	if h.Packaged() {
		changed, err = h.removeCheckoutUnits(ctx)
	} else {
		changed, err = h.writeUnits()
	}
	if err != nil {
		return changed, err
	}
	if changed {
		if _, err := h.Run(ctx, "systemctl", "daemon-reload"); err != nil {
			return changed, err
		}
	}
	for _, name := range units {
		if _, err := h.Run(ctx, "systemctl", "--quiet", "is-enabled", name); err != nil {
			if _, err := h.Run(ctx, "systemctl", "--quiet", "enable", name); err != nil {
				return changed, err
			}
			changed = true
		}
	}
	// The firewall table must be in place before any instance runs.
	if _, err := h.Run(ctx, "systemctl", "--quiet", "is-active", "claw-offline-net.service"); err != nil {
		if _, err := h.Run(ctx, "systemctl", "start", "claw-offline-net.service"); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// writeUnits puts the shipped units in UnitDir and reports whether any
// changed.
func (h *Host) writeUnits() (bool, error) {
	changed := false
	for _, name := range units {
		content, err := fs.ReadFile(h.Files, "tools/deploy/"+name)
		if err != nil {
			return changed, err
		}
		target := h.at(filepath.Join(UnitDir, name))
		if existing, err := os.ReadFile(target); err == nil && bytes.Equal(existing, content) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return changed, err
		}
		if err := os.WriteFile(target, content, 0o644); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// Moving from a checkout to the package. A host set up from a checkout has
// the binary at BinaryPath and the units in UnitDir, both written by
// bootstrap. Once the package is installed they would stay: the old binary
// beside the package's, and the old units hiding the package's in
// PackagedUnitDir, so the service would go on starting the old binary.
// Bootstrap removes both, and only those: configuration, data, secrets,
// the gateway, the AppArmor profiles (the same path either way) and the
// gateway's credentials drop-in stay as they are.

// removeCheckoutBinary removes the binary a checkout's bootstrap
// installed. A running kernel keeps its file open until it restarts.
func (h *Host) removeCheckoutBinary() (bool, error) {
	old := h.at(BinaryPath)
	info, err := os.Lstat(old)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	case !info.Mode().IsRegular():
		return false, fmt.Errorf("%s is not a file bootstrap installed; look at it and remove it yourself: the package's binary is %s", BinaryPath, PackagedBinary)
	}
	if err := os.Remove(old); err != nil {
		return false, err
	}
	fmt.Fprintf(h.Out, "         removed %s, which a checkout's bootstrap installed; the package's is %s\n", BinaryPath, PackagedBinary)
	return true, nil
}

// checkoutUnitHeader is the first line of a unit a checkout's bootstrap
// wrote to UnitDir: tools/deploy's units begin with their place there,
// and the package's with PackagedUnitDir (tools/package/stage.sh). A
// unit of the same name without it is the owner's own, and stays.
func checkoutUnitHeader(name string) string { return "# " + UnitDir + "/" + name }

// removeCheckoutUnits disables and removes the units a checkout's
// bootstrap wrote to UnitDir, so systemd finds the package's. The enable
// step after it enables the package's, and a running service keeps
// running until it is restarted.
func (h *Host) removeCheckoutUnits(ctx context.Context) (bool, error) {
	changed := false
	for _, name := range units {
		target := h.at(filepath.Join(UnitDir, name))
		content, err := os.ReadFile(target)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return changed, err
		}
		if first, _, _ := strings.Cut(string(content), "\n"); strings.TrimSpace(first) != checkoutUnitHeader(name) {
			fmt.Fprintf(h.Out, "         kept %s: not one bootstrap wrote, so it is yours; it hides the package's %s while it is there\n",
				filepath.Join(UnitDir, name), filepath.Join(PackagedUnitDir, name))
			continue
		}
		// Disabled first, so no link is left pointing at the removed file.
		if _, err := h.Run(ctx, "systemctl", "--quiet", "disable", name); err != nil {
			return changed, err
		}
		if err := os.Remove(target); err != nil {
			return changed, err
		}
		changed = true
		fmt.Fprintf(h.Out, "         removed %s, which a checkout's bootstrap wrote; systemd uses the package's %s\n",
			filepath.Join(UnitDir, name), filepath.Join(PackagedUnitDir, name))
	}
	return changed, nil
}
