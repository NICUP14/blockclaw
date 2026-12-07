package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"blockclaw/internal/paths"
	"blockclaw/internal/receipt"
)

const receiptUsage = `usage: claw receipt <command>, as root; blocks/install and blocks/uninstall run it:
  claw receipt free <block> <what> <path> [<what> <path>...]
                     fails when another block's receipt lists one of the paths
  claw receipt write <block> <placed>
                     removes what the block's receipt lists and <placed> no longer does, then
                     makes <placed> (one "<what><TAB><path>" per line) its receipt
  claw receipt list <block>
                     the block's receipt, once it is trusted and every entry checked
  claw receipt remove <block> [--dry-run]
                     removes what the receipt lists as the block's, keeping what is yours
  claw receipt forget <block>
                     deletes the receipt`

// receipts runs `claw receipt`: every step of a block's receipt
// (internal/receipt), for the blocks' install and uninstall scripts, which
// do the copying themselves.
type receipts struct {
	layout paths.Layout
	trust  receipt.Trust
	out    io.Writer
	errs   io.Writer
	now    func() time.Time
}

func receiptCommand(layout paths.Layout, args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("receipts are root's; blocks/install and blocks/uninstall run this as root")
	}
	r := receipts{layout: layout, trust: receipt.System(), out: os.Stdout, errs: os.Stderr, now: time.Now}
	return r.run(args)
}

func (r receipts) run(args []string) error {
	if len(args) < 2 || !blockName(args[1]) {
		return usageError(r.errs)
	}
	command, block, rest := args[0], args[1], args[2:]
	switch command {
	case "free":
		if len(rest) == 0 || len(rest)%2 != 0 {
			return usageError(r.errs)
		}
		return r.free(block, rest)
	case "write":
		if len(rest) != 1 {
			return usageError(r.errs)
		}
		return r.write(block, rest[0])
	case "list":
		return r.list(block)
	case "remove":
		flags := flag.NewFlagSet("remove", flag.ContinueOnError)
		dry := flags.Bool("dry-run", false, "say what would be removed, remove nothing")
		if err := flags.Parse(rest); err != nil || flags.NArg() != 0 {
			return usageError(r.errs)
		}
		return r.remove(block, *dry)
	case "forget":
		return r.forget(block)
	}
	return usageError(r.errs)
}

func usageError(errs io.Writer) error {
	fmt.Fprintln(errs, receiptUsage)
	return exitStatus(2)
}

// blockName is a block's name as blocks/install takes it.
func blockName(name string) bool {
	if name == "" || !(name[0] >= 'a' && name[0] <= 'z' || name[0] >= '0' && name[0] <= '9') {
		return false
	}
	return strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-") == ""
}

func (r receipts) file(block string) string {
	return filepath.Join(r.layout.BlockReceipts(), block+".installed")
}

func (r receipts) say(what, text string) { fmt.Fprintf(r.out, "%-8s %s\n", what, text) }

// refuse says why, as the scripts do, and fails with status 1.
func (r receipts) refuse(format string, args ...any) error {
	fmt.Fprintf(r.errs, format+"\n", args...)
	return exitStatus(1)
}

// free fails when another block's receipt lists one of the paths: a
// skill, a job or an ability is one block's, and another is refused
// before anything is installed, rather than taking it over.
func (r receipts) free(block string, pairs []string) error {
	others, _ := filepath.Glob(filepath.Join(r.layout.BlockReceipts(), "*.installed"))
	for _, other := range others {
		owner := strings.TrimSuffix(filepath.Base(other), ".installed")
		if owner == block {
			continue
		}
		data, err := os.ReadFile(other)
		if err != nil {
			return err
		}
		listed := map[string]bool{}
		for _, entry := range receipt.Parse(data) {
			listed[entry.Path] = true
		}
		for i := 0; i < len(pairs); i += 2 {
			what, path := pairs[i], pairs[i+1]
			if listed[path] {
				return r.refuse("Cannot install %s: its %s %s is the block %s's (%s, in %s). Two blocks cannot share one: rename it in one of them, or uninstall %s first: sudo claw uninstall %s",
					block, what, strings.TrimSuffix(filepath.Base(path), ".yaml"), owner, path, other, owner, owner)
			}
		}
	}
	return nil
}

// write takes what blocks/install placed this run: what an earlier run
// placed and this one no longer does is what the block stopped shipping,
// removed unless it is a job or an ability the owner changed since. Then
// the placed list, with the checksums of its jobs and ability, is the
// receipt.
func (r receipts) write(block, placedFile string) error {
	data, err := os.ReadFile(placedFile)
	if err != nil {
		return err
	}
	places := receipt.Blocks(r.layout.Etc)
	placed := receipt.Parse(data)
	listed := map[string]bool{}
	for i, entry := range placed {
		if !receipt.Clean(entry.Path) || !places(entry.What, entry.Path) {
			return r.refuse("Cannot install %s: %q is not something blocks/install writes", block, entry.What+" "+entry.Path)
		}
		if receipt.Summed(entry.What) {
			if placed[i].Sum, err = receipt.Sum(entry.Path); err != nil {
				return err
			}
		}
		listed[entry.Path] = true
	}

	file := r.file(block)
	old, err := receipt.Read(file, r.trust, places)
	var misplaced *receipt.MisplacedError
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case errors.Is(err, receipt.ErrNotTrusted):
		return r.refuse("Cannot install %s: %s or its folder is not root's alone, so it is not trusted; look at it, delete it and run this again", block, file)
	case errors.As(err, &misplaced):
		return r.refuse("Cannot install %s: %s lists %q, which is not something blocks/install writes; look at it, delete it and run this again", block, file, misplaced.Entry.What+" "+misplaced.Entry.Path)
	case err != nil:
		return r.refuse("Cannot install %s: %v", block, err)
	}
	for _, entry := range old {
		if receipt.Owners(entry.What) || listed[entry.Path] {
			continue
		}
		if err := r.drop(entry, false); err != nil {
			return err
		}
	}
	if err := receipt.Write(file, fmt.Sprintf("blocks/install %s, %s: what it placed (internal/receipt)", block, r.now().Format(time.RFC3339)), placed); err != nil {
		return err
	}
	r.say("ok", "receipt "+file)
	return nil
}

// read returns a block's receipt for blocks/uninstall, or says why it
// cannot.
func (r receipts) read(block string) ([]receipt.Entry, error) {
	file := r.file(block)
	entries, err := receipt.Read(file, r.trust, receipt.Blocks(r.layout.Etc))
	var misplaced *receipt.MisplacedError
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, r.refuse("There is no receipt for %s (%s), so there is nothing this can remove by itself. blocks/install writes one: run sudo claw install %s once, then this again.", block, file, block)
	case errors.Is(err, receipt.ErrNotTrusted):
		return nil, r.refuse("Cannot uninstall %s: %s or its folder is not root's alone, so it is not trusted. Look at it; to write a new one, delete it and run sudo claw install %s.", block, file, block)
	case errors.As(err, &misplaced):
		return nil, r.refuse("Cannot uninstall %s: %s lists %q, which is not something blocks/install writes; nothing was removed", block, file, misplaced.Entry.What+" "+misplaced.Entry.Path)
	case err != nil:
		return nil, r.refuse("Cannot uninstall %s: %v", block, err)
	}
	return entries, nil
}

// list prints a block's receipt, every entry checked.
func (r receipts) list(block string) error {
	entries, err := r.read(block)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(r.out)
	for _, entry := range entries {
		fmt.Fprintf(w, "%s\t%s\t%s\n", entry.What, entry.Path, entry.Sum)
	}
	return w.Flush()
}

// remove takes away what the receipt lists as the block's, the last
// placed first, and says what it keeps: what is the owner's. Its secrets
// are left to blocks/uninstall.
func (r receipts) remove(block string, dry bool) error {
	entries, err := r.read(block)
	if err != nil {
		return err
	}
	for _, entry := range slices.Backward(entries) {
		switch {
		case entry.What == receipt.Secret:
		case receipt.Owners(entry.What):
			r.say("kept", fmt.Sprintf("%s %s: yours, which differed from the block's at its install; to remove it too: sudo rm %s",
				strings.TrimPrefix(entry.What, "kept-"), entry.Path, entry.Path))
		default:
			if err := r.drop(entry, dry); err != nil {
				return err
			}
		}
	}
	return nil
}

// drop removes one of the block's own entries and says how it went.
func (r receipts) drop(entry receipt.Entry, dry bool) error {
	outcome, err := receipt.Drop(entry.Path, entry, false, dry)
	if err != nil {
		return err
	}
	switch outcome {
	case receipt.Gone:
		r.say("gone", entry.What+" "+entry.Path+": no longer there")
	case receipt.Kept:
		r.say("kept", fmt.Sprintf("%s %s: yours differs from what blocks/install put there; to remove it too: sudo rm %s", entry.What, entry.Path, entry.Path))
	case receipt.Would:
		r.say("would", "remove "+entry.What+" "+entry.Path)
	case receipt.Removed:
		r.say("removed", entry.What+" "+entry.Path)
	}
	return nil
}

// forget deletes the block's receipt, once its uninstall is done.
func (r receipts) forget(block string) error {
	file := r.file(block)
	if err := receipt.Forget(file); err != nil {
		return err
	}
	r.say("removed", "receipt "+file)
	return nil
}
