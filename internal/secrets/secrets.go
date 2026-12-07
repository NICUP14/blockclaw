// Package secrets holds the kernel's credentials.
//
// At rest each secret is a systemd-creds file sealed to this machine (its
// TPM and host key, or its host key alone where there is no TPM: Mode) in
// /etc/credstore.encrypted. What is sealed is one small JSON document: the
// value (or a login's user name and password), its targets, an optional
// line about it, and whether it is switched off. systemd decrypts them for
// the service only and places them in a private directory; Load reads
// them into memory once.
//
// A secret is filled in only where one of its targets allows, and only
// through this package: at a service's start (Value, Expand), into a tool
// call's arguments (FillJSON) and into a message to the owner
// (FillForChat). Everything that leaves the kernel passes through a
// Redactor first, so a value never reaches the model, a log or the audit
// trail.
package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Prefix is put in front of every secret's file name, so one glob in the
// service unit (ImportCredential=claw.*) passes all of them and nothing
// else.
const Prefix = "claw."

// validName is the shape of a secret name: it becomes a file name and part
// of a placeholder, so it is kept strictly plain.
var validName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// ValidName reports whether name can be used for a secret.
func ValidName(name string) bool { return validName.MatchString(name) }

// Kind is what a secret holds.
type Kind string

const (
	// KindSecret holds one value, such as an API key or a link.
	KindSecret Kind = "secret"
	// KindLogin holds a user name and a password for one place.
	KindLogin Kind = "login"
)

// Parts of a login, as written in a placeholder: ${secret:name.user}.
const (
	PartUser     = "user"
	PartPassword = "password"
)

// Secret is one sealed secret. Only root changes one; the kernel reads it.
type Secret struct {
	// Name is bound into the sealed file, not stored in it.
	Name string `json:"-"`
	Kind Kind   `json:"kind"`
	// Value is a KindSecret's value.
	Value string `json:"value,omitempty"`
	// User and Password are a KindLogin's.
	User     string `json:"user,omitempty"`
	Password string `json:"password,omitempty"`
	// Targets are the only places the secret is ever filled in.
	Targets []Target `json:"targets"`
	// About says in a few words what it is, for the catalog and the
	// check of each use.
	About string `json:"about,omitempty"`
	// Disabled keeps the secret sealed but never filled in.
	Disabled bool `json:"disabled,omitempty"`
}

// envelopeVersion marks a sealed document as one of ours, so that a bare
// value (which may itself be JSON, such as a service account's key) is
// never taken for one.
const envelopeVersion = 1

// envelope is the sealed form.
type envelope struct {
	Version int `json:"claw_secret"`
	Secret
}

// Encode returns the document that is sealed.
func (s Secret) Encode() ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(envelope{Version: envelopeVersion, Secret: s})
}

// Decode reads a sealed document. ok is false when data is not one: a
// bare value.
func Decode(name string, data []byte) (secret Secret, ok bool) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return Secret{}, false
	}
	var sealed envelope
	if json.Unmarshal(trimmed, &sealed) != nil || sealed.Version != envelopeVersion {
		return Secret{}, false
	}
	sealed.Secret.Name = name
	return sealed.Secret, true
}

// Validate checks that a secret is complete.
func (s Secret) Validate() error {
	if !ValidName(s.Name) {
		return fmt.Errorf("invalid secret name %q: use lower-case letters, digits and underscores, starting with a letter", s.Name)
	}
	switch s.Kind {
	case KindSecret:
		if s.Value == "" {
			return fmt.Errorf("the value of %s is empty", s.Name)
		}
		if s.User != "" || s.Password != "" {
			return fmt.Errorf("%s is a secret, not a login: it has a value only", s.Name)
		}
	case KindLogin:
		if s.User == "" || s.Password == "" {
			return fmt.Errorf("the login %s needs both a user name and a password", s.Name)
		}
		if s.Value != "" {
			return fmt.Errorf("%s is a login: it has a user name and a password, not a value", s.Name)
		}
	default:
		return fmt.Errorf("%s has the unknown kind %q", s.Name, s.Kind)
	}
	if strings.ContainsAny(s.About, "\r\n") {
		return errors.New("about must be one line")
	}
	return nil
}

// Public is the secret without its value: what may be shown.
func (s Secret) Public() Secret {
	s.Value, s.User, s.Password = "", "", ""
	return s
}

// TargetList writes the targets on one line.
func (s Secret) TargetList() string {
	if len(s.Targets) == 0 {
		return "(none)"
	}
	written := make([]string, len(s.Targets))
	for i, target := range s.Targets {
		written[i] = target.String()
	}
	return strings.Join(written, ", ")
}

// Allows reports whether one of the secret's targets covers d.
func (s Secret) Allows(d Destination) bool {
	for _, target := range s.Targets {
		if target.Allows(d) {
			return true
		}
	}
	return false
}

// part returns what a placeholder stands for.
func (s Secret) part(name string) string {
	switch name {
	case PartUser:
		return s.User
	case PartPassword:
		return s.Password
	}
	return s.Value
}

// Store is the set of decrypted secrets, read once at start.
type Store struct {
	secrets map[string]Secret
	// record hears every fill, allowed or refused; see SetRecorder.
	record func(ctx context.Context, use Use)
}

// Load reads every secret from the credentials directory systemd provides.
// An empty dir (the kernel was not started by systemd) gives an empty store.
//
// A file that holds a bare value, as a local run is given, is read as a
// secret whose targets are where uses says it is used (see bare).
func Load(dir string, uses Uses) (*Store, error) {
	store := NewStore()
	if dir == "" {
		return store, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading credentials: %w", err)
	}
	for _, entry := range entries {
		name, ours := strings.CutPrefix(entry.Name(), Prefix)
		if !ours || entry.IsDir() || !ValidName(name) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("reading secret %s: %w", name, err)
		}
		secret, ok := Decode(name, data)
		if !ok {
			secret = bare(name, string(data), uses)
		}
		store.secrets[name] = secret
	}
	return store, nil
}

// NewStore builds a store from secrets already in memory.
func NewStore(list ...Secret) *Store {
	store := &Store{secrets: map[string]Secret{}}
	for _, secret := range list {
		store.secrets[secret.Name] = secret
	}
	return store
}

// SetRecorder sets what hears every fill, allowed or refused: the kernel
// writes each to the audit log. Call it before the store is used.
func (s *Store) SetRecorder(record func(ctx context.Context, use Use)) { s.record = record }

// Record reports one fill, or one refusal, to the recorder.
func (s *Store) Record(ctx context.Context, use Use) {
	if s.record != nil {
		s.record(ctx, use)
	}
}

// Describe returns a secret without its value.
func (s *Store) Describe(name string) (Secret, bool) {
	secret, ok := s.secrets[name]
	return secret.Public(), ok
}

// Listed returns every secret that is switched on, without values, sorted
// by name: what the catalog shows.
func (s *Store) Listed() []Secret {
	var listed []Secret
	for _, secret := range s.secrets {
		if !secret.Disabled {
			listed = append(listed, secret.Public())
		}
	}
	sort.Slice(listed, func(i, j int) bool { return listed[i].Name < listed[j].Name })
	return listed
}

// Names lists the secrets that are loaded, sorted. Names are safe to show;
// values never are.
func (s *Store) Names() []string {
	names := make([]string, 0, len(s.secrets))
	for name := range s.secrets {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Missing returns the names from wanted that are not loaded.
func (s *Store) Missing(wanted []string) []string {
	var missing []string
	for _, name := range wanted {
		if _, ok := s.secrets[name]; !ok {
			missing = append(missing, name)
		}
	}
	return missing
}
