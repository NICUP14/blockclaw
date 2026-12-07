package setup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Family is the kind of distribution the host runs, as far as Claw
// cares: its package manager and its packages' names, and whether
// AppArmor is on without a kernel parameter.
type Family string

const (
	// Arch is Arch Linux and those built on it, such as CachyOS. AppArmor
	// needs a kernel parameter there (tools/deploy/host-prep.sh).
	Arch Family = "arch"
	// Debian is Debian 13 and later. AppArmor is on by default there.
	Debian Family = "debian"
)

// osRelease is where a distribution describes itself; the second is read
// when the first is missing (os-release(5)).
var osRelease = []string{"/etc/os-release", "/usr/lib/os-release"}

// minSystemd is the oldest systemd Claw runs on: claw.service takes its
// secrets with ImportCredential=, which came in 254.
const minSystemd = 254

// parseOSRelease reads the KEY=value lines of an os-release file, with
// their quotes taken off.
func parseOSRelease(data []byte) map[string]string {
	fields := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.HasPrefix(key, "#") {
			continue
		}
		if unquoted, err := strconv.Unquote(value); err == nil {
			value = unquoted
		} else {
			value = strings.Trim(value, `'"`)
		}
		fields[key] = value
	}
	return fields
}

// familyOf names the family an os-release describes: by its ID, else by
// the first of its ID_LIKE it knows. "" is a distribution Claw does not
// support.
func familyOf(release map[string]string) Family {
	for _, id := range append([]string{release["ID"]}, strings.Fields(release["ID_LIKE"])...) {
		switch Family(id) {
		case Arch, Debian:
			return Family(id)
		}
	}
	return ""
}

// System reads the host's distribution: its family and the name it gives
// itself.
func (h *Host) System() (Family, string, error) {
	for _, file := range osRelease {
		data, err := os.ReadFile(h.at(file))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", "", err
		}
		release := parseOSRelease(data)
		name := release["PRETTY_NAME"]
		if name == "" {
			name = release["ID"]
		}
		return familyOf(release), name, nil
	}
	return "", "", fmt.Errorf("neither %s says which distribution this is", strings.Join(osRelease, " nor "))
}

// systemdVersion reads the version from the first line of systemctl
// --version, such as "systemd 257 (257.13-1~deb13u1)".
func systemdVersion(output string) (int, error) {
	fields := strings.Fields(output)
	if len(fields) < 2 || fields[0] != "systemd" {
		return 0, fmt.Errorf("systemctl --version printed %q", strings.TrimSpace(output))
	}
	return strconv.Atoi(fields[1])
}

// checkSystem refuses a host Claw cannot run on: a distribution of no
// family it supports, or a systemd older than minSystemd. It changes
// nothing.
func (h *Host) checkSystem(ctx context.Context) (bool, error) {
	family, name, err := h.System()
	if err != nil {
		return false, err
	}
	if family == "" {
		return false, fmt.Errorf("%s is not a distribution BlockClaw supports: Arch-based ones (CachyOS, Arch Linux) and Debian 13 or later (docs/install.md)", name)
	}
	output, err := h.Run(ctx, "systemctl", "--version")
	if err != nil {
		return false, err
	}
	version, err := systemdVersion(string(output))
	if err != nil {
		return false, err
	}
	if version < minSystemd {
		return false, fmt.Errorf("%s has systemd %d; Claw needs %d or later, whose ImportCredential= hands claw.service its secrets (Debian 13 has 257)",
			name, version, minSystemd)
	}
	return false, nil
}

// packages are what a host set up from a checkout needs from the
// distribution, under its family's names. A distribution package declares
// the same as its dependencies (tools/package/nfpm.yaml), so its package
// manager installed them already.
var packages = map[Family][]string{
	Arch: {"incus", "apparmor", "acl", "nftables", "nodejs", "npm", "python", "ca-certificates", "tpm2-tss",
		"qemu-base", "edk2-ovmf", "virtiofsd", "dnsmasq"},
	Debian: {"incus", "apparmor", "apparmor-utils", "acl", "nftables", "nodejs", "npm", "python3", "python3-venv", "ca-certificates",
		"libtss2-esys-3.0.2-0t64", "libtss2-rc0t64", "qemu-system-x86", "ovmf", "virtiofsd", "dnsmasq-base"},
}

// installPackages installs what is missing of packages, with the
// family's package manager. A distribution package's dependencies are
// installed already, whatever the family.
func (h *Host) installPackages(ctx context.Context) (bool, error) {
	if h.Packaged() {
		return false, nil
	}
	family, _, err := h.System()
	if err != nil {
		return false, err
	}
	var missing []string
	for _, name := range packages[family] {
		if !h.packageInstalled(ctx, family, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return false, nil
	}
	switch family {
	case Arch:
		_, err = h.Run(ctx, "pacman", append([]string{"--sync", "--needed", "--noconfirm"}, missing...)...)
	case Debian:
		_, err = h.Run(ctx, "env", slices.Concat([]string{"DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "--yes"}, missing)...)
	default:
		err = errors.New("no package manager known for this distribution")
	}
	return err == nil, err
}

// packageInstalled asks the family's package manager about one package.
func (h *Host) packageInstalled(ctx context.Context, family Family, name string) bool {
	switch family {
	case Arch:
		_, err := h.Run(ctx, "pacman", "--query", name)
		return err == nil
	case Debian:
		status, err := h.Run(ctx, "dpkg-query", "--show", "--showformat=${db:Status-Status}", name)
		return err == nil && strings.TrimSpace(string(status)) == "installed"
	}
	return false
}
