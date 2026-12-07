package setup

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"blockclaw/internal/receipt"
)

// Claw's own files in /etc/claw are written down in a receipt
// (internal/receipt), as a block's are: each file bootstrap installed with
// its checksum, and each folder it made. An update removes what this
// version no longer ships, while it is still what bootstrap installed;
// `claw bootstrap --remove` removes all of it. What the receipt does not
// list is never touched: the owner's configuration (ownerEdits), a file
// bootstrap found different and kept, the owner's own skills, jobs and
// abilities, the blocks' files, backups, data and secrets.

// shippedItem is one thing bootstrap ships into /etc/claw.
type shippedItem struct {
	content []byte
	folder  bool
	// owners marks a file the owner edits (ownerEdits): never Claw's to
	// remove.
	owners bool
}

// shippedItems lists what this binary ships into /etc/claw, by its path
// there: the configuration trees (shippedTrees) and the documentation in
// the guide skill's folder.
func (h *Host) shippedItems() (map[string]shippedItem, error) {
	items := map[string]shippedItem{}
	for _, tree := range h.shippedTrees() {
		err := fs.WalkDir(tree.files, tree.shipped, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			relative, err := filepath.Rel(tree.shipped, path)
			if err != nil {
				return err
			}
			target := filepath.Join(tree.target, relative)
			if entry.IsDir() {
				items[target] = shippedItem{folder: true}
				return nil
			}
			content, err := fs.ReadFile(tree.files, path)
			items[target] = shippedItem{content: content, owners: tree.configuration && ownerEdits(relative)}
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	if h.Docs == nil {
		return items, nil
	}
	err := fs.WalkDir(h.Docs, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(h.Layout.EtcSkills(), guide, filepath.FromSlash(path))
		if entry.IsDir() {
			items[target] = shippedItem{folder: true}
			return nil
		}
		content, err := fs.ReadFile(h.Docs, path)
		items[target] = shippedItem{content: content}
		return err
	})
	return items, err
}

// receiptTrust trusts what root owns, as the Host sees owners.
func (h *Host) receiptTrust() receipt.Trust {
	return receipt.Trust{Owner: func(path string) (int, error) {
		uid, _, err := h.Owner(path)
		return uid, err
	}, Root: 0}
}

// readReceipt reads Claw's own receipt; none yet is no entries.
func (h *Host) readReceipt() ([]receipt.Entry, error) {
	file := h.Layout.BootstrapReceipt()
	entries, err := receipt.Read(h.at(file), h.receiptTrust(), receipt.Claws(h.Layout.Etc))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, err
	case errors.Is(err, receipt.ErrNotTrusted):
		return nil, fmt.Errorf("%s or its folder is not root's alone, so it is not trusted: look at it, delete it and run sudo claw bootstrap again", file)
	case err != nil:
		return nil, fmt.Errorf("%v: look at it, delete it and run sudo claw bootstrap again", err)
	}
	return entries, nil
}

// keepReceipt writes down Claw's own files in /etc/claw as they are now:
// each shipped file the owner does not edit that holds what this binary
// ships, and each folder bootstrap made. With --update (or --force) what
// the last receipt listed and this binary no longer ships is removed,
// unless it changed since; without, it stays listed, for the next update.
func (h *Host) keepReceipt(opts BootstrapOptions) (bool, error) {
	old, err := h.readReceipt()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	shipped, err := h.shippedItems()
	if err != nil {
		return false, err
	}
	listed := map[string]bool{}
	for _, entry := range old {
		listed[entry.Path] = true
	}

	var entries []receipt.Entry
	for _, path := range slices.Sorted(maps.Keys(shipped)) {
		item := shipped[path]
		switch {
		case path == h.Layout.Etc:
		case item.folder:
			if h.made[path] || listed[path] {
				entries = append(entries, receipt.Entry{What: receipt.Folder, Path: path})
			}
		case item.owners:
		default:
			if existing, err := os.ReadFile(h.at(path)); err == nil && bytes.Equal(existing, item.content) {
				sum := sha256.Sum256(item.content)
				entries = append(entries, receipt.Entry{What: receipt.File, Path: path, Sum: hex.EncodeToString(sum[:])})
			}
		}
	}

	var gone []receipt.Entry
	for _, entry := range old {
		if _, still := shipped[entry.Path]; !still {
			gone = append(gone, entry)
		}
	}
	changed := false
	if opts.Update || opts.Force {
		for _, entry := range removalOrder(gone) {
			outcome, err := receipt.Drop(h.at(entry.Path), entry, entry.What == receipt.Folder, false)
			if err != nil {
				return changed, err
			}
			switch outcome {
			case receipt.Removed:
				fmt.Fprintf(h.Out, "         removed %s: this version no longer ships it\n", entry.Path)
				changed = true
			case receipt.Kept:
				fmt.Fprintf(h.Out, "         kept %s: this version no longer ships it, but yours differs from what bootstrap installed; to remove it too: sudo rm %s\n", entry.Path, entry.Path)
			case receipt.NotEmpty:
				fmt.Fprintf(h.Out, "         kept %s: this version no longer ships it, but it holds files that are not Claw's\n", entry.Path)
			}
		}
	} else {
		entries = append(entries, gone...)
	}
	return changed, h.writeReceipt(entries)
}

// writeReceipt replaces Claw's own receipt, root's alone.
func (h *Host) writeReceipt(entries []receipt.Entry) error {
	file := h.at(h.Layout.BootstrapReceipt())
	comment := fmt.Sprintf("claw bootstrap, %s: Claw's own files in %s (internal/receipt)", time.Now().Format(time.RFC3339), h.Layout.Etc)
	if err := receipt.Write(file, comment, entries); err != nil {
		return err
	}
	if err := h.Chown(filepath.Dir(file), 0, 0); err != nil {
		return err
	}
	return h.Chown(file, 0, 0)
}

// removalOrder puts files before folders, and a folder before the one
// that holds it, so that a folder is empty by the time it is removed.
func removalOrder(entries []receipt.Entry) []receipt.Entry {
	ordered := slices.Clone(entries)
	slices.SortStableFunc(ordered, func(a, b receipt.Entry) int {
		aFolder, bFolder := a.What == receipt.Folder, b.What == receipt.Folder
		switch {
		case aFolder != bFolder:
			if aFolder {
				return 1
			}
			return -1
		case aFolder:
			return strings.Count(b.Path, "/") - strings.Count(a.Path, "/")
		}
		return 0
	})
	return ordered
}

// RemoveOwnFiles is `claw bootstrap --remove`: it removes Claw's own
// files and folders in /etc/claw as its receipt lists them, each while it
// is still what bootstrap installed, then the receipt. Everything else
// stays: the owner's configuration and edits, their own skills, jobs and
// abilities, the blocks' files, data and secrets. With dry it only says
// what it would do.
func (h *Host) RemoveOwnFiles(dry bool) error {
	file := h.Layout.BootstrapReceipt()
	entries, err := h.readReceipt()
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("there is no receipt of Claw's own files (%s), so there is nothing this can remove by itself: sudo claw bootstrap writes one", file)
	}
	if err != nil {
		return err
	}
	say := func(what, text string) { fmt.Fprintf(h.Out, "%-8s %s\n", what, text) }
	if blocks, _ := filepath.Glob(h.at(filepath.Join(h.Layout.BlockReceipts(), "*.installed"))); len(blocks) > 0 {
		var names []string
		for _, block := range blocks {
			names = append(names, strings.TrimSuffix(filepath.Base(block), ".installed"))
		}
		say("warn", fmt.Sprintf("blocks still installed: %s; their files stay unless you uninstall them first: sudo claw uninstall <name>", strings.Join(names, ", ")))
	}
	for _, entry := range removalOrder(entries) {
		outcome, err := receipt.Drop(h.at(entry.Path), entry, entry.What == receipt.Folder, dry)
		if err != nil {
			return err
		}
		switch outcome {
		case receipt.Gone:
			say("gone", entry.Path+": no longer there")
		case receipt.Kept:
			say("kept", fmt.Sprintf("%s: yours differs from what bootstrap installed; to remove it too: sudo rm %s", entry.Path, entry.Path))
		case receipt.NotEmpty:
			say("kept", entry.Path+": it holds files that are not Claw's")
		case receipt.Would:
			say("would", "remove "+entry.Path)
		case receipt.Removed:
			say("removed", entry.Path)
		}
	}
	if dry {
		fmt.Fprintln(h.Out, "claw bootstrap --remove, dry run: nothing was changed")
		return nil
	}
	if err := receipt.Forget(h.at(file)); err != nil {
		return err
	}
	os.Remove(filepath.Dir(h.at(file))) // its folder, once empty
	say("removed", "receipt "+file)
	fmt.Fprintf(h.Out, "Kept: your configuration in %s (config.yaml, rules.yaml, litellm.yaml, the settings files and the jobs) and whatever else of yours is there, "+
		"%s, %s and the secrets. docs/operations.md, Remove BlockClaw, says how to delete them too.\n", h.Layout.Etc, h.Layout.State, h.Layout.Home)
	return nil
}
