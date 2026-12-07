package secrets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// CredStore is where sealed secrets live. systemd looks here on its own.
const CredStore = "/etc/credstore.encrypted"

// tpmDevice is the kernel's TPM resource manager, present when a TPM 2.0
// chip is enabled in the firmware.
const tpmDevice = "/dev/tpmrm0"

// Sealer encrypts secrets with systemd-creds, to this machine: to its
// TPM and its host key where systemd can use a TPM, to the host key alone
// where it cannot (Mode). As root, it reads them back to change their
// targets or check them.
type Sealer struct {
	// Dir is the credential store directory.
	Dir string
	// TPMDevice is the device whose presence shows a TPM chip, used or
	// not: Mode says whether systemd can seal to it.
	TPMDevice string
	// Run executes a command with the given standard input and returns
	// its standard output. It exists so tests can stand in for
	// systemd-creds.
	Run func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
}

// NewSealer returns a sealer for the real credential store.
func NewSealer() *Sealer {
	return &Sealer{Dir: CredStore, TPMDevice: tpmDevice, Run: runCommand}
}

// runCommand keeps standard output apart from standard error: what
// systemd-creds decrypts comes on standard output alone.
func runCommand(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// HasTPM reports whether a TPM 2.0 chip is there. Whether systemd can
// seal to it is Mode's question.
func (s *Sealer) HasTPM() bool {
	_, err := os.Stat(s.TPMDevice)
	return err == nil
}

// Mode is what a secret is sealed to on this machine.
type Mode string

const (
	// ModeTPM seals to the TPM 2.0 and the host key together: the sealed
	// file opens only on this machine, with this chip.
	ModeTPM Mode = "tpm"
	// ModeHostKey seals to the host key alone,
	// /var/lib/systemd/credential.secret: root on this machine, or anyone
	// with a copy of its disk, can open the sealed file.
	ModeHostKey Mode = "host-key"
)

// Mode reports what Seal seals to here. Seal leaves the choice to
// systemd-creds (--with-key=auto), which uses the TPM where systemd
// reports full TPM 2.0 support (firmware, driver, its libraries) and the
// host key alone elsewhere; has-tpm2 answers that same question, so the
// two agree. Secrets sealed before keep what they were sealed to: reading
// one needs nothing but this machine.
func (s *Sealer) Mode(ctx context.Context) (Mode, error) {
	_, err := s.Run(ctx, nil, "systemd-creds", "has-tpm2")
	var exit *exec.ExitError
	switch {
	case err == nil:
		return ModeTPM, nil
	case errors.As(err, &exit):
		// "no" or "partial": systemd will not seal to a TPM here.
		return ModeHostKey, nil
	}
	return "", err
}

// Path returns the file a secret is sealed into.
func (s *Sealer) Path(name string) string { return filepath.Join(s.Dir, Prefix+name) }

// Seal encrypts a secret, its value and its targets as one document, to
// what Mode reports: the TPM and the host key, or, on a machine without a
// TPM systemd can use (a VPS, say), the host key alone, which root on the
// machine can open. docs/security.md says what each protects against.
func (s *Sealer) Seal(ctx context.Context, secret Secret) error {
	document, err := secret.Encode()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	// The name is bound into the ciphertext, so a sealed file cannot be
	// renamed to stand in for a different secret. The document goes in on
	// standard input, never on the command line.
	_, err = s.Run(ctx, document, "systemd-creds", "encrypt",
		"--with-key=auto", "--name="+Prefix+secret.Name, "-", s.Path(secret.Name))
	return err
}

// Read decrypts a sealed secret.
func (s *Sealer) Read(ctx context.Context, name string) (Secret, error) {
	if !ValidName(name) {
		return Secret{}, fmt.Errorf("invalid secret name %q", name)
	}
	// A plain look first, so that an account without the right to read
	// the store hears that, rather than systemd-creds' own complaint.
	if _, err := os.Stat(s.Path(name)); err != nil {
		return Secret{}, err
	}
	data, err := s.Run(ctx, nil, "systemd-creds", "decrypt", "--name="+Prefix+name, s.Path(name), "-")
	if err != nil {
		return Secret{}, err
	}
	secret, ok := Decode(name, data)
	if !ok {
		return Secret{}, fmt.Errorf("%s is sealed as a bare value, without kind or targets; set it again with: sudo claw secret set %s --target <where it may go>", name, name)
	}
	return secret, nil
}

// Remove deletes a sealed secret. Removing one that does not exist is fine.
func (s *Sealer) Remove(name string) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid secret name %q", name)
	}
	err := os.Remove(s.Path(name))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// Sealed lists the names of the secrets present in the credential store.
func (s *Sealer) Sealed() ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if name, ours := strings.CutPrefix(entry.Name(), Prefix); ours && ValidName(name) {
			names = append(names, name)
		}
	}
	return names, nil
}
