package secrets

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode"

	"golang.org/x/sys/unix"
	"gopkg.in/yaml.v3"
)

// A setup request asks the owner to set a secret: a single value or a
// login. It names the secret, the target its use needs and what it is
// for, and for a login, optionally, its user name. A value or a password
// is never in one: the owner types it on the host (`sudo claw secret
// setup`), and typing it is the owner's yes.
//
// Requests are files in one folder, one per secret name, written by
// FileRequest and read by Requests. Who asked is not written in them: it is
// the file's owner, root (a block's installer, or the owner) or the
// kernel's user (Claw), so a request cannot pass itself off as another's.

// Request is one setup request.
type Request struct {
	Name string `json:"name"`
	Kind Kind   `json:"kind"`
	// Targets are where the secret may be filled in once it is set.
	Targets []Target `json:"targets"`
	// Description says what it is for; it may be empty. Setting the
	// secret makes it the secret's line about it.
	Description string `json:"description,omitempty"`
	// User is a login's user name, offered to the owner to keep or
	// change; it may be empty.
	User string `json:"user,omitempty"`
}

// Validate checks that a request is complete.
func (r Request) Validate() error {
	if !ValidName(r.Name) {
		return fmt.Errorf("invalid secret name %q: use lower-case letters, digits and underscores, starting with a letter", r.Name)
	}
	if r.Kind != KindSecret && r.Kind != KindLogin {
		return fmt.Errorf("%s has the unknown kind %q", r.Name, r.Kind)
	}
	if len(r.Targets) == 0 {
		return fmt.Errorf("the request for %s names no target: say where the secret may go", r.Name)
	}
	if r.User != "" && r.Kind != KindLogin {
		return fmt.Errorf("%s is a single value, not a login: it has no user name", r.Name)
	}
	// What a request says is shown on root's terminal by setup: a
	// control character in it could move the cursor and redraw who asked
	// or where the secret goes, so only printable text is taken.
	texts := []string{r.Description, r.User}
	for _, target := range r.Targets {
		texts = append(texts, target.String())
	}
	for _, text := range texts {
		if strings.IndexFunc(text, func(c rune) bool { return !unicode.IsPrint(c) }) >= 0 {
			return fmt.Errorf("the request for %s holds a line break or a control character: its description, user name and targets must be plain text on one line", r.Name)
		}
	}
	return nil
}

// ErrRequested is returned when a request for the secret is already
// waiting and the caller may not replace it.
var ErrRequested = errors.New("a request for it is already waiting for the owner")

// openFolder opens the requests folder itself, never a link put in its
// place: root files, reads and removes requests in it, and the folder,
// in the kernel's /var/lib/claw, is the kernel's user's, who could swap it
// for a link to a folder of root's. Everything is then done relative to
// the open folder, so neither it nor a file in it can lead elsewhere.
func openFolder(dir string) (*os.File, error) {
	folder, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s is not a folder of its own (%w): look at it, and run: sudo claw bootstrap", dir, err)
	}
	return folder, err
}

// FileRequest writes a request into dir, as one file named after the
// secret. With replace it takes the place of a request of the same name,
// as an installer filing its block's requests again does; without it, an
// existing one is kept and the error is ErrRequested, so Claw can add
// requests but never change or remove one.
func FileRequest(dir string, request Request, replace bool) error {
	if err := request.Validate(); err != nil {
		return err
	}
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	folder, err := openFolder(dir)
	if err != nil {
		return fmt.Errorf("filing the request for %s: %w", request.Name, err)
	}
	defer folder.Close()
	fd := int(folder.Fd())

	var random [6]byte
	rand.Read(random[:])
	temporary := "." + request.Name + "." + hex.EncodeToString(random[:]) + ".tmp"
	written, err := unix.Openat(fd, temporary, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("filing the request for %s: %w", request.Name, err)
	}
	file := os.NewFile(uintptr(written), temporary)
	_, err = file.Write(append(data, '\n'))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	defer unix.Unlinkat(fd, temporary, 0) // gone already once renamed
	if err != nil {
		return fmt.Errorf("filing the request for %s: %w", request.Name, err)
	}
	if replace {
		err = unix.Renameat(fd, temporary, fd, request.Name)
	} else {
		// A rename that refuses a name that is taken: the request appears
		// whole or not at all, and one already there is kept. (A hard link
		// would do the same, but the kernel's AppArmor profile gives it no
		// right to make links.)
		err = unix.Renameat2(fd, temporary, fd, request.Name, unix.RENAME_NOREPLACE)
		if errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("%s: %w", request.Name, ErrRequested)
		}
	}
	if err != nil {
		return fmt.Errorf("filing the request for %s: %w", request.Name, err)
	}
	return nil
}

// CheckRequestFolder tries, in dir, the rename FileRequest depends on: one
// that refuses to replace a file (RENAME_NOREPLACE), so Claw can add a
// request but never replace one. Some filesystems cannot do it; on those
// it fails with what to do. It leaves nothing behind.
func CheckRequestFolder(dir string) error {
	folder, err := openFolder(dir)
	if err != nil {
		return err
	}
	defer folder.Close()
	fd := int(folder.Fd())
	var random [6]byte
	rand.Read(random[:])
	probe := ".probe." + hex.EncodeToString(random[:])
	written, err := unix.Openat(fd, probe+".tmp", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("trying a request in %s: %w", dir, err)
	}
	unix.Close(written)
	defer unix.Unlinkat(fd, probe+".tmp", 0)
	err = unix.Renameat2(fd, probe+".tmp", fd, probe, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		return fmt.Errorf("the filesystem of %s cannot rename a file without replacing one (RENAME_NOREPLACE), "+
			"which secret requests need so that Claw can never replace one; put /var/lib/claw on ext4, btrfs or xfs", dir)
	}
	if err != nil {
		return fmt.Errorf("trying a request in %s: %w", dir, err)
	}
	return unix.Unlinkat(fd, probe, 0)
}

// Pending is a request as found in the folder, with the account that
// filed it.
type Pending struct {
	Request
	// Owner is the user id the file belongs to: who asked.
	Owner uint32
}

// Requests reads every request in dir, sorted by name. A file that is not
// a plain request of its own name (a link, a file linked elsewhere too,
// one that does not parse) is not one: it is reported in problems and
// otherwise left alone. A missing folder holds no requests.
func Requests(dir string) (pending []Pending, problems []error) {
	folder, err := openFolder(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, []error{fmt.Errorf("reading the requests: %w", err)}
	}
	defer folder.Close()
	entries, err := folder.ReadDir(-1)
	if err != nil {
		return nil, []error{fmt.Errorf("reading the requests in %s: %w", dir, err)}
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue // one being written
		}
		request, err := readRequest(folder, name)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", filepath.Join(dir, name), err))
			continue
		}
		pending = append(pending, request)
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].Name < pending[j].Name })
	return pending, problems
}

// readRequest reads one request file of the open folder, never through a
// link.
func readRequest(folder *os.File, name string) (Pending, error) {
	opened, err := unix.Openat(int(folder.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return Pending{}, err
	}
	file := os.NewFile(uintptr(opened), name)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Pending{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || stat.Nlink != 1 {
		return Pending{}, errors.New("not a plain file of its own")
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return Pending{}, err
	}
	var request Request
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return Pending{}, errors.New("not a request that can be read")
	}
	if request.Name != name {
		return Pending{}, fmt.Errorf("it holds a request for %q, not for its own name", request.Name)
	}
	if err := request.Validate(); err != nil {
		return Pending{}, err
	}
	return Pending{Request: request, Owner: stat.Uid}, nil
}

// RemoveRequest deletes the request for a secret. A missing one, or a
// missing folder, is fine.
func RemoveRequest(dir, name string) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid secret name %q", name)
	}
	folder, err := openFolder(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer folder.Close()
	err = unix.Unlinkat(int(folder.Fd()), name, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}

// RequestFile is one entry of a block's secrets.yaml: a secret the block
// asks the owner to set, which its installer files as a request.
type RequestFile struct {
	Name   string `yaml:"name"`
	Target string `yaml:"target"`
	About  string `yaml:"about"`
	Login  bool   `yaml:"login"`
	User   string `yaml:"user"`
}

// ParseRequestFile reads a block's secrets.yaml: a list of the secrets it
// asks for, each with its one target, written as `claw secret help` writes
// targets. Every entry is checked as a request is.
func ParseRequestFile(data []byte) ([]Request, error) {
	var entries []RequestFile
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&entries); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("it is not a list of name, target, about, login and user: %w", err)
	}
	seen := map[string]bool{}
	var requests []Request
	for _, entry := range entries {
		request := Request{Name: entry.Name, Kind: KindSecret, Description: entry.About, User: entry.User}
		if entry.Login {
			request.Kind = KindLogin
		}
		if seen[entry.Name] {
			return nil, fmt.Errorf("%s is listed twice", entry.Name)
		}
		seen[entry.Name] = true
		target, err := ParseTarget(entry.Target)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name, err)
		}
		request.Targets = []Target{target}
		if err := request.Validate(); err != nil {
			return nil, err
		}
		requests = append(requests, request)
	}
	return requests, nil
}
