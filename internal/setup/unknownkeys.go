package setup

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// UpdateSuffix marks the owner's copy of a settings file that bootstrap
// --update removed keys from, kept beside the new one.
const UpdateSuffix = ".before-update"

// removeUnknownKeys takes out of the owner's settings file at destination
// every key that the shipped file of the same path does not have. A
// settings file with a key Claw does not know is not used at all, so a key
// a newer version dropped would leave the owner with the whole file
// ignored. Only those keys go: every other key, value and comment stays.
// The owner's file is kept beside it as <name>.before-update. A file that
// is missing, or does not parse, is left alone: doctor says what is wrong
// with it.
func (h *Host) removeUnknownKeys(destination, shown string, shipped []byte) (bool, error) {
	existing, err := os.ReadFile(destination)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var known yaml.Node
	if err := yaml.Unmarshal(shipped, &known); err != nil {
		return false, fmt.Errorf("the shipped %s does not parse: %w", shown, err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(existing, &document); err != nil {
		return false, nil
	}
	if len(document.Content) == 0 {
		return false, nil
	}
	// A shipped file of comments alone is a module with no settings: none
	// of the owner's keys is known.
	knownKeys := &yaml.Node{Kind: yaml.MappingNode}
	if len(known.Content) > 0 {
		knownKeys = known.Content[0]
	}
	removed := dropUnknown(document.Content[0], knownKeys, "")
	if len(removed) == 0 {
		return false, nil
	}
	keepBlankLines(document.Content[0], existing)
	var pruned bytes.Buffer
	encoder := yaml.NewEncoder(&pruned)
	encoder.SetIndent(2)
	if err := encoder.Encode(&document); err != nil {
		return false, fmt.Errorf("writing %s without %s: %w", shown, strings.Join(removed, ", "), err)
	}
	if err := encoder.Close(); err != nil {
		return false, err
	}

	info, err := os.Stat(destination)
	if err != nil {
		return false, err
	}
	mode := info.Mode().Perm()
	uid, gid, err := h.Owner(destination)
	if err != nil {
		return false, err
	}
	if err := h.writeAtomically(destination+UpdateSuffix, existing, mode, 0, 0); err != nil {
		return false, err
	}
	if err := h.writeAtomically(destination, pruned.Bytes(), mode, uid, gid); err != nil {
		return false, err
	}
	fmt.Fprintf(h.Out, "         removed from %s the keys this version no longer knows: %s; yours is %s%s\n",
		shown, strings.Join(removed, ", "), shown, UpdateSuffix)
	return true, nil
}

// dropUnknown removes from the owner's mapping each key the shipped one
// does not have, and goes into the groups both have. It returns the keys
// it removed, dotted. A value of another kind than the shipped one is a
// bad value, not an unknown key, and stays for doctor to name.
func dropUnknown(mine, shipped *yaml.Node, prefix string) []string {
	if mine.Kind != yaml.MappingNode || shipped.Kind != yaml.MappingNode {
		return nil
	}
	known := map[string]*yaml.Node{}
	for i := 0; i+1 < len(shipped.Content); i += 2 {
		known[shipped.Content[i].Value] = shipped.Content[i+1]
	}
	var removed []string
	kept := mine.Content[:0]
	for i := 0; i+1 < len(mine.Content); i += 2 {
		key, value := mine.Content[i], mine.Content[i+1]
		group, ok := known[key.Value]
		if !ok {
			removed = append(removed, prefix+key.Value)
			continue
		}
		removed = append(removed, dropUnknown(value, group, prefix+key.Value+".")...)
		kept = append(kept, key, value)
	}
	mine.Content = kept
	return removed
}

// keepBlankLines marks the blank line above each key in the file, which
// the YAML encoder would drop, as an empty first line of the key's
// comment, so the rewritten file keeps the owner's layout. The first key
// is left as it is: the encoder already puts a blank line after the
// file's own comment.
func keepBlankLines(root *yaml.Node, source []byte) {
	lines := strings.Split(string(source), "\n")
	var walk func(node *yaml.Node)
	walk = func(node *yaml.Node) {
		if node.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i]
			first := key.Line
			if key.HeadComment != "" {
				first -= strings.Count(key.HeadComment, "\n") + 1
			}
			if !(node == root && i == 0) && first >= 2 && first-2 < len(lines) && strings.TrimSpace(lines[first-2]) == "" {
				key.HeadComment = "\n" + key.HeadComment
			}
			walk(node.Content[i+1])
		}
	}
	walk(root)
}

// writeAtomically writes a file beside path and renames it into place, so
// a reader sees the old file or the new one, never half of one.
func (h *Host) writeAtomically(path string, content []byte, mode os.FileMode, uid, gid int) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(content); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Chmod(temporary.Name(), mode); err != nil {
		return err
	}
	if err := h.Chown(temporary.Name(), uid, gid); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}
