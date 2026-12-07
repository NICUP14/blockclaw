package setup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheFamilyComesFromIDThenIDLike(t *testing.T) {
	for release, want := range map[string]Family{
		"ID=arch\n": Arch,
		"NAME=\"CachyOS Linux\"\nID=cachyos\nID_LIKE=arch\n":  Arch,
		"ID=endeavouros\nID_LIKE=\"arch\"\n":                  Arch,
		"ID=debian\nVERSION_ID=\"13\"\n":                      Debian,
		"ID=raspbian\nID_LIKE=debian\n":                       Debian,
		"ID=fedora\nID_LIKE=\"rhel centos fedora\"\n":         "",
		"ID=opensuse-tumbleweed\nID_LIKE=\"opensuse suse\"\n": "",
		"# a comment\nID='arch'\n":                            Arch,
	} {
		if got := familyOf(parseOSRelease([]byte(release))); got != want {
			t.Errorf("%q: family %q, want %q", release, got, want)
		}
	}
}

// A distribution of no family BlockClaw supports, or a systemd without
// ImportCredential=, is refused before anything on the host is changed,
// with the reason.
func TestBootstrapRefusesAHostItCannotRunOnBeforeChangingAnything(t *testing.T) {
	for _, tt := range []struct {
		name    string
		prepare func(m *machine)
		want    string
	}{
		{"Fedora", func(m *machine) {
			m.write("/etc/os-release", "PRETTY_NAME=\"Fedora Linux 43\"\nID=fedora\n")
		}, "Fedora Linux 43 is not a distribution BlockClaw supports: Arch-based ones (CachyOS, Arch Linux) and Debian 13 or later"},
		{"Debian 12", func(m *machine) {
			m.write("/etc/os-release", "PRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\nID=debian\n")
			m.systemd = 252
		}, "Debian GNU/Linux 12 (bookworm) has systemd 252; Claw needs 254 or later"},
		{"no os-release", func(m *machine) {
			os.Remove(filepath.Join(m.root, "/etc/os-release"))
		}, "says which distribution this is"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newMachine(t)
			tt.prepare(m)
			err := m.bootstrap(t, BootstrapOptions{})
			if err == nil || !strings.Contains(m.out.String(), "FAIL     system: ") || !strings.Contains(m.out.String(), tt.want) {
				t.Errorf("err = %v\n%s", err, m.out)
			}
			if changing := m.changing(); len(changing) != 0 {
				t.Errorf("a refused host was changed: %v", changing)
			}
			if m.userExists {
				t.Error("the user was created on a refused host")
			}
		})
	}
}

// os-release may live in /usr/lib alone.
func TestTheSystemIsReadFromUsrLibWhenEtcHasNone(t *testing.T) {
	m := newMachine(t)
	os.Remove(filepath.Join(m.root, "/etc/os-release"))
	m.write("/usr/lib/os-release", "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\n")
	family, name, err := m.host.System()
	if err != nil || family != Debian || name != "Debian GNU/Linux 13 (trixie)" {
		t.Errorf("System = %q, %q, %v", family, name, err)
	}
}

// From a checkout, each family's package manager installs what is
// missing, under that family's names.
func TestBootstrapFromACheckoutInstallsPackagesWithTheFamilysManager(t *testing.T) {
	t.Run("Arch", func(t *testing.T) {
		m := newMachine(t)
		if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
			t.Fatalf("%v\n%s", err, m.out)
		}
		ran := strings.Join(m.commands, "\n")
		if !strings.Contains(ran, "pacman --sync --needed --noconfirm incus apparmor") || strings.Contains(ran, "apt-get") {
			t.Errorf("commands:\n%s", ran)
		}
	})
	t.Run("Debian", func(t *testing.T) {
		m := newMachine(t)
		m.write("/etc/os-release", "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\nVERSION_ID=\"13\"\n")
		m.installed["incus"] = true
		if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
			t.Fatalf("%v\n%s", err, m.out)
		}
		ran := strings.Join(m.commands, "\n")
		if !strings.Contains(ran, "env DEBIAN_FRONTEND=noninteractive apt-get install --yes apparmor apparmor-utils acl nftables") ||
			strings.Contains(ran, "pacman") || strings.Contains(ran, "install --yes incus") {
			t.Errorf("commands:\n%s", ran)
		}
		if err := m.bootstrap(t, BootstrapOptions{}); err != nil || strings.Contains(strings.Join(m.commands, "\n"), "apt-get") {
			t.Errorf("a second run installed again: %v\n%v", err, m.commands)
		}
	})
}

// A host set up from a checkout, on which the package is installed: the
// next bootstrap removes the checkout's binary and the units it wrote,
// which would hide the package's, enables the package's, and leaves the
// owner's files, a unit of the owner's own among them, and the data.
func TestBootstrapOnAPackagedHostRemovesTheCheckoutsBinaryAndUnits(t *testing.T) {
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatalf("the checkout's bootstrap: %v\n%s", err, m.out)
	}
	if m.read(t, BinaryPath) == "" || !strings.HasPrefix(m.read(t, UnitDir+"/claw.service"), "# /etc/systemd/system/claw.service\n") {
		t.Fatal("the checkout's bootstrap did not install the binary and units as tools/deploy ships them")
	}
	// The owner's own unit for the gateway, and their edits and data.
	m.write(UnitDir+"/claw-litellm.service", "[Service]\nExecStart=/opt/mine\n")
	m.write("/etc/claw/config.yaml", m.read(t, "/etc/claw/config.yaml")+"# mine\n")
	m.write("/var/lib/claw/db/core.db", "data")

	// The package arrives.
	m.write(PackagedBinary, "packaged binary")
	for _, name := range units {
		m.write(PackagedUnitDir+"/"+name, "# "+PackagedUnitDir+"/"+name+"\n[Service]\nUser=claw\nExecStart=/usr/bin/claw run\n")
	}
	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err != nil {
		t.Fatalf("bootstrap on the packaged host: %v\n%s", err, m.out)
	}
	out := m.out.String()
	for _, gone := range []string{BinaryPath, UnitDir + "/claw.service", UnitDir + "/claw-offline-net.service"} {
		if _, err := os.Stat(filepath.Join(m.root, gone)); err == nil {
			t.Errorf("%s is still there", gone)
		}
		if !strings.Contains(out, "removed "+gone) {
			t.Errorf("bootstrap did not say it removed %s:\n%s", gone, out)
		}
	}
	if m.read(t, UnitDir+"/claw-litellm.service") != "[Service]\nExecStart=/opt/mine\n" || !strings.Contains(out, "kept "+UnitDir+"/claw-litellm.service") {
		t.Errorf("the owner's own unit was not kept, or not named:\n%s", out)
	}
	if !strings.HasSuffix(m.read(t, "/etc/claw/config.yaml"), "# mine\n") || m.read(t, "/var/lib/claw/db/core.db") != "data" ||
		m.read(t, "/etc/apparmor.d/claw") == "" || m.read(t, GatewayCredentialsFile) == "" {
		t.Error("the owner's configuration, the data, a profile or the gateway's credentials went")
	}
	ran := strings.Join(m.commands, "\n")
	disable, reload, enable := strings.Index(ran, "systemctl --quiet disable claw.service"), strings.Index(ran, "systemctl daemon-reload"), strings.Index(ran, "systemctl --quiet enable claw.service")
	if disable < 0 || reload < disable || enable < reload {
		t.Errorf("want the old unit disabled, systemd reloaded, then the package's enabled:\n%s", ran)
	}
	if !m.enabledUnits["claw.service"] || !m.enabledUnits["claw-offline-net.service"] {
		t.Errorf("the package's units are not enabled: %v", m.enabledUnits)
	}
	if text := m.host.Doctor(context.Background()).String(); !strings.Contains(text, "ok    service unit: runs /usr/bin/claw as claw") {
		t.Errorf("doctor after the move:\n%s", text)
	}

	if err := m.bootstrap(t, BootstrapOptions{Update: true}); err != nil {
		t.Fatal(err)
	}
	if out := m.out.String(); strings.Contains(out, "removed") || strings.Contains(out, "changed  binary") || strings.Contains(out, "changed  service units") {
		t.Errorf("a second run removed or changed something again:\n%s", out)
	}
}
