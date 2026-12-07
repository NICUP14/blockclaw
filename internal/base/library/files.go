package library

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"blockclaw/internal/base/internal/atomicfile"
	"blockclaw/internal/base/internal/toolcall"
	"blockclaw/internal/contract"
	"blockclaw/internal/paths"
)

// incoming is a workspace file on its way into the library.
type incoming struct {
	// name is the file's name in the library directory.
	name string
	file *os.File
	info fs.FileInfo
}

func (l *Library) toolAdd(raw json.RawMessage) (contract.Result, error) {
	var args struct {
		Path     string `json:"path"`
		Markdown string `json:"markdown"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return toolcall.Result("", err)
	}
	root, err := l.openDir()
	if err != nil {
		return contract.Result{}, err
	}
	defer root.Close()

	arriving, err := l.gather(root, args.Path, args.Markdown)
	defer closeAll(arriving)
	if err != nil {
		return toolcall.Result("", err)
	}
	name := arriving[0].name
	recorded, err := l.recorded()
	if err != nil {
		return contract.Result{}, err
	}
	before, existed := recorded[name]
	if err := storeAll(root, arriving); err != nil {
		return toolcall.Result("", err)
	}

	entry := record{added: l.now().Unix()}
	if existed {
		entry.added = before.added
	}
	if err := l.put(root, name, entry); err != nil {
		return contract.Result{}, err
	}
	doc, err := l.knownDocument(name)
	if err != nil {
		return toolcall.Result("", err)
	}
	result := contract.TextResult(fmt.Sprintf("Added %s: %s, %d characters. Find a section with search or outline; section ids are \"%s#N\".",
		doc.Name, plural(doc.Sections, "section"), doc.Chars, doc.Name))
	if !existed {
		result.Reverse = []contract.Call{call("remove", map[string]any{"document": doc.Name})}
	}
	return result, nil
}

// call writes down a call to one of the library's own tools.
func call(tool string, args map[string]any) contract.Call {
	encoded, _ := json.Marshal(args)
	return contract.Call{Tool: Name + "." + tool, Args: encoded}
}

// gather opens and checks the files an add brings into the library: the
// original first and, unless that is its own markdown, its rendering. The
// files it returns are open, also when it fails, and are the caller's to
// close.
func (l *Library) gather(root *os.Root, path, markdownPath string) ([]incoming, error) {
	original, err := l.openWorkspaceFile(path)
	if err != nil {
		return nil, err
	}
	original.name = filepath.Base(filepath.Clean(path))
	arriving := []incoming{original}
	if err := checkDocumentName(root, original.name); err != nil {
		return arriving, err
	}

	switch {
	case isText(original.name):
		return arriving, l.checkOwnMarkdown(original, markdownPath)
	case markdownPath != "":
		rendering, err := l.openWorkspaceFile(markdownPath)
		if err != nil {
			return arriving, err
		}
		rendering.name = original.name + sidecarExt
		return append(arriving, rendering), checkMarkdown(rendering, l.limits().mostBytes())
	case !isRegularFile(root, original.name+sidecarExt):
		return arriving, toolcall.Problemf("%s is not a text file, so its markdown rendering is needed: convert it with the installed conversion tools and pass that file as markdown", original.name)
	}
	// The original alone, with its rendering already in the library.
	return arriving, nil
}

func closeAll(files []incoming) {
	for _, in := range files {
		in.file.Close()
	}
}

// storeAll copies into the library the files it does not hold yet. Every name is checked before any file is
// copied, so a refused add leaves nothing behind.
func storeAll(root *os.Root, arriving []incoming) error {
	var missing []incoming
	for _, in := range arriving {
		stored, err := alreadyStored(root, in)
		if err != nil {
			return err
		}
		if !stored {
			missing = append(missing, in)
		}
	}
	for _, in := range missing {
		if err := atomicfile.Copy(root, in.name, in.file, filePerm); err != nil {
			return err
		}
	}
	return nil
}

// openWorkspaceFile opens a file the model named, for reading.
//
// paths.InFolder settles whether the path is allowed. The file is then
// opened through a root on the workspace rather than by its path, so that a
// link swapped in between the check and the open still cannot lead outside.
func (l *Library) openWorkspaceFile(path string) (incoming, error) {
	resolved, err := paths.InFolder(l.workspace, path)
	if err != nil {
		return incoming{}, toolcall.Problemf("%v", err)
	}
	home, err := paths.InFolder(l.workspace, l.workspace)
	if err != nil {
		return incoming{}, err
	}
	relative, err := filepath.Rel(home, resolved)
	if err != nil {
		return incoming{}, err
	}
	workspace, err := os.OpenRoot(home)
	if err != nil {
		return incoming{}, toolcall.Problemf("there is no file %s", path)
	}
	defer workspace.Close()

	file, err := workspace.Open(relative)
	if errors.Is(err, fs.ErrNotExist) {
		return incoming{}, toolcall.Problemf("there is no file %s", path)
	}
	if err != nil {
		return incoming{}, toolcall.Problemf("cannot open %s: %v", path, err)
	}
	info, err := file.Stat()
	if err == nil && info.IsDir() {
		err = toolcall.Problemf("%s is a directory: add documents one file at a time", path)
	} else if err == nil && !info.Mode().IsRegular() {
		err = toolcall.Problemf("%s is not a regular file", path)
	}
	if err != nil {
		file.Close()
		return incoming{}, err
	}
	return incoming{file: file, info: info}, nil
}

// checkDocumentName refuses names the library's file convention cannot hold.
func checkDocumentName(root *os.Root, name string) error {
	if strings.HasPrefix(name, ".") {
		return toolcall.Problemf("%s is a hidden file, which the library does not list: rename it first", name)
	}
	// "<name>.md" next to "<name>" is its markdown by convention. Two
	// unrelated documents must not end up in that relation by accident.
	if owner, ok := strings.CutSuffix(name, sidecarExt); ok && isRegularFile(root, owner) {
		return toolcall.Problemf("the library holds a document %s, and a file named %s is taken for its markdown rendering: rename yours", owner, name)
	}
	if rendering := name + sidecarExt; !isRegularFile(root, name) && isRegularFile(root, rendering) {
		return toolcall.Problemf("the library holds a document %s, which would be taken for the markdown rendering of %s: rename yours", rendering, name)
	}
	return nil
}

// checkOwnMarkdown validates a text document, which is its own markdown.
// Naming a different file as its markdown is a mistake worth pointing out
// rather than ignoring.
func (l *Library) checkOwnMarkdown(original incoming, markdownPath string) error {
	if markdownPath != "" {
		rendering, err := l.openWorkspaceFile(markdownPath)
		if err != nil {
			return err
		}
		defer rendering.file.Close()
		if !os.SameFile(original.info, rendering.info) {
			return toolcall.Problemf("%s is a text file and serves as its own markdown: leave markdown out", original.name)
		}
	}
	return checkMarkdown(original, l.limits().mostBytes())
}

// checkMarkdown makes sure a file can be indexed: a PDF passed as its own
// "markdown" must be refused, not turned into thousands of garbage sections.
func checkMarkdown(in incoming, most int64) error {
	if in.info.Size() > most {
		return toolcall.Problemf("%s is %d MB of text, more than the %d MB the library indexes as one document: split it", in.name, in.info.Size()>>20, most>>20)
	}
	data, err := io.ReadAll(in.file)
	if err != nil {
		return err
	}
	if _, err := in.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	switch {
	case !looksLikeText(data) || !utf8.Valid(data):
		return toolcall.Problemf("%s is not UTF-8 text: convert the document to markdown first and pass that file", in.name)
	case len(bytes.TrimSpace(data)) == 0:
		return toolcall.Problemf("%s is empty: there is nothing to index", in.name)
	}
	return nil
}

func isRegularFile(root *os.Root, name string) bool {
	info, err := root.Lstat(name)
	return err == nil && info.Mode().IsRegular()
}

// alreadyStored reports whether the library already holds the incoming file
// under its name. Holding something else under that name is a Problem: a
// document is never silently replaced.
func alreadyStored(root *os.Root, in incoming) (bool, error) {
	existing, err := root.Lstat(in.name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if os.SameFile(existing, in.info) {
		return true, nil // the path given was the library's own copy
	}
	if existing.Mode().IsRegular() && existing.Size() == in.info.Size() {
		same, err := sameAsStored(root, in)
		if err != nil || same {
			return same, err
		}
	}
	return false, toolcall.Problemf("the library already holds a different %s: rename yours", in.name)
}

func sameAsStored(root *os.Root, in incoming) (bool, error) {
	stored, err := root.Open(in.name)
	if err != nil {
		return false, err
	}
	defer stored.Close()
	same, err := sameContent(stored, in.file)
	if err != nil {
		return false, err
	}
	// The incoming file may still have to be copied or read again.
	_, err = in.file.Seek(0, io.SeekStart)
	return same, err
}

// sameContent compares two streams without loading them: originals can be
// scans of hundreds of megabytes.
func sameContent(a, b io.Reader) (bool, error) {
	const chunk = 64 << 10
	bufferA, bufferB := make([]byte, chunk), make([]byte, chunk)
	for {
		readA, errA := io.ReadFull(a, bufferA)
		readB, errB := io.ReadFull(b, bufferB)
		if !bytes.Equal(bufferA[:readA], bufferB[:readB]) {
			return false, nil
		}
		endA, endB := isEndOfStream(errA), isEndOfStream(errB)
		switch {
		case errA != nil && !endA:
			return false, errA
		case errB != nil && !endB:
			return false, errB
		case endA || endB:
			return endA && endB, nil
		}
	}
}

func isEndOfStream(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// toolRemove deletes a document from the library folder. Its files wait in
// the undo folder, so that undoing puts it back as it was.
func (l *Library) toolRemove(raw json.RawMessage) (contract.Result, error) {
	var args struct {
		Document string `json:"document"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return toolcall.Result("", err)
	}
	// Only a name the directory scan produced is deleted, so the name the
	// model sent never reaches the file system unchecked.
	doc, err := l.knownDocument(args.Document)
	if err != nil {
		return toolcall.Result("", err)
	}
	recorded, err := l.recorded()
	if err != nil {
		return contract.Result{}, err
	}
	entry := recorded[doc.Name]
	root, err := l.openDir()
	if err != nil {
		return contract.Result{}, err
	}
	defer root.Close()

	id := l.now().UTC().Format("20060102T150405Z") + "-" + rand.Text()[:8]
	kept, err := l.undoRoot(id, true)
	if err != nil {
		return contract.Result{}, err
	}
	defer kept.Close()
	files := []string{doc.Name, doc.Name + sidecarExt}
	for _, name := range files {
		if err := copyFile(root, kept, name); err != nil {
			return contract.Result{}, err
		}
	}
	if _, err := l.db.Exec("INSERT INTO removed (id, name, added, removed) VALUES (?, ?, ?, ?)",
		id, doc.Name, entry.added, l.now().Unix()); err != nil {
		return contract.Result{}, err
	}
	for _, name := range files {
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return contract.Result{}, err
		}
	}
	if err := l.dropDocument(doc.Name); err != nil {
		return contract.Result{}, err
	}
	result := contract.TextResult(fmt.Sprintf("Removed %s and its %s from the library.", doc.Name, plural(doc.Sections, "section")))
	result.Reverse = []contract.Call{call("restore", map[string]any{"removed": id})}
	return result, nil
}

// toolRestore puts a removed document back as it was.
func (l *Library) toolRestore(raw json.RawMessage) (contract.Result, error) {
	var args struct {
		Removed string `json:"removed"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return toolcall.Result("", err)
	}
	var name string
	var entry record
	err := l.db.QueryRow("SELECT name, added FROM removed WHERE id = ?", args.Removed).Scan(&name, &entry.added)
	if errors.Is(err, sql.ErrNoRows) {
		return toolcall.Result("", toolcall.Problemf("there is nothing to put back under %q: it was put back already, or removed more than %d days ago", args.Removed, int(l.limits().Documents.RemovedKept.Hours()/24)))
	}
	if err != nil {
		return contract.Result{}, err
	}
	root, err := l.openDir()
	if err != nil {
		return contract.Result{}, err
	}
	defer root.Close()
	if isRegularFile(root, name) {
		return toolcall.Result("", toolcall.Problemf("the library holds a document %s again, so the old one cannot be put back while it is there", name))
	}
	if err := checkDocumentName(root, name); err != nil {
		return toolcall.Result("", err)
	}
	kept, err := l.undoRoot(args.Removed, false)
	if err != nil {
		return contract.Result{}, err
	}
	defer kept.Close()
	// The original first: a sidecar alone would be a document of its own.
	for _, file := range []string{name, name + sidecarExt} {
		if err := copyFile(kept, root, file); err != nil {
			return contract.Result{}, err
		}
	}
	if err := l.put(root, name, entry); err != nil {
		return contract.Result{}, err
	}
	if err := l.forgetRemoved(args.Removed); err != nil {
		return contract.Result{}, err
	}
	doc, err := l.knownDocument(name)
	if err != nil {
		return toolcall.Result("", err)
	}
	result := contract.TextResult(fmt.Sprintf("Put %s back into the library: %s, %d characters.", doc.Name, plural(doc.Sections, "section"), doc.Chars))
	result.Reverse = []contract.Call{call("remove", map[string]any{"document": doc.Name})}
	return result, nil
}

// undoRoot opens the folder that keeps one removed document, creating it
// when asked to.
func (l *Library) undoRoot(id string, create bool) (*os.Root, error) {
	if id == "" || strings.ContainsAny(id, "/\\\x00") || strings.HasPrefix(id, ".") {
		return nil, toolcall.Problemf("%q is not what remove returned for undoing", id)
	}
	folder := filepath.Join(l.undo, id)
	if create {
		if err := os.MkdirAll(folder, privatePerm); err != nil {
			return nil, err
		}
	}
	return os.OpenRoot(folder)
}

// copyFile copies a regular file from one folder to another under the same
// name. A missing file is no error: a document need not have a sidecar.
func copyFile(from, to *os.Root, name string) error {
	if !isRegularFile(from, name) {
		return nil
	}
	file, err := from.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	return atomicfile.Copy(to, name, file, info.Mode().Perm()|filePerm)
}

// forgetRemoved deletes what was kept to undo one removal.
func (l *Library) forgetRemoved(id string) error {
	if _, err := l.db.Exec("DELETE FROM removed WHERE id = ?", id); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(l.undo, id))
}

// pruneUndo deletes removed documents kept longer than documents.removed_kept, and any
// folder in the undo folder that no removal names, left by a crash.
func (l *Library) pruneUndo() error {
	cutoff := l.now().Add(-l.limits().Documents.RemovedKept).Unix()
	rows, err := l.db.Query("SELECT id, removed FROM removed")
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	var expired []string
	for rows.Next() {
		var id string
		var removed int64
		if err := rows.Scan(&id, &removed); err != nil {
			rows.Close()
			return err
		}
		if removed < cutoff {
			expired = append(expired, id)
		} else {
			keep[id] = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range expired {
		if err := l.forgetRemoved(id); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(l.undo)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !keep[entry.Name()] {
			if err := os.RemoveAll(filepath.Join(l.undo, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
