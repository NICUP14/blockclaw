package setup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"blockclaw/internal/config"
	"blockclaw/internal/paths"
	"blockclaw/internal/secrets"
)

// prices are what every config.yaml gives: the models' prices have no
// default.
const prices = `prices:
  litellm/claude-haiku-5-5:  {input: 1, output: 1}
  litellm/claude-sonnet-5-5: {input: 1, output: 1}
  litellm/claude-opus-5-5:   {input: 1, output: 1}
`

// modulePrompts is a small stand-in for the prompts the modules ship
// (kernel.ModulePrompts).
func modulePrompts() map[string]fs.FS {
	file := func(content string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(content)} }
	return map[string]fs.FS{
		"jobs":   fstest.MapFS{"watch.md": file("JUDGE")},
		"memory": fstest.MapFS{"organise.md": file("FILE"), "keep.md": file("KEEP"), "preference.md": file("PREFER"), "owner.md": file("THE OWNER")},
	}
}

// shipped is a small stand-in for the files the binary carries.
func shipped() fstest.MapFS {
	file := func(content string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(content)} }
	return fstest.MapFS{
		"etc/config.yaml":                       file("shell_box: default\n" + prices),
		"etc/rules.yaml":                        file("default_effect: external\n"),
		"etc/offline.nft":                       file("table inet claw {}\n"),
		"etc/prompts/system.md":                 file("You are Claw."),
		"etc/prompts/classifier.md":             file("POLICY"),
		"etc/prompts/finder.md":                 file("PICK"),
		"etc/prompts/quick.md":                  file("GO OVER"),
		"etc/prompts/result-check.md":           file("CHECK"),
		"etc/prompts/compact.md":                file("SHORTEN"),
		"etc/prompts/task-compact.md":           file("SUM UP"),
		"etc/prompts/chat-log.md":               file("LOG"),
		"etc/skills/research/SKILL.md":          file("---\nname: research\ndescription: Research things\n---\nv1\n"),
		"etc/memory/config.yaml":                file("# memory's settings\nsearch:\n  default: 8\n"),
		"etc/kernel/config.yaml":                file("# the kernel's settings\ntools:\n  images: 4\n"),
		"etc/jobs/config.yaml":                  file("# the jobs module's settings\nevery: 30s\n"),
		"etc/jobs/evening.yaml":                 file("name: evening\nschedule: \"0 19 * * *\"\nprompt: Sum up the day.\n"),
		"boxes/default/box.yaml":                file("type: container\nimage: images:debian/13\ninternet: true\n"),
		"boxes/default/recipe.sh":               file("apt-get update\n"),
		"tools/deploy/claw.service":             file("# /etc/systemd/system/claw.service\n[Service]\nUser=claw\nExecStart=/usr/local/bin/claw run\n"),
		"tools/deploy/claw-offline-net.service": file("# /etc/systemd/system/claw-offline-net.service\n[Service]\nType=oneshot\n"),
		"tools/deploy/apparmor/claw":            file("profile claw {}\n"),
		"tools/deploy/claw-litellm.service":     file("# /etc/systemd/system/claw-litellm.service\n[Service]\nExecStart=/usr/local/lib/claw/litellm/run\n"),
		"tools/deploy/apparmor/claw-litellm":    file("profile claw-litellm {}\n"),
		"tools/deploy/litellm/run":              file("#!/bin/sh\nexec litellm\n"),
		"tools/deploy/litellm/requirements.txt": file("litellm==1.106.2 --hash=sha256:00\n"),
		"etc/litellm.yaml":                      file("model_list: []\ngeneral_settings:\n  master_key: os.environ/LITELLM_KEY  # not os.environ/IN_A_COMMENT\n"),
	}
}

// docs is a small stand-in for the documentation the binary carries.
func docs(version string) fstest.MapFS {
	return fstest.MapFS{
		"README.md":        &fstest.MapFile{Data: []byte("# Claw " + version + "\n")},
		"docs/security.md": &fstest.MapFile{Data: []byte("# Security " + version + "\n")},
	}
}

// machine is a pretend host: a folder for its files and a little state for
// the commands bootstrap and doctor run.
type machine struct {
	host     *Host
	root     string
	out      *bytes.Buffer
	commands []string // every command that was run
	owners   map[string][2]int

	userExists  bool
	groups      string
	installed   map[string]bool
	acl         bool
	storage     bool
	project     bool
	projectKeys map[string]string
	networks    map[string]bool
	// networkKeys holds the offline network's settings.
	networkKeys map[string]string
	// oldTable makes nft list the firewall table from before its input chain.
	oldTable     bool
	enabledUnits map[string]bool
	activeUnits  map[string]bool
	ufwActive    bool
	// ufwRules are the lines `ufw status` lists after its header.
	ufwRules []string
	// systemd is the version systemctl --version reports.
	systemd int
	// noKVM makes Incus say it cannot run virtual machines.
	noKVM bool
	// answer, when set, is asked first and answers the commands it knows
	// (handled); the deep checks' tests use it.
	answer func(name string, args []string) (output []byte, handled bool, err error)
}

const (
	testUID = 961
	testGID = 961
)

func newMachine(t *testing.T) *machine {
	t.Helper()
	m := &machine{
		root: t.TempDir(), out: &bytes.Buffer{}, owners: map[string][2]int{},
		installed: map[string]bool{}, projectKeys: map[string]string{}, networks: map[string]bool{"incusbr-961": true}, networkKeys: map[string]string{},
		enabledUnits: map[string]bool{}, activeUnits: map[string]bool{}, systemd: 257,
	}
	layout := paths.Layout{Etc: "/etc/claw", State: "/var/lib/claw", Home: "/home/claw", Run: "/run/claw"}
	m.host = &Host{
		Root: m.root, Files: shipped(), Docs: docs("v1"), ModulePrompts: modulePrompts(), Layout: layout, Out: m.out,
		Run: m.run,
		Chown: func(path string, uid, gid int) error {
			m.owners[path] = [2]int{uid, gid}
			return nil
		},
		Owner: func(path string) (int, int, error) {
			if owner, ok := m.owners[path]; ok {
				return owner[0], owner[1], nil
			}
			return -1, -1, nil
		},
		Lookup: func(name string) (int, int, bool) { return testUID, testGID, m.userExists },
		// Claw has a telegram channel (kernel.CheckChatChannel).
		CheckChannel: func(name string, _ config.Channel) error {
			if name != "telegram" {
				return fmt.Errorf("Claw has no chat channel named %q; it has telegram", name)
			}
			return nil
		},
		// Sealing writes the file systemd-creds would, holding the
		// document in the clear; decrypting reads it back.
		Secrets: &secrets.Sealer{Dir: filepath.Join(m.root, secrets.CredStore), TPMDevice: filepath.Join(m.root, "/dev/tpmrm0"),
			Run: func(_ context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				switch args[0] {
				case "encrypt":
					return nil, os.WriteFile(args[len(args)-1], stdin, 0o600)
				case "decrypt":
					return os.ReadFile(args[len(args)-2])
				case "has-tpm2":
					// systemd can use the TPM when the chip is there.
					if _, err := os.Stat(filepath.Join(m.root, "/dev/tpmrm0")); err != nil {
						return nil, &exec.ExitError{}
					}
					return []byte("yes\n"), nil
				}
				return nil, fmt.Errorf("unexpected %s %v", name, args)
			}},
		Features: []string{"jobs", "memory"},
		// The machine plays root, as `sudo claw doctor` runs.
		AsRoot: func() bool { return true },
	}
	m.write("/dev/tpmrm0", "")
	m.write("/etc/os-release", "NAME=\"CachyOS Linux\"\nPRETTY_NAME=\"CachyOS\"\nID=cachyos\nID_LIKE=arch\n")
	m.write("/sys/kernel/security/lsm", "ability,landlock,lockdown,yama,apparmor,bpf")
	m.write("/etc/subuid", "admin:100000:65536\n")
	m.write("/etc/subgid", "admin:100000:65536\n")
	return m
}

func (m *machine) write(path, content string) {
	full := filepath.Join(m.root, path)
	os.MkdirAll(filepath.Dir(full), 0o755)
	os.WriteFile(full, []byte(content), 0o644)
}

func (m *machine) read(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(m.root, path))
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return string(content)
}

// run pretends to be the host's commands.
func (m *machine) run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	m.commands = append(m.commands, line)
	fail := fmt.Errorf("%s: failed", line)
	if m.answer != nil {
		if output, handled, err := m.answer(name, args); handled {
			return output, err
		}
	}
	has := func(prefix string) bool { return strings.HasPrefix(line, prefix) }

	switch {
	case has("systemctl --version"):
		return []byte(fmt.Sprintf("systemd %d (%d.1-1)\n+PAM +AUDIT\n", m.systemd, m.systemd)), nil
	case has("incus query /1.0"):
		if m.noKVM {
			return []byte(`{"environment":{"driver":"lxc"}}`), nil
		}
		return []byte(`{"environment":{"driver":"lxc | qemu"}}`), nil
	case has("dpkg-query "):
		if !m.installed[args[len(args)-1]] {
			return []byte("not-installed"), nil
		}
		return []byte("installed"), nil
	case has("env DEBIAN_FRONTEND=noninteractive apt-get install --yes "):
		for _, name := range args[4:] {
			m.installed[name] = true
		}
	case has("systemctl --quiet disable "):
		m.enabledUnits[args[2]] = false
	case has("pacman --query "):
		if !m.installed[args[1]] {
			return nil, fail
		}
	case has("pacman --sync"):
		for _, name := range args[3:] {
			m.installed[name] = true
		}
	case has("useradd "):
		m.userExists, m.groups = true, "claw"
		os.MkdirAll(filepath.Join(m.root, "home/claw"), 0o755)
	case has("id --groups"):
		return []byte(m.groups + "\n"), nil
	case has("usermod --append --groups incus"):
		m.groups += " incus"
	case has("getfacl"):
		if m.acl {
			// What getfacl --default prints: no "default:" prefix.
			return []byte("# file: /home/claw/.claw\nuser::rwx\nuser:claw:rwx\ngroup::r-x\nmask::rwx\nother::r-x\n"), nil
		}
	case has("setfacl"):
		// Only the default ACL: an access entry would widen the
		// folder's mode to 775 (setfacl applies --default to the
		// options after it).
		if args[0] != "--default" {
			return nil, fmt.Errorf("%s: sets the folder's own ACL, not only the default one", line)
		}
		m.acl = true
	case has("systemctl --quiet enable --now "):
		for _, unit := range args[3:] {
			m.enabledUnits[unit], m.activeUnits[unit] = true, true
		}
	case has("incus storage list"):
		if m.storage {
			return []byte("default,btrfs\n"), nil
		}
	case has("incus admin init"):
		m.storage = true
	case has("incus project show"):
		if !m.project {
			return nil, fail
		}
	case has("runuser --user claw"):
		m.project = true
		m.projectKeys["restricted"] = "true"
	case has("incus project get"):
		return []byte(m.projectKeys[args[3]] + "\n"), nil
	case has("incus project set"):
		key, value, _ := strings.Cut(args[3], "=")
		m.projectKeys[key] = value
	case has("incus network show"):
		if !m.networks[args[2]] {
			return nil, fail
		}
	case has("incus network create"):
		m.networks[args[2]] = true
		for _, setting := range args[3:] {
			key, value, _ := strings.Cut(setting, "=")
			m.networkKeys[key] = value
		}
	case has("incus network get claw-offline"):
		return []byte(m.networkKeys[args[3]] + "\n"), nil
	case has("incus network set claw-offline"):
		key, value, _ := strings.Cut(args[3], "=")
		m.networkKeys[key] = value
	case has("ufw status"):
		if m.ufwActive {
			return []byte("Status: active\n\nTo                         Action      From\n--                         ------      ----\n" + strings.Join(m.ufwRules, "\n") + "\n"), nil
		}
		return []byte("Status: inactive\n"), nil
	case has("ufw "):
		return []byte("Rule added\n"), nil
	case has("systemctl --quiet is-enabled "):
		if !m.enabledUnits[args[2]] {
			return nil, fail
		}
	case has("systemctl --quiet enable "):
		m.enabledUnits[args[2]] = true
	case has("systemctl --quiet is-active "):
		if !m.activeUnits[args[2]] {
			return nil, fail
		}
	case has("systemctl start "):
		m.activeUnits[args[1]] = true
	case has("nft list table inet claw") && m.oldTable:
		return []byte("table inet claw { chain forward { iifname \"claw-offline\" drop } }"), nil
	case has("nft list table inet claw"):
		return []byte("table inet claw { chain forward { iifname \"claw-offline\" drop } " +
			"chain input { type filter hook input priority -10; iifname \"claw-offline\" drop } }"), nil
	}
	return nil, nil
}

// changing lists the commands that alter the host, as opposed to looking.
func (m *machine) changing() []string {
	var changing []string
	for _, command := range m.commands {
		looking := false
		for _, prefix := range []string{"systemctl --version", "incus query", "dpkg-query", "pacman --query", "id ", "getfacl", "systemctl --quiet is-", "incus admin waitready",
			"incus storage list", "incus project show", "incus project get", "incus network show", "incus network get", "ufw status", "nft list"} {
			looking = looking || strings.HasPrefix(command, prefix)
		}
		if !looking {
			changing = append(changing, command)
		}
	}
	return changing
}

func (m *machine) bootstrap(t *testing.T, opts BootstrapOptions) error {
	t.Helper()
	if opts.Binary == "" {
		binary := filepath.Join(t.TempDir(), "claw")
		os.WriteFile(binary, []byte("binary v1"), 0o755)
		opts.Binary = binary
	}
	m.out.Reset()
	m.commands = nil
	return m.host.Bootstrap(context.Background(), opts)
}

func TestBootstrapSetsUpAFreshHostAndASecondRunChangesNothing(t *testing.T) {
	m := newMachine(t)
	binary := filepath.Join(t.TempDir(), "claw")
	os.WriteFile(binary, []byte("binary v1"), 0o755)

	if err := m.bootstrap(t, BootstrapOptions{Binary: binary}); err != nil {
		t.Fatalf("bootstrap: %v\n%s", err, m.out)
	}
	first := m.out.String()
	if strings.Contains(first, "FAIL") || strings.Count(first, "changed") < 10 {
		t.Errorf("first run:\n%s", first)
	}

	// The user: created, in incus, never in incus-admin.
	if !m.userExists || m.groups != "claw incus" {
		t.Errorf("groups = %q", m.groups)
	}
	// The filesystem split, with the right owners.
	for path, wantUID := range map[string]int{
		"/etc/claw": 0, "/etc/claw/abilities": 0,
		"/var/lib/claw": testUID, "/var/lib/claw/db": testUID, "/var/lib/claw/modules": testUID,
		"/home/claw": testUID, "/home/claw/.claw": testUID, "/home/claw/.claw/tasks": testUID,
		"/home/claw/.claw/state": testUID, "/home/claw/.claw/share": testUID, "/home/claw/.claw/modules": testUID,
	} {
		info, err := os.Stat(filepath.Join(m.root, path))
		if err != nil || m.owners[filepath.Join(m.root, path)][0] != wantUID {
			t.Errorf("%s: %v, owner %v, want uid %d", path, err, m.owners[filepath.Join(m.root, path)], wantUID)
			continue
		}
		if strings.HasPrefix(path, "/var/lib/claw") && info.Mode().Perm() != 0o700 {
			t.Errorf("%s has mode %o, want 0700: no instance may see the kernel's state", path, info.Mode().Perm())
		}
	}
	// Shipped files are in place, root-owned; recipes are executable.
	if got := m.read(t, "/etc/claw/prompts/system.md"); got != "You are Claw." {
		t.Errorf("system.md = %q", got)
	}
	if info, _ := os.Stat(filepath.Join(m.root, "/etc/claw/boxes/default/recipe.sh")); info == nil || info.Mode().Perm() != 0o755 {
		t.Error("the recipe is missing or not executable")
	}
	if m.read(t, "/usr/local/bin/claw") != "binary v1" {
		t.Error("the binary was not installed")
	}
	// Incus is confined to the workspace and the skill folders, and the one id.
	wantKeys := map[string]string{
		"restricted.devices.disk.paths": "/home/claw,/etc/claw/skills,/var/lib/claw/skills", "restricted.idmap.uid": "961", "restricted.idmap.gid": "961",
		"restricted.networks.access": "incusbr-961,claw-offline", "restricted.devices.proxy": "allow",
	}
	for key, want := range wantKeys {
		if m.projectKeys[key] != want {
			t.Errorf("project %s = %q, want %q", key, m.projectKeys[key], want)
		}
	}
	if !m.networks["claw-offline"] || m.networkKeys["raw.dnsmasq"] != "no-resolv" {
		t.Errorf("the offline network was not created, or looks names up upstream (raw.dnsmasq %q)", m.networkKeys["raw.dnsmasq"])
	}
	for _, entry := range []string{"root:1000000:1000000000", "root:961:1"} {
		if !strings.Contains(m.read(t, "/etc/subuid"), entry+"\n") {
			t.Errorf("/etc/subuid lacks %q", entry)
		}
	}
	if !strings.Contains(m.read(t, "/etc/subuid"), "admin:100000:65536") {
		t.Error("existing id ranges were lost")
	}
	if !m.enabledUnits["claw.service"] || !m.activeUnits["claw-offline-net.service"] {
		t.Errorf("units: enabled %v, active %v", m.enabledUnits, m.activeUnits)
	}

	// The second run: every step reports ok and nothing is changed.
	if err := m.bootstrap(t, BootstrapOptions{Binary: binary}); err != nil {
		t.Fatalf("second bootstrap: %v\n%s", err, m.out)
	}
	if second := m.out.String(); strings.Contains(second, "changed") || strings.Contains(second, "FAIL") {
		t.Errorf("the second run changed something:\n%s", second)
	}
	if changing := m.changing(); len(changing) != 0 {
		t.Errorf("the second run ran commands that change the host: %v", changing)
	}
}

// Without AppArmor (Arch without the kernel parameter, or a VPS whose
// bootloader is not the owner's) bootstrap warns, names the parameter,
// puts the profiles in place for the boot that has it, and does the rest.
func TestBootstrapWarnsWhenAppArmorIsOffAndDoesTheRest(t *testing.T) {
	m := newMachine(t)
	m.write("/sys/kernel/security/lsm", "ability,landlock,lockdown,yama,bpf")

	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatalf("bootstrap failed without AppArmor: %v\n%s", err, m.out)
	}
	report := m.out.String()
	if !strings.Contains(report, "warn     AppArmor is active: not active") || !strings.Contains(report, "lsm=landlock,lockdown,yama,integrity,apparmor,bpf") {
		t.Errorf("the report does not warn and name the missing kernel parameter:\n%s", report)
	}
	for _, command := range m.commands {
		if strings.Contains(command, "grub") {
			t.Errorf("bootstrap ran %q; it must never edit the bootloader", command)
		}
		if strings.HasPrefix(command, "apparmor_parser") {
			t.Errorf("bootstrap ran %q, which cannot work without AppArmor", command)
		}
	}
	if m.read(t, "/etc/apparmor.d/claw") == "" {
		t.Error("the profile was not put in place for the boot that has AppArmor on")
	}
	if !m.userExists || !m.networks["claw-offline"] || !m.enabledUnits["claw.service"] {
		t.Error("bootstrap stopped at the warning instead of doing the rest")
	}
	if text := m.host.Doctor(context.Background()).String(); !strings.Contains(text, "warn  AppArmor: not active") || strings.Contains(text, "AppArmor profile claw") {
		t.Errorf("doctor does not warn once, without checking profiles that cannot load:\n%s", text)
	}
}

func TestBootstrapRefusesAUserInIncusAdmin(t *testing.T) {
	m := newMachine(t)
	m.userExists, m.groups = true, "claw incus incus-admin"
	os.MkdirAll(filepath.Join(m.root, "home/claw"), 0o755)
	err := m.bootstrap(t, BootstrapOptions{})
	if err == nil || !strings.Contains(m.out.String(), "incus-admin group, which would let it escape its project") {
		t.Errorf("err = %v\n%s", err, m.out)
	}
}

func TestBootstrapKeepsTheOwnersEdits(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/etc/claw/config.yaml", "limits:\n  tasks: 1\n")
	m.write("/etc/claw/skills/research/SKILL.md", "my own version")

	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	if m.read(t, "/etc/claw/config.yaml") != "limits:\n  tasks: 1\n" || m.read(t, "/etc/claw/skills/research/SKILL.md") != "my own version" {
		t.Error("a plain bootstrap overwrote files that already existed")
	}

	// --update refreshes what ships with Claw, but never the two files
	// the owner edits.
	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.read(t, "/etc/claw/skills/research/SKILL.md"), "v1") {
		t.Error("--update did not refresh a shipped skill")
	}
	if m.read(t, "/etc/claw/config.yaml") != "limits:\n  tasks: 1\n" {
		t.Error("--update replaced config.yaml")
	}
}

// Each module's prompts go to /etc/claw/prompts/<module>, root's, for
// the owner to edit: a plain run keeps their edit, --update refreshes it
// as for every shipped prompt, and doctor fails while one is missing.
func TestBootstrapInstallsEachModulesPromptsInItsOwnFolder(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"/etc/claw/prompts/jobs/watch.md": "JUDGE", "/etc/claw/prompts/memory/owner.md": "THE OWNER"} {
		if got := m.read(t, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
		if owner := m.owners[filepath.Join(m.root, path)]; owner != [2]int{0, 0} {
			t.Errorf("%s belongs to %v, want root", path, owner)
		}
	}
	m.write("/etc/claw/prompts/jobs/watch.md", "my own judge")
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	if m.read(t, "/etc/claw/prompts/jobs/watch.md") != "my own judge" {
		t.Error("a plain bootstrap replaced a module's prompt")
	}
	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err != nil {
		t.Fatal(err)
	}
	if m.read(t, "/etc/claw/prompts/jobs/watch.md") != "JUDGE" {
		t.Error("--update did not refresh a module's prompt")
	}

	os.Remove(filepath.Join(m.root, "/etc/claw/prompts/memory/keep.md"))
	if report := m.host.Doctor(context.Background()).String(); !strings.Contains(report, "FAIL  prompts/memory/keep.md: missing or empty") {
		t.Errorf("doctor does not miss the module's prompt:\n%s", report)
	}
}

// The loop's own prompt files are checked like every prompt: doctor fails
// while one is missing.
func TestDoctorFailsWhileALoopPromptIsMissing(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	if report := m.host.Doctor(context.Background()).String(); strings.Contains(report, "prompts/") {
		t.Fatalf("doctor fails the shipped prompts:\n%s", report)
	}
	for _, name := range []string{"task-compact", "chat-log"} {
		os.Remove(filepath.Join(m.root, "/etc/claw/prompts/"+name+".md"))
		if report := m.host.Doctor(context.Background()).String(); !strings.Contains(report, "FAIL  prompts/"+name+".md: missing or empty") {
			t.Errorf("doctor does not miss prompts/%s.md:\n%s", name, report)
		}
	}
}

func TestBootstrapInstallsTheDocsIntoTheGuideSkillDropsRetiredOnesAndUpdateRefreshesThem(t *testing.T) {
	m := newMachine(t)
	// An older bootstrap put README.md in docs/, and shipped a document
	// this binary no longer does.
	m.write("/etc/claw/skills/claw-guide/docs/README.md", "# Claw v0\n")
	m.write("/etc/claw/skills/claw-guide/docs/retired.md", "# Retired\n")
	m.write("/etc/claw/skills/claw-guide/notes.txt", "not a shipped document\n")
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	// The repository's layout, so README.md's links to docs/… still work.
	guide := "/etc/claw/skills/claw-guide/"
	for file, want := range map[string]string{"README.md": "# Claw v1\n", "docs/security.md": "# Security v1\n"} {
		if got := m.read(t, guide+file); got != want {
			t.Errorf("%s = %q, want %q", file, got, want)
		}
		if owner := m.owners[filepath.Join(m.root, guide+file)]; owner != [2]int{0, 0} {
			t.Errorf("%s belongs to %v, want root", file, owner)
		}
	}
	for _, gone := range []string{"docs/README.md", "docs/retired.md"} {
		if _, err := os.Stat(filepath.Join(m.root, guide+gone)); err == nil {
			t.Errorf("%s, which the binary no longer ships, is still there", gone)
		}
	}
	if m.read(t, guide+"notes.txt") == "" {
		t.Error("a file outside the guide's docs/ was deleted")
	}

	m.host.Docs = docs("v2")
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	if m.read(t, guide+"docs/security.md") != "# Security v1\n" {
		t.Error("a plain bootstrap replaced the installed docs")
	}
	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err != nil {
		t.Fatal(err)
	}
	if m.read(t, guide+"README.md") != "# Claw v2\n" || m.read(t, guide+"docs/security.md") != "# Security v2\n" {
		t.Error("--update did not refresh the docs")
	}
}

// The kernel's and each module's settings and the jobs Claw ships are the
// owner's to edit where they are installed: a plain run or --update puts
// in one that is missing and keeps one the owner changed, saying so on
// --update.
func TestBootstrapInstallsModuleSettingsAndShippedJobsAndUpdateKeepsTheOwners(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	files := shipped()
	for _, path := range []string{"kernel/config.yaml", "memory/config.yaml", "jobs/config.yaml", "jobs/evening.yaml"} {
		if got := m.read(t, "/etc/claw/"+path); got != string(files["etc/"+path].Data) {
			t.Errorf("%s = %q, want the shipped one", path, got)
		}
	}

	m.write("/etc/claw/kernel/config.yaml", "tools:\n  images: 2\n")
	m.write("/etc/claw/memory/config.yaml", "search:\n  default: 3\n")
	m.write("/etc/claw/jobs/evening.yaml", "name: evening\nschedule: \"30 21 * * *\"\nprompt: Sum up the day.\n")
	os.Remove(filepath.Join(m.root, "/etc/claw/jobs/config.yaml"))
	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err != nil {
		t.Fatal(err)
	}
	if m.read(t, "/etc/claw/kernel/config.yaml") != "tools:\n  images: 2\n" ||
		m.read(t, "/etc/claw/memory/config.yaml") != "search:\n  default: 3\n" || !strings.Contains(m.read(t, "/etc/claw/jobs/evening.yaml"), "30 21") {
		t.Error("--update replaced the owner's settings or job")
	}
	if m.read(t, "/etc/claw/jobs/config.yaml") != string(files["etc/jobs/config.yaml"].Data) {
		t.Error("--update did not put back a settings file that was missing")
	}
	for _, path := range []string{"/etc/claw/kernel/config.yaml", "/etc/claw/memory/config.yaml", "/etc/claw/jobs/evening.yaml"} {
		if !strings.Contains(m.out.String(), "kept "+path+": yours differs from the shipped one") {
			t.Errorf("--update did not say it kept %s:\n%s", path, m.out)
		}
	}
}

// memorySettings is a shipped memory settings file with groups,
// comments and blank lines, as the real ones have.
const memorySettings = `# memory's settings

# What is shown.
search:
  # Entries returned.
  default: 8

# The organise pass.
organise:
  # How often every topic is tidied.
  tidy_every: 168h
`

// ownersMemorySettings is the owner's edit of it, made under an older
// version that had organise.waiting.
const ownersMemorySettings = `# memory's settings

# What is shown.
search:
  # Entries returned. Fewer: I like it short.
  default: 3

# The organise pass.
organise:
  # How often every topic is tidied.
  tidy_every: 24h
  # How long an entry waits (gone in this version).
  waiting: 5
`

// A key a newer version dropped would leave the owner's whole settings
// file unused, so --update takes it out, and only it: their values,
// comments and layout stay, their old file is kept beside it, and a line
// names both. A second run finds nothing to remove.
func TestBootstrapUpdateRemovesADroppedKeyFromTheOwnersSettingsAndKeepsTheirsBeside(t *testing.T) {
	m := newMachine(t)
	m.host.Files.(fstest.MapFS)["etc/memory/config.yaml"] = &fstest.MapFile{Data: []byte(memorySettings)}
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	path := "/etc/claw/memory/config.yaml"
	m.write(path, ownersMemorySettings)
	full := filepath.Join(m.root, path)
	os.Chmod(full, 0o640)
	m.owners[full] = [2]int{0, 0}

	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err != nil {
		t.Fatalf("bootstrap --update: %v\n%s", err, m.out)
	}
	want := strings.Replace(ownersMemorySettings, "  # How long an entry waits (gone in this version).\n  waiting: 5\n", "", 1)
	if got := m.read(t, path); got != want {
		t.Errorf("the owner's settings after --update:\n%s\nwant only organise.waiting gone:\n%s", got, want)
	}
	if got := m.read(t, path+UpdateSuffix); got != ownersMemorySettings {
		t.Errorf("%s%s = %q, want the owner's file as it was", path, UpdateSuffix, got)
	}
	for _, file := range []string{full, full + UpdateSuffix} {
		if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o640 {
			t.Errorf("%s: %v, want mode 0640 as the owner's file had", file, err)
		}
	}
	for _, name := range []string{"config.yaml", "config.yaml" + UpdateSuffix} {
		chowned := false
		for recorded, owner := range m.owners {
			if strings.HasPrefix(filepath.Base(recorded), "."+name+".") && owner == [2]int{0, 0} {
				chowned = true
			}
		}
		if !chowned {
			t.Errorf("%s was not written as root's", name)
		}
	}
	line := "removed from " + path + " the keys this version no longer knows: organise.waiting; yours is " + path + UpdateSuffix
	if !strings.Contains(m.out.String(), line) || !strings.Contains(m.out.String(), "changed  configuration in /etc/claw") {
		t.Errorf("--update did not say what it removed:\n%s", m.out)
	}

	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(m.out.String(), "removed from") || m.read(t, path) != want || m.read(t, path+UpdateSuffix) != ownersMemorySettings {
		t.Errorf("a second --update removed something again:\n%s", m.out)
	}
}

// A settings file whose keys this version all knows is not rewritten, even
// in a layout the YAML encoder would change, and one that does not parse
// is left for doctor to name.
func TestBootstrapUpdateLeavesSettingsWithNoUnknownKeyUntouched(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"/etc/claw/memory/config.yaml": "search:\n    # four spaces, mine\n    default: 3   # fewer\n",
		"/etc/claw/kernel/config.yaml": "tools: [images: 2\n",
	}
	for path, content := range files {
		m.write(path, content)
	}
	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err != nil {
		t.Fatalf("bootstrap --update: %v\n%s", err, m.out)
	}
	for path, content := range files {
		if got := m.read(t, path); got != content {
			t.Errorf("%s = %q, want it untouched", path, got)
		}
		if _, err := os.Stat(filepath.Join(m.root, path+UpdateSuffix)); err == nil {
			t.Errorf("%s was backed up with nothing removed", path)
		}
	}
	if strings.Contains(m.out.String(), "removed from") {
		t.Errorf("--update says it removed something:\n%s", m.out)
	}
}

// Only --update removes unknown keys: a plain run keeps every file the
// owner has, and --force replaces the file anyway, keeping theirs as
// <name>.before-force.
func TestBootstrapRemovesUnknownSettingsKeysOnlyOnUpdate(t *testing.T) {
	path := "/etc/claw/memory/config.yaml"
	mine := "search:\n  default: 3\n  retired: 1\n"
	for _, opts := range []BootstrapOptions{{}, {Force: true}, {Update: true, Force: true}} {
		m := newMachine(t)
		if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
			t.Fatal(err)
		}
		m.write(path, mine)
		if err := m.bootstrap(t, opts); err != nil {
			t.Fatalf("bootstrap %+v: %v\n%s", opts, err, m.out)
		}
		want := mine
		if opts.Force {
			want = string(shipped()["etc/memory/config.yaml"].Data)
			if got := m.read(t, path+ForceSuffix); got != mine {
				t.Errorf("%+v: %s%s = %q, want the owner's", opts, path, ForceSuffix, got)
			}
		}
		if got := m.read(t, path); got != want {
			t.Errorf("%+v: %s = %q, want %q", opts, path, got, want)
		}
		if _, err := os.Stat(filepath.Join(m.root, path+UpdateSuffix)); err == nil || strings.Contains(m.out.String(), "removed from") {
			t.Errorf("%+v removed unknown keys:\n%s", opts, m.out)
		}
	}
}

func TestBootstrapForceReplacesEveryShippedFileAndKeepsTheOwnersBeside(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	owners := map[string]string{
		"/etc/claw/config.yaml":              "limits:\n  tasks: 1\n",
		"/etc/claw/rules.yaml":               "default_effect: read\n",
		"/etc/claw/litellm.yaml":             "model_list: [mine]\n",
		"/etc/claw/skills/research/SKILL.md": "my own version",
		"/etc/claw/memory/config.yaml":       "search:\n  default: 3\n",
		"/etc/claw/jobs/evening.yaml":        "",
		"/etc/apparmor.d/claw":               "profile claw flags=(attach_disconnected) {}\n",
	}
	for path, content := range owners {
		m.write(path, content)
	}
	// Data, secrets and files that do not ship stay as they are.
	untouched := map[string]string{
		"/etc/claw/jobs/digest.yaml":         "schedule: daily\n",
		"/var/lib/claw/db/core.db":           "data",
		"/etc/claw/prompts/extra-of-mine.md": "mine",
	}
	for path, content := range untouched {
		m.write(path, content)
	}
	m.host.Secrets.Seal(context.Background(), secrets.Secret{Name: "some_key", Kind: secrets.KindSecret, Value: "sk-1",
		Targets: []secrets.Target{{Kind: secrets.TargetOwner}}})
	sealed := m.read(t, "/etc/credstore.encrypted/claw.some_key")
	untouched["/etc/credstore.encrypted/claw.some_key"] = sealed

	if err := m.bootstrap(t, BootstrapOptions{Force: true}); err != nil {
		t.Fatalf("bootstrap --force: %v\n%s", err, m.out)
	}
	files := shipped()
	for path, mine := range owners {
		source := "etc/" + strings.TrimPrefix(path, "/etc/claw/")
		if strings.HasPrefix(path, "/etc/apparmor.d/") {
			source = "tools/deploy/apparmor/" + filepath.Base(path)
		}
		if got := m.read(t, path); got != string(files[source].Data) {
			t.Errorf("%s = %q, want the shipped %q", path, got, files[source].Data)
		}
		if got := m.read(t, path+ForceSuffix); got != mine {
			t.Errorf("%s%s = %q, want the owner's %q", path, ForceSuffix, got, mine)
		}
	}
	for path, content := range untouched {
		if got := m.read(t, path); got != content {
			t.Errorf("%s was changed to %q", path, got)
		}
	}
	if _, err := os.Stat(filepath.Join(m.root, "/etc/claw/prompts/system.md"+ForceSuffix)); err == nil {
		t.Error("a file that was already the shipped one was backed up")
	}
	if !strings.Contains(strings.Join(m.commands, "\n"), "apparmor_parser --replace "+filepath.Join(m.root, "/etc/apparmor.d/claw")) {
		t.Errorf("the replaced profile was not loaded:\n%s", strings.Join(m.commands, "\n"))
	}

	// A second --force finds nothing to replace and keeps the backups.
	if err := m.bootstrap(t, BootstrapOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(m.out.String(), "changed  shipped files replaced") || m.read(t, "/etc/claw/config.yaml"+ForceSuffix) != owners["/etc/claw/config.yaml"] {
		t.Errorf("a second --force replaced something again:\n%s", m.out)
	}
}

// An offline network made by an earlier bootstrap still looked names up
// upstream for its instances; the next run stops that.
func TestBootstrapStopsAnOlderOfflineNetworkLookingNamesUp(t *testing.T) {
	m := newMachine(t)
	m.networks["claw-offline"] = true
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := m.networkKeys["raw.dnsmasq"]; got != "no-resolv" {
		t.Errorf("raw.dnsmasq = %q, want no-resolv", got)
	}
	if !strings.Contains(strings.Join(m.changing(), "\n"), "incus network set claw-offline raw.dnsmasq=no-resolv") {
		t.Errorf("the setting was not changed: %v", m.changing())
	}
}

func TestBootstrapOpensUfwForTheBridges(t *testing.T) {
	m := newMachine(t)
	m.ufwActive = true
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	ran := strings.Join(m.commands, "\n")
	for _, want := range []string{
		"ufw route allow out on incusbr-961",
		"ufw allow in on claw-offline to any port 67 proto udp",
	} {
		if !strings.Contains(ran, want) {
			t.Errorf("missing %q in:\n%s", want, ran)
		}
	}
	// Names are not looked up for the offline bridge.
	if strings.Contains(ran, "on claw-offline to any port 53") {
		t.Error("the offline bridge may ask the host for names")
	}
	// The offline bridge is never given a route to anywhere.
	if strings.Contains(ran, "ufw route allow in on claw-offline") || strings.Contains(ran, "ufw route allow out on claw-offline") {
		t.Error("the offline bridge was allowed to route")
	}
}

func TestBootstrapInitialisesIncusOnceOnAFreshHost(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatalf("bootstrap: %v\n%s", err, m.out)
	}
	ran := strings.Join(m.commands, "\n")
	for _, want := range []string{
		"systemctl --quiet enable --now incus.socket incus-user.socket\nincus admin waitready",
		"incus admin init --minimal\nincus admin waitready",
	} {
		if !strings.Contains(ran, want) {
			t.Errorf("missing %q in:\n%s", want, ran)
		}
	}
	if !strings.Contains(m.out.String(), "changed  Incus\n") {
		t.Errorf("the Incus step did not report a change:\n%s", m.out)
	}
	for _, file := range []string{"/etc/subuid", "/etc/subgid"} {
		if !strings.Contains(m.read(t, file), "root:1000000:1000000000\n") {
			t.Errorf("%s lacks root's id range", file)
		}
	}

	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatalf("second bootstrap: %v\n%s", err, m.out)
	}
	if ran := strings.Join(m.commands, "\n"); strings.Contains(ran, "incus admin init") || strings.Contains(ran, "enable --now") {
		t.Errorf("the second run initialised Incus again:\n%s", ran)
	}
	if !strings.Contains(m.out.String(), "ok       Incus\n") {
		t.Errorf("the second run:\n%s", m.out)
	}
}

func TestBootstrapLeavesAnInitialisedIncusAlone(t *testing.T) {
	m := newMachine(t)
	m.storage = true
	for _, socket := range []string{"incus.socket", "incus-user.socket"} {
		m.enabledUnits[socket], m.activeUnits[socket] = true, true
	}
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatalf("bootstrap: %v\n%s", err, m.out)
	}
	if ran := strings.Join(m.commands, "\n"); strings.Contains(ran, "incus admin init") || strings.Contains(ran, "enable --now incus") {
		t.Errorf("an initialised Incus was set up again:\n%s", ran)
	}
}

// systemctl is-enabled and is-active succeed when any one unit they are
// given is, so each socket is checked on its own.
func TestBootstrapEnablesTheIncusSocketThatIsNotEnabled(t *testing.T) {
	m := newMachine(t)
	m.storage = true
	m.enabledUnits["incus.socket"], m.activeUnits["incus.socket"] = true, true
	m.activeUnits["incus-user.socket"] = true
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatalf("bootstrap: %v\n%s", err, m.out)
	}
	if ran := strings.Join(m.commands, "\n"); !strings.Contains(ran, "systemctl --quiet enable --now incus-user.socket\n") {
		t.Errorf("incus-user.socket was not enabled on its own:\n%s", ran)
	}
}

func TestDoctor(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/dev/tpmrm0", "")
	m.write("/sys/kernel/security/apparmor/profiles", "claw (complain)\nclaw-litellm (enforce)\n")
	m.host.Secrets.Seal(context.Background(), secrets.Secret{Name: "litellm_key", Kind: secrets.KindSecret, Value: "sealed",
		Targets: []secrets.Target{{Kind: secrets.TargetGateway}}})
	m.projectKeys["restricted"] = "true"
	m.activeUnits["claw-litellm.service"] = true
	// Not meant to run, so its not running is only a warning.
	delete(m.enabledUnits, "claw.service")

	report := m.host.Doctor(context.Background())
	text := report.String()
	for _, want := range []string{
		"ok    config.yaml",
		"ok    rules.yaml",
		"ok    AppArmor: active",
		"warn  AppArmor profile claw: in complain mode",
		"ok    AppArmor profile claw-litellm: enforcing",
		"ok    user claw: in the incus group, not in incus-admin",
		"ok    /var/lib/claw",
		"ok    service unit: runs /usr/local/bin/claw as claw, no environment files",
		"ok    secrets: sealed to the TPM",
		"ok    boxes: virtual machines",
		"ok    Incus project user-961: restricted; only /home/claw,/etc/claw/skills,/var/lib/claw/skills can be mounted",
		"ok    offline network: nothing is routed to or from claw-offline, and the host answers it only DHCP",
		"warn  service: claw.service is not running (not enabled",
		"ok    service: claw-litellm.service is running",
		"ok    model gateway secrets: only those litellm.yaml names",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
	if report.Failed() {
		t.Errorf("a healthy host failed the check:\n%s", text)
	}
}

func TestDoctorNamesWhatIsWrong(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/etc/claw/config.yaml", "limits:\n  tasks: 0\nchannels:\n  telegram:\n    token: telegram_bot_token\n    owner_ids: [1]\n")
	m.write("/etc/claw/.env", "ANTHROPIC_API_KEY=sk-oops")
	os.Remove(filepath.Join(m.root, "/dev/tpmrm0"))
	m.write("/etc/claw/abilities/broken.yaml", "name: [")
	m.groups = "claw incus incus-admin"
	m.projectKeys["restricted.devices.disk.paths"] = "/"
	m.networkKeys["raw.dnsmasq"] = ""
	m.oldTable = true
	os.Chmod(filepath.Join(m.root, "/var/lib/claw"), 0o755)

	report := m.host.Doctor(context.Background())
	text := report.String()
	for _, want := range []string{
		"FAIL  config.yaml:", "line 2: limits.tasks must be positive",
		"FAIL  installed file:", "broken.yaml",
		"FAIL  user claw: is in incus-admin",
		"FAIL  /var/lib/claw: accessible to users other than its owner (mode 755)",
		"FAIL  environment files:",
		"warn  secrets: sealed with the host key: root on this machine (and a VPS provider) could decrypt them",
		`FAIL  Incus project user-961: restricted.devices.disk.paths is "/", want "/home/claw,/etc/claw/skills,/var/lib/claw/skills"`,
		"FAIL  offline network: claw-offline looks names up for its instances upstream",
		"FAIL  offline network: the loaded table is an older one",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
	if !report.Failed() {
		t.Error("Failed() is false for a broken host")
	}
}

// systemctl is-active succeeds when any one unit it is given is active,
// so doctor asks about each Incus socket on its own and names the one
// that is down.
func TestDoctorNamesTheIncusSocketThatIsNotActive(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.activeUnits["incus-user.socket"] = false
	text := m.host.Doctor(context.Background()).String()
	if !strings.Contains(text, "FAIL  Incus: incus-user.socket not active; run: sudo claw bootstrap") {
		t.Errorf("the report does not name the socket that is down:\n%s", text)
	}
}

// config.yaml is Claw's own: an ability keeps its configuration in
// its own files, so a block for one is a mistake doctor points at.
func TestDoctorRefusesAbilityConfigurationInConfigYAML(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/etc/claw/config.yaml", "ability_settings:\n  mail:\n    host: imap.example.org\n"+prices)
	report := m.host.Doctor(context.Background()).String()
	if !strings.Contains(report, "FAIL  config.yaml") || !strings.Contains(report, "ability_settings") {
		t.Errorf("the report does not point at ability_settings:\n%s", report)
	}
}

func TestDoctorNamesAFeatureClawDoesNotHave(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/etc/claw/config.yaml", "features:\n  memroy: false\n"+prices)
	report := m.host.Doctor(context.Background()).String()
	if !strings.Contains(report, "FAIL  features: config.yaml switches memroy, which Claw does not have; the features are jobs, memory") {
		t.Errorf("the report lacks the unknown feature:\n%s", report)
	}
}

// A key that moved out of config.yaml is a warning with its line and its
// new place, not a failure: the file still loads.
func TestDoctorWarnsAboutAKeyThatMoved(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/etc/claw/config.yaml", "notify:\n  result: true\n  job_report: when_relevant\n"+prices)
	report := m.host.Doctor(context.Background()).String()
	if !strings.Contains(report, "warn  config.yaml: line 3: notify.job_report is no longer read here: it moved to the jobs module's settings, /etc/claw/jobs/config.yaml") ||
		strings.Contains(report, "FAIL  config.yaml") {
		t.Errorf("the report does not warn about the moved key:\n%s", report)
	}
}

func TestDoctorWarnsAboutShippedRulesMissingFromTheOwnersRules(t *testing.T) {
	m := newMachine(t)
	files := shipped()
	files["etc/rules.yaml"] = &fstest.MapFile{Data: []byte("default_effect: external\nrules:\n" +
		"  - {name: no-deleting, tool: \"*.*delete*\", verdict: block}\n" +
		"  - {name: no-paying, tool: \"*.*pay*\", verdict: block}\n" +
		"  - {name: ask-before-sending, tool: \"*.*send*\", verdict: classify}\n")}
	m.host.Files = files
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	if report := m.host.Doctor(context.Background()).String(); strings.Contains(report, "lacks rules") {
		t.Errorf("rules as shipped were reported missing:\n%s", report)
	}

	// The owner's file, from an older release, with a rule of their own.
	m.write("/etc/claw/rules.yaml", "default_effect: external\nrules:\n"+
		"  - {name: no-deleting, tool: \"*.*delete*\", verdict: block}\n"+
		"  - {name: my-own, tool: \"*.*post*\", verdict: classify}\n")
	report := m.host.Doctor(context.Background())
	text := report.String()
	want := "warn  rules.yaml: lacks rules this Claw ships: no-paying, ask-before-sending. To take them in"
	if !strings.Contains(text, want) || !strings.Contains(text, "diff /etc/claw/rules.yaml etc/rules.yaml") {
		t.Errorf("the report lacks %q and how to compare:\n%s", want, text)
	}
	if strings.Contains(text, "FAIL  rules.yaml") {
		t.Errorf("a missing shipped rule failed the check; it is only a warning:\n%s", text)
	}
}

func TestDoctorChecksTheModulesDatabasesToo(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/var/lib/claw/modules/memory/index.db", "not a database")
	m.write("/var/lib/claw/modules/reminders/reminders.db", "not a database")
	report := m.host.Doctor(context.Background()).String()
	for _, want := range []string{
		"FAIL  database memory/index:", "It is only an index: delete",
		"FAIL  database reminders/reminders:",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("the report lacks %q:\n%s", want, report)
		}
	}
}

func TestBootstrapInstallsTheGatewayExactlyAsLocked(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatalf("bootstrap: %v\n%s", err, m.out)
	}
	installs := strings.Join(m.commands, "\n")
	venv := "/usr/local/lib/claw/litellm/" + lockVenv(shipped())
	for _, want := range []string{
		"python3 -m venv --clear " + venv,
		venv + "/bin/python -m pip install --quiet --no-input --require-hashes --only-binary=:all: --no-deps --requirement " + venv + ".requirements.txt",
	} {
		if !strings.Contains(installs, want) {
			t.Errorf("bootstrap did not run %q:\n%s", want, installs)
		}
	}
	if pointed, err := os.Readlink(filepath.Join(m.root, "/usr/local/lib/claw/litellm/venv")); err != nil || pointed != lockVenv(shipped()) {
		t.Errorf("venv points at %q (%v), want %s", pointed, err, lockVenv(shipped()))
	}
	if info, err := os.Stat(filepath.Join(m.root, "/usr/local/lib/claw/litellm/run")); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("the start script: %v", err)
	}
	if m.read(t, "/etc/claw/litellm.yaml") == "" {
		t.Error("the gateway's configuration was not installed")
	}

	// The same lock is not installed twice; the owner's edits of the
	// gateway's configuration survive an update.
	m.commands = nil
	m.write("/etc/claw/litellm.yaml", "model_list: [mine]\n")
	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(m.commands, "\n"), "pip install") {
		t.Error("an unchanged lock was installed again")
	}
	if m.read(t, "/etc/claw/litellm.yaml") != "model_list: [mine]\n" {
		t.Error("an update replaced the owner's gateway configuration")
	}
}

// lockVenv is the folder name of the gateway's environment for the lock in
// files.
func lockVenv(files fstest.MapFS) string {
	sum := sha256.Sum256(files["tools/deploy/litellm/requirements.txt"].Data)
	return "venv-" + hex.EncodeToString(sum[:])[:16]
}

// A new pin is built beside the running gateway, switched to in one step,
// and the running gateway is restarted onto it; the old one is removed
// only then. Before that, nothing of the running one is touched.
func TestBootstrapMovesTheGatewayToANewPinBesideTheRunningOne(t *testing.T) {
	m := newMachine(t)
	// A host from before environments were kept apart: venv is a folder.
	m.write("/usr/local/lib/claw/litellm/venv/bin/litellm", "old code")
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatalf("bootstrap: %v\n%s", err, m.out)
	}
	first := lockVenv(shipped())
	os.MkdirAll(filepath.Join(m.root, "/usr/local/lib/claw/litellm", first, "bin"), 0o755)
	if _, err := os.Stat(filepath.Join(m.root, "/usr/local/lib/claw/litellm/venv-previous")); err == nil {
		t.Error("the folder from before was kept after the switch")
	}

	m.activeUnits["claw-litellm.service"] = true
	files := shipped()
	files["tools/deploy/litellm/requirements.txt"] = &fstest.MapFile{Data: []byte("litellm==1.106.3 --hash=sha256:11\n")}
	m.host.Files = files
	m.write("/etc/claw/litellm.yaml", m.read(t, "/etc/claw/litellm.yaml")) // unchanged
	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err != nil {
		t.Fatalf("bootstrap with a new pin: %v\n%s", err, m.out)
	}
	second := lockVenv(files)
	ran := strings.Join(m.commands, "\n")
	build := strings.Index(ran, "python3 -m venv --clear /usr/local/lib/claw/litellm/"+second)
	restart := strings.Index(ran, "systemctl restart claw-litellm.service")
	if build < 0 || restart < build {
		t.Errorf("want the new pin built, then the gateway restarted:\n%s", ran)
	}
	if strings.Contains(ran, "venv --clear /usr/local/lib/claw/litellm/venv\n") {
		t.Error("the running environment was cleared in place")
	}
	if pointed, _ := os.Readlink(filepath.Join(m.root, "/usr/local/lib/claw/litellm/venv")); pointed != second {
		t.Errorf("venv points at %q, want %s", pointed, second)
	}
	if _, err := os.Stat(filepath.Join(m.root, "/usr/local/lib/claw/litellm", first)); err == nil {
		t.Error("the old environment was kept after the switch")
	}

	// A build that fails leaves the running gateway as it was.
	files["tools/deploy/litellm/requirements.txt"] = &fstest.MapFile{Data: []byte("litellm==9.9.9 --hash=sha256:22\n")}
	failing := m.host.Run
	m.host.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "pip install") {
			return nil, errors.New("pip: hash mismatch")
		}
		return failing(ctx, name, args...)
	}
	if err := m.bootstrap(t, BootstrapOptions{}); err == nil {
		t.Error("bootstrap did not report the failed build")
	}
	if pointed, _ := os.Readlink(filepath.Join(m.root, "/usr/local/lib/claw/litellm/venv")); pointed != second {
		t.Errorf("after a failed build venv points at %q, want the working %s", pointed, second)
	}
}

// The gateway is handed the secrets litellm.yaml names and no other, and
// a running gateway is restarted when that changes.
func TestBootstrapHandsTheGatewayOnlyTheSecretsItNames(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	dropIn := m.read(t, GatewayCredentialsFile)
	if !strings.Contains(dropIn, "[Service]\nLoadCredentialEncrypted=claw.litellm_key\n") || strings.Contains(dropIn, "in_a_comment") {
		t.Errorf("drop-in:\n%s", dropIn)
	}

	m.activeUnits["claw-litellm.service"] = true
	m.write("/etc/claw/litellm.yaml", "model_list:\n  - litellm_params: {api_key: os.environ/ANTHROPIC_API_KEY}\n"+
		"  - litellm_params: {api_key: os.environ/ANTHROPIC_API_KEY}\ngeneral_settings: {master_key: os.environ/LITELLM_KEY}\n")
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := m.read(t, GatewayCredentialsFile); !strings.HasSuffix(got,
		"[Service]\nLoadCredentialEncrypted=claw.anthropic_api_key\nLoadCredentialEncrypted=claw.litellm_key\n") {
		t.Errorf("drop-in after a change:\n%s", got)
	}
	ran := strings.Join(m.commands, "\n")
	if !strings.Contains(ran, "systemctl daemon-reload\nsystemctl --quiet is-active claw-litellm.service\nsystemctl restart claw-litellm.service") {
		t.Errorf("the gateway was not reloaded and restarted:\n%s", ran)
	}
}

// A profile kept in place but not loaded (after a reboot without the
// AppArmor service, say) is loaded from the owner's own file.
func TestBootstrapLoadsAKeptProfileThatIsNotLoaded(t *testing.T) {
	m := newMachine(t)
	m.write("/etc/apparmor.d/claw", "profile claw flags=(attach_disconnected) {}\n") // switched to enforce
	m.write("/sys/kernel/security/apparmor/profiles", "claw-litellm (complain)\n")
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	ran := strings.Join(m.commands, "\n")
	if !strings.Contains(ran, "apparmor_parser --replace "+filepath.Join(m.root, "/etc/apparmor.d/claw")) {
		t.Errorf("the kept profile was not loaded:\n%s", ran)
	}
	if m.read(t, "/etc/apparmor.d/claw") != "profile claw flags=(attach_disconnected) {}\n" {
		t.Error("the owner's profile was replaced")
	}
	if strings.Count(ran, "apparmor_parser") != 2 {
		t.Errorf("want the kept profile loaded and the missing one installed, ran:\n%s", ran)
	}
}

func TestDoctorWantsTheSecretsTheGatewayNames(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/etc/claw/config.yaml", "providers:\n  litellm:\n    kind: anthropic\n    key: litellm_key\n    base_url: http://127.0.0.1:4000\n  odd:\n    kind: telepathy\n    key: k\nchannels:\n  signal:\n    token: t\n    owner_ids: [1]\n"+prices)
	m.write("/etc/claw/litellm.yaml", "model_list:\n  - litellm_params: {api_key: os.environ/ANTHROPIC_API_KEY}\n")
	report := m.host.Doctor(context.Background()).String()
	for _, want := range []string{
		"FAIL  secret anthropic_api_key: not set; run: sudo claw secret set anthropic_api_key --target gateway\n",
		"FAIL  secret t: not set; run: sudo claw secret set t --target channel:signal\n",
		`FAIL  provider odd: no provider kind is named "telepathy"`,
		`FAIL  channel signal: Claw has no chat channel named "signal"; it has telegram`,
		// Enabled, so meant to run: systemd has given up on it.
		"FAIL  service: claw-litellm.service is enabled but not running; see: journalctl -u claw-litellm.service",
		// litellm.yaml now names a secret the gateway is not handed.
		"FAIL  model gateway secrets: they no longer match litellm.yaml; run: sudo claw bootstrap",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("the report lacks %q:\n%s", want, report)
		}
	}
	if strings.Contains(report, "in_a_comment") {
		t.Errorf("a name in a comment was taken for a secret:\n%s", report)
	}
}

// At the end of a bootstrap a stopped service is expected (not started
// yet, or stopped by the update), so it is a warning there; doctor itself
// still fails it.
func TestAStoppedServiceIsAWarningAfterBootstrapAndAFailureForDoctor(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	after := m.host.DoctorAfterBootstrap(context.Background()).String()
	if want := "warn  service: claw-litellm.service is stopped; start it: sudo systemctl start claw-litellm.service"; !strings.Contains(after, want) {
		t.Errorf("after bootstrap the report lacks %q:\n%s", want, after)
	}
	if strings.Contains(after, "FAIL  service:") {
		t.Errorf("after bootstrap a stopped service failed:\n%s", after)
	}
	if doctor := m.host.Doctor(context.Background()).String(); !strings.Contains(doctor, "FAIL  service: claw-litellm.service is enabled but not running") {
		t.Errorf("doctor no longer fails a stopped service:\n%s", doctor)
	}
}

func TestBootstrapMakesTheGatewayKeyOnce(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	first := m.read(t, "/etc/credstore.encrypted/claw.litellm_key")
	key, ok := secrets.Decode("litellm_key", []byte(first))
	if !ok || len(key.Value) != 64 || key.TargetList() != "gateway" {
		t.Fatalf("litellm_key = %+v, want 32 random bytes in hex for the gateway", key)
	}
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	if m.read(t, "/etc/credstore.encrypted/claw.litellm_key") != first {
		t.Error("a second bootstrap replaced the gateway key")
	}
}

// The gateway is handed only the secrets litellm.yaml names whose targets
// include it, and none that is switched off.
func TestTheGatewayGetsOnlySecretsMeantForIt(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/etc/claw/litellm.yaml", "model_list:\n  - litellm_params: {api_key: os.environ/ANTHROPIC_API_KEY}\n"+
		"  - litellm_params: {api_key: os.environ/OTHER_KEY}\ngeneral_settings: {master_key: os.environ/LITELLM_KEY}\n")
	ctx := context.Background()
	m.host.Secrets.Seal(ctx, secrets.Secret{Name: "anthropic_api_key", Kind: secrets.KindSecret, Value: "sk-1", Targets: []secrets.Target{{Kind: secrets.TargetOwner}}})
	m.host.Secrets.Seal(ctx, secrets.Secret{Name: "other_key", Kind: secrets.KindSecret, Value: "sk-2", Disabled: true, Targets: []secrets.Target{{Kind: secrets.TargetGateway}}})
	if _, err := m.host.SyncGatewayCredentials(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.read(t, GatewayCredentialsFile); !strings.HasSuffix(got, "[Service]\nLoadCredentialEncrypted=claw.litellm_key\n") {
		t.Errorf("drop-in:\n%s", got)
	}
}

// Arch's profile for dnsmasq allows LXD's network files, not Incus's:
// bootstrap adds the missing rules to its local file once, keeps the
// owner's own lines there, and reloads the profile only when it added one.
func TestBootstrapLetsTheDistributionsDnsmasqProfileReadIncusFiles(t *testing.T) {
	m := newMachine(t)
	m.write("/etc/apparmor.d/usr.sbin.dnsmasq", "profile dnsmasq /usr/{bin,sbin}/dnsmasq {\n  include if exists <local/usr.sbin.dnsmasq>\n}\n")
	m.write("/etc/apparmor.d/local/usr.sbin.dnsmasq", "# mine\n/srv/tftp/** r,\n/var/lib/incus/networks/*/dnsmasq.pid rw,\n")
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	local := m.read(t, "/etc/apparmor.d/local/usr.sbin.dnsmasq")
	for _, want := range append([]string{"# mine", "/srv/tftp/** r,"}, dnsmasqRules...) {
		if strings.Count(local, want+"\n") != 1 {
			t.Errorf("want %q once in the local file:\n%s", want, local)
		}
	}
	reload := "apparmor_parser -r " + filepath.Join(m.root, "/etc/apparmor.d/usr.sbin.dnsmasq")
	if !slices.Contains(m.changing(), reload) {
		t.Errorf("the profile was not reloaded: %v", m.changing())
	}
	if report := m.host.Doctor(context.Background()).String(); strings.Contains(report, "dnsmasq profile") {
		t.Errorf("doctor still complains:\n%s", report)
	}

	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	if again := m.read(t, "/etc/apparmor.d/local/usr.sbin.dnsmasq"); again != local {
		t.Errorf("a second run changed the local file:\n%s", again)
	}
	if slices.Contains(m.changing(), reload) {
		t.Error("a second run reloaded the profile though nothing changed")
	}
}

func TestBootstrapCreatesTheDnsmasqLocalFileAsRoots(t *testing.T) {
	m := newMachine(t)
	m.write("/etc/apparmor.d/usr.sbin.dnsmasq", "profile dnsmasq {}\n")
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(m.root, "/etc/apparmor.d/local/usr.sbin.dnsmasq")
	info, err := os.Stat(local)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 || m.owners[local] != [2]int{0, 0} {
		t.Errorf("mode %v, owner %v; want 0644 and root's", info.Mode().Perm(), m.owners[local])
	}
	if !strings.HasPrefix(m.read(t, "/etc/apparmor.d/local/usr.sbin.dnsmasq"), dnsmasqComment+"\n") {
		t.Error("the added rules do not say who added them")
	}
}

func TestBootstrapLeavesDnsmasqAloneWithoutTheDistributionsProfile(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(m.root, "/etc/apparmor.d/local/usr.sbin.dnsmasq")); err == nil {
		t.Error("a local file was written for a profile that is not there")
	}
}

func TestDoctorSaysWhenTheDnsmasqProfileBlocksIncus(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/etc/apparmor.d/usr.sbin.dnsmasq", "profile dnsmasq {}\n")
	m.write("/etc/apparmor.d/local/usr.sbin.dnsmasq", dnsmasqRules[0]+"\n")
	text := m.host.Doctor(context.Background()).String()
	if !strings.Contains(text, "FAIL  dnsmasq profile:") || !strings.Contains(text, "4 rule(s) missing") || !strings.Contains(text, "run: sudo claw bootstrap") {
		t.Errorf("the report does not name the dnsmasq profile:\n%s", text)
	}
}

// Run without root, as from inside the service when the agent asks for its
// health, the checks only root can make are skipped, never failed: the
// service's sandbox hides the TPM device, systemd and Incus's networks.
func TestDoctorWithoutRootSkipsWhatOnlyRootCanSee(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.host.AsRoot = func() bool { return false }
	// No TPM device, no active units, no Incus networks: as the sandbox
	// shows them.
	report := m.host.Doctor(context.Background())
	text := report.String()
	for _, want := range []string{
		"skip  secrets: needs root to be checked; run: sudo claw doctor",
		"skip  Incus: needs root to be checked",
		"skip  service: needs root to be checked",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "FAIL") && (strings.Contains(line, "secrets:") || strings.Contains(line, "Incus") || strings.Contains(line, "service:")) {
			t.Errorf("a check only root can make failed without root: %s", line)
		}
	}
}

// An earlier version let the offline bridge ask the host for names through
// ufw. Bootstrap removes that rule, and doctor reports it while it is there.
func TestBootstrapRemovesTheOldNameRuleOfTheOfflineBridge(t *testing.T) {
	m := newMachine(t)
	m.ufwActive = true
	m.ufwRules = []string{
		"Anywhere on incusbr-961       ALLOW       Anywhere",
		"53 on claw-offline         ALLOW       Anywhere",
		"53 (v6) on claw-offline    ALLOW       Anywhere (v6)",
	}
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	if ran := strings.Join(m.commands, "\n"); !strings.Contains(ran, "ufw delete allow in on claw-offline to any port 53") {
		t.Errorf("the old rule was not removed:\n%s", ran)
	}
	// The fake keeps listing it, as if the removal had not happened.
	if report := m.host.Doctor(context.Background()).String(); !strings.Contains(report, "FAIL  firewall: ufw still lets claw-offline") {
		t.Errorf("doctor did not report the old rule:\n%s", report)
	}

	m.ufwRules = m.ufwRules[:1]
	if report := m.host.Doctor(context.Background()).String(); !strings.Contains(report, "ok    firewall: ufw lets incusbr-961 through") {
		t.Errorf("doctor did not find the firewall right:\n%s", report)
	}
}

// A module's folder from before the workspace moved into .claw is moved
// to its new place, unless the new one is there already; nothing else of
// the old home is touched.
func TestBootstrapMovesModuleFoldersIntoTheWorkspace(t *testing.T) {
	m := newMachine(t)
	for path, content := range map[string]string{
		"home/claw/memory/global.md":            "- a fact\n",
		"home/claw/jobs/notes.md":               "old jobs\n",
		"home/claw/.claw/modules/jobs/notes.md": "new jobs\n",
		"home/claw/tasks/4/out/report.pdf":      "a result",
	} {
		full := filepath.Join(m.root, path)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(content), 0o644)
	}
	binary := filepath.Join(t.TempDir(), "claw")
	os.WriteFile(binary, []byte("binary"), 0o755)
	if err := m.bootstrap(t, BootstrapOptions{Binary: binary}); err != nil {
		t.Fatalf("bootstrap: %v\n%s", err, m.out)
	}
	for path, want := range map[string]string{
		"home/claw/.claw/modules/memory/global.md": "- a fact\n",
		"home/claw/.claw/modules/jobs/notes.md":    "new jobs\n",
		"home/claw/jobs/notes.md":                  "old jobs\n",
		"home/claw/tasks/4/out/report.pdf":         "a result",
	} {
		if got := m.read(t, "/"+path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(m.root, "home/claw/memory")); err == nil {
		t.Error("the old memory folder is still there")
	}
}

// blocks/install writes down what it placed for each block; doctor names
// a block one of whose files is gone, and how to put it back.
func TestDoctorNamesABlockWhoseInstalledFileIsMissing(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/etc/claw/skills/atlas-guide/SKILL.md", "guide")
	m.write("/etc/claw/boxes/atlas/box.yaml", "type: container\n")
	m.write("/var/lib/claw/blocks/atlas.installed", "# blocks/install atlas\nbox\t/etc/claw/boxes/atlas\nskill\t/etc/claw/skills/atlas-guide\n")
	m.write("/etc/claw/abilities/notes.yaml", "name: notes\n")
	m.write("/var/lib/claw/blocks/notes.installed", "ability\t/etc/claw/abilities/notes.yaml\tabc\nskill\t/etc/claw/skills/notes-guide\n"+
		"kept-job\t/etc/claw/jobs/notes-daily.yaml\nsecret\tnotes_token\n")

	text := m.host.Doctor(context.Background()).String()
	wantLines := []string{
		"ok    block atlas: every file blocks/install placed is in place",
		"warn  block notes: missing what blocks/install placed: /etc/claw/skills/notes-guide; install it again: sudo claw install notes",
	}
	for _, want := range wantLines {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
}

func TestBootstrapLeavesAPackagedBinaryUnitsAndDependenciesToThePackageManager(t *testing.T) {
	m := newMachine(t)
	m.write(PackagedBinary, "packaged binary")
	m.owners[filepath.Join(m.root, PackagedBinary)] = [2]int{0, 0}
	m.write(PackagedUnitDir+"/claw.service", "[Service]\nUser=claw\nExecStart=/usr/bin/claw run\n")

	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatalf("bootstrap: %v\n%s", err, m.out)
	}
	if ran := strings.Join(m.commands, "\n"); strings.Contains(ran, "pacman") {
		t.Errorf("bootstrap ran pacman, although the package manager installed the dependencies:\n%s", ran)
	}
	if _, err := os.Stat(filepath.Join(m.root, BinaryPath)); err == nil {
		t.Errorf("%s was installed beside the package's %s", BinaryPath, PackagedBinary)
	}
	if m.read(t, PackagedBinary) != "packaged binary" {
		t.Error("the package's binary was replaced")
	}
	for _, name := range units {
		if _, err := os.Stat(filepath.Join(m.root, UnitDir, name)); err == nil {
			t.Errorf("%s was written to %s, where it would hide the package's", name, UnitDir)
		}
		if !m.enabledUnits[name] {
			t.Errorf("%s was not enabled", name)
		}
	}
	if !m.activeUnits["claw-offline-net.service"] {
		t.Error("the firewall table was not loaded")
	}

	text := m.host.Doctor(context.Background()).String()
	if !strings.Contains(text, "ok    service unit: runs /usr/bin/claw as claw, no environment files") {
		t.Errorf("doctor did not find the package's unit:\n%s", text)
	}
	if !strings.Contains(text, "ok    "+PackagedBinary) {
		t.Errorf("doctor did not check the package's binary:\n%s", text)
	}
}

func TestBlocksComeFromTheCheckoutOfTheRunningBinaryOrFromThePackage(t *testing.T) {
	m := newMachine(t)
	checkout := t.TempDir()
	if err := os.MkdirAll(filepath.Join(checkout, "blocks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "blocks", "install"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	built := filepath.Join(checkout, "bin", "claw")
	installed := filepath.Join(m.root, BinaryPath)

	if dir, err := m.host.BlocksDir(built); err != nil || dir != filepath.Join(checkout, "blocks") {
		t.Errorf("a binary built in a checkout: %q, %v; want the checkout's blocks/", dir, err)
	}
	if _, err := m.host.BlocksDir(installed); err == nil || !strings.Contains(err.Error(), "sudo bin/claw install <name>") {
		t.Errorf("no blocks beside the binary and no package: %v; want an error that says where to run it", err)
	}

	m.write(PackagedBinary, "packaged binary")
	if dir, err := m.host.BlocksDir(filepath.Join(m.root, PackagedBinary)); err != nil || dir != filepath.Join(m.root, PackagedBlocks) {
		t.Errorf("the package's binary: %q, %v; want the package's %s", dir, err, PackagedBlocks)
	}
	if dir, err := m.host.BlocksDir(built); err != nil || dir != filepath.Join(checkout, "blocks") {
		t.Errorf("a checkout's binary on a packaged host: %q, %v; want the checkout's blocks/", dir, err)
	}
}

func TestDoctorFailsAPackagedHostWhoseOldUnitStartsTheCheckoutBinary(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	// A checkout's bootstrap wrote /etc/systemd/system/claw.service; the
	// package came later.
	m.write(PackagedBinary, "packaged binary")
	m.write(PackagedUnitDir+"/claw.service", "[Service]\nUser=claw\nExecStart=/usr/bin/claw run\n")

	if text := m.host.Doctor(context.Background()).String(); !strings.Contains(text, "FAIL  service unit: does not start /usr/bin/claw") {
		t.Errorf("the unit that hides the package's was not reported:\n%s", text)
	}
}
