// Package receipt keeps what an installer placed on the host, so that
// what it placed, and nothing else, can be taken away again: by an
// update that no longer ships it, or by an uninstall. Two installers keep
// one: blocks/install, one per block in /var/lib/claw/blocks (through
// `claw receipt`), and bootstrap, for Claw's own files in /etc/claw.
//
// A receipt is a text file, one entry per line, its fields separated by a
// tab:
//
//	<what>  <path, or a secret's name>  [<sha256 of the file as installed>]
//
// Lines that start with # are comments. A receipt counts only when it and
// its folder are root's alone (Trust): /var/lib/claw around them is the
// kernel's user's. Every entry is checked against the places its
// installer writes (Places) before anything is removed. A file the entry
// keeps a checksum of is removed only while it is still what was
// installed: one changed since is the owner's, and stays.
//
// docs/reference.md, Receipts, documents the format and every kind of
// entry for the owner; a change here changes it too.
package receipt

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Entry is one thing an installer placed.
type Entry struct {
	// What kind of thing it is, such as a skill or a file; its installer
	// decides the kinds (Places).
	What string
	// Path is where it is on the host, or a secret's name.
	Path string
	// Sum is the SHA-256 of the file as installed, "" when none is kept.
	Sum string
}

// Places says whether an installer writes an entry of that kind at that
// path. A receipt whose entry it refuses is not used at all.
type Places func(what, path string) bool

// Trust says who root is: the owner of a path, and the user id that
// counts as root. System is the real host; tests stand in for both.
type Trust struct {
	Owner func(path string) (uid int, err error)
	Root  int
}

// System trusts what the real root owns.
func System() Trust { return Trust{Owner: ownerOf, Root: 0} }

func ownerOf(path string) (int, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return -1, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, fmt.Errorf("the owner of %s cannot be read on this system", path)
	}
	return int(stat.Uid), nil
}

// ErrNotTrusted marks a receipt that is not root's alone.
var ErrNotTrusted = errors.New("not root's alone")

// MisplacedError is a receipt's entry its installer never writes: a
// receipt holding one is not used at all.
type MisplacedError struct {
	File  string
	Entry Entry
}

func (e *MisplacedError) Error() string {
	return fmt.Sprintf("%s lists %q, which is not something its installer writes", e.File, e.Entry.What+" "+e.Entry.Path)
}

// Check reports whether a receipt can be trusted: the file and its
// folder are neither links, both are root's, the folder is 700 and no one
// else may write the file. A receipt that does not exist is
// fs.ErrNotExist.
func (t Trust) Check(file string) error {
	for _, path := range []string{filepath.Dir(file), file} {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		uid, err := t.Owner(path)
		switch {
		case err != nil:
			return err
		case info.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("%s is a link: %w", path, ErrNotTrusted)
		case uid != t.Root:
			return fmt.Errorf("%s belongs to user %d: %w", path, uid, ErrNotTrusted)
		case path == file && (!info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0):
			return fmt.Errorf("%s may be written by others: %w", path, ErrNotTrusted)
		case path != file && (!info.IsDir() || info.Mode().Perm() != 0o700):
			return fmt.Errorf("%s is not a folder of mode 700: %w", path, ErrNotTrusted)
		}
	}
	return nil
}

// Parse reads a receipt's entries as they are written, checking nothing:
// for reports that only look, such as the doctor's.
func Parse(data []byte) []Entry {
	var entries []Entry
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		entry := Entry{What: fields[0]}
		if len(fields) > 1 {
			entry.Path = fields[1]
		}
		if len(fields) > 2 {
			entry.Sum = fields[2]
		}
		entries = append(entries, entry)
	}
	return entries
}

// Read returns a receipt's entries once it is trusted and every entry is
// one its installer writes. Nothing of a receipt that fails either is
// used.
func Read(file string, trust Trust, places Places) ([]Entry, error) {
	if err := trust.Check(file); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	entries := Parse(data)
	for _, entry := range entries {
		if !Clean(entry.Path) || !places(entry.What, entry.Path) {
			return nil, &MisplacedError{File: file, Entry: entry}
		}
	}
	return entries, nil
}

// Clean reports whether a path names its place directly: no "." or ".."
// in it, no doubled or trailing slash.
func Clean(path string) bool {
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// Write replaces a receipt with entries, under a comment line: root's
// alone, in a folder of mode 700, never half written.
func Write(file, comment string, entries []Entry) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	if err := os.Chmod(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "# %s\n", comment)
	for _, entry := range entries {
		fields := []string{entry.What, entry.Path}
		if entry.Sum != "" {
			fields = append(fields, entry.Sum)
		}
		b.WriteString(strings.Join(fields, "\t") + "\n")
	}
	temporary := file + ".tmp"
	if err := os.WriteFile(temporary, b.Bytes(), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(temporary, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, file)
}

// Forget deletes a receipt.
func Forget(file string) error {
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Sum is the SHA-256 of a file, as a receipt keeps it.
func Sum(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// Changed reports whether the file at path is no longer the one a
// checksum was kept of: edited, replaced by a link or by something that
// is not a file, or emptied to switch it off.
func Changed(path, sum string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return true
	}
	now, err := Sum(path)
	return err != nil || now != sum
}

// Outcome is what Drop did with one entry.
type Outcome string

const (
	// Gone: it was no longer there.
	Gone Outcome = "gone"
	// Kept: it changed since it was installed, so it is the owner's now.
	Kept Outcome = "kept"
	// Would: a dry run, which would remove it.
	Would Outcome = "would"
	// Removed: it is gone now.
	Removed Outcome = "removed"
	// NotEmpty: a folder that still holds something, kept.
	NotEmpty Outcome = "not-empty"
)

// Drop removes what one entry placed, at path on this host: a file or
// folder the entry keeps no checksum of whole, one it keeps a checksum of
// only while it is unchanged. Folder entries (folder is true) are removed
// only when empty. With dry it removes nothing and says what it would do;
// a folder it would remove once what is in it was removed.
func Drop(path string, entry Entry, folder, dry bool) (Outcome, error) {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Gone, nil
	case err != nil:
		return "", err
	case folder && dry:
		return Would, nil
	case folder:
		if !info.IsDir() {
			return Kept, nil
		}
		names, err := os.ReadDir(path)
		if err != nil {
			return "", err
		}
		if len(names) > 0 {
			return NotEmpty, nil
		}
	case entry.Sum != "" && Changed(path, entry.Sum):
		return Kept, nil
	}
	if dry {
		return Would, nil
	}
	if folder {
		return Removed, os.Remove(path)
	}
	return Removed, os.RemoveAll(path)
}
