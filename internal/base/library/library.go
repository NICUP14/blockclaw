// Package library is the reference library: documents the owner provides
// (contracts, manuals, standards, reports) and keeps until they
// are removed.
//
// The documents are files in the library directory of the workspace. Each
// has a markdown rendering: the file itself when it is text, otherwise the
// sidecar file "<name>.md" next to it, made by the agent with its document
// tools. The rendering is split into sections at its headings and indexed
// for keyword search.
//
// library.db, in the module's private folder, is the record of the
// library: each document, its files and when it was added, with the search
// index, and what a removal needs to be undone.
//
// Documents are often far too large for a context, so no tool returns one
// whole: the model searches or walks the outline, then reads one section of
// bounded size at a time.
package library

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"blockclaw/internal/settings"
	"blockclaw/internal/store"
)

const (
	// sidecarExt is appended to a document's name to name its markdown.
	sidecarExt = ".md"
	// The library is in the workspace, where the instances the agent
	// works in must be able to read it.
	dirPerm  = 0o755
	filePerm = 0o644
	// The module's private folder and the undo folder in it are the
	// kernel's alone.
	privatePerm = 0o700
)

// migrations is the schema of library.db.
//
// documents is the record of what the library holds. sections holds the
// text; sections_fts is an external-content FTS5 index over it, kept in
// step by the two triggers. Sections are only ever inserted and deleted,
// never updated. remove_diacritics lets "resume" find "résumé".
// removed keeps what a removal needs to be undone; the files wait in the
// module's undo folder.
var migrations = []string{`
CREATE TABLE documents (
	name     TEXT PRIMARY KEY, -- the document's file in the library folder
	added    INTEGER NOT NULL, -- Unix seconds
	markdown TEXT NOT NULL,    -- file the sections were read from; '' while there is no markdown
	size     INTEGER NOT NULL, -- of the markdown when it was indexed
	mtime    INTEGER NOT NULL, -- Unix nanoseconds
	chars    INTEGER NOT NULL,
	sections INTEGER NOT NULL
);
CREATE TABLE sections (
	id       INTEGER PRIMARY KEY,
	document TEXT NOT NULL,
	ordinal  INTEGER NOT NULL, -- position in the document, from 1
	level    INTEGER NOT NULL,
	heading  TEXT NOT NULL,
	path     TEXT NOT NULL,
	part     INTEGER NOT NULL,
	parts    INTEGER NOT NULL,
	body     TEXT NOT NULL,
	UNIQUE (document, ordinal)
);
CREATE VIRTUAL TABLE sections_fts USING fts5(
	path,
	body,
	content = 'sections',
	content_rowid = 'id',
	tokenize = "unicode61 remove_diacritics 2"
);
CREATE TRIGGER sections_indexed AFTER INSERT ON sections BEGIN
	INSERT INTO sections_fts (rowid, path, body) VALUES (new.id, new.path, new.body);
END;
CREATE TRIGGER sections_unindexed AFTER DELETE ON sections BEGIN
	INSERT INTO sections_fts (sections_fts, rowid, path, body) VALUES ('delete', old.id, old.path, old.body);
END;
CREATE TABLE removed (
	id      TEXT PRIMARY KEY, -- its folder in the undo folder
	name    TEXT NOT NULL,
	added   INTEGER NOT NULL,
	removed INTEGER NOT NULL  -- Unix seconds
);`}

// Library is the open library directory together with its record.
type Library struct {
	// workspace resolves the paths the agent gives; dir is the library's
	// own folder in it, and undo the private folder where removed
	// documents wait to be put back.
	workspace string
	dir       string
	undo      string
	db        *sql.DB
	now       func() time.Time
	// mu makes every operation see files and record in step.
	mu sync.Mutex
	// config is the settings file; nil means the defaults.
	config *settings.File[Settings]
}

// Open opens the library kept in dir, with its record (library.db) and its
// undo folder in private, the module's own folder. home is the root of the
// agent's workspace, where the files the agent adds come from. Folders and
// record are created when missing, and the record is brought up to date
// with the files.
//
// The old index (index.db), which library.db replaces, is deleted.
func Open(home, dir, private string) (*Library, error) {
	return openWith(home, dir, private, nil)
}

// openWith is Open with the settings file, read before the first sync.
func openWith(home, dir, private string, config *settings.File[Settings]) (*Library, error) {
	if err := os.MkdirAll(private, privatePerm); err != nil {
		return nil, err
	}
	db, err := store.Open(filepath.Join(private, "library.db"), migrations)
	if err != nil {
		return nil, err
	}
	l := &Library{workspace: home, dir: dir, undo: filepath.Join(private, ".undo"), db: db, now: time.Now, config: config}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(filepath.Join(private, "index.db"+suffix))
	}
	if err := l.sync(); err != nil {
		db.Close()
		return nil, fmt.Errorf("indexing %s: %w", dir, err)
	}
	if err := l.pruneUndo(); err != nil {
		db.Close()
		return nil, err
	}
	return l, nil
}

// Close releases the record. The documents need no closing.
func (l *Library) Close() error { return l.db.Close() }

// openDir opens the library directory, creating it when it does not exist.
//
// Every file access goes through the returned root. The directory is
// writable from inside the agent's instances, and a root refuses to follow a
// link out of it, so a planted link cannot make the kernel index, overwrite
// or delete a file elsewhere on the host.
func (l *Library) openDir() (*os.Root, error) {
	if err := os.MkdirAll(l.dir, dirPerm); err != nil {
		return nil, err
	}
	return os.OpenRoot(l.dir)
}

// rendering is the file a document's text is read from, and identifies the
// version of it that was indexed.
type rendering struct {
	// file is the markdown file in the library directory: the document
	// itself or its sidecar. It is "" while the document has no markdown.
	file string
	// size and mtime (Unix nanoseconds) of that file.
	size, mtime int64
}

// isText reports whether a document of this name is its own markdown.
func isText(name string) bool {
	lower := strings.ToLower(name)
	for _, ext := range []string{".md", ".markdown", ".txt"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// documentSources lists the documents in the library directory with the
// file each is to be indexed from. Only regular, visible files directly in
// the directory count. A file "<name>.md" standing next to a file "<name>"
// is that document's sidecar, not a document.
func documentSources(root *os.Root) (map[string]rendering, error) {
	files, err := regularFiles(root)
	if err != nil {
		return nil, err
	}
	documents := map[string]rendering{}
	for name := range files {
		if isSidecar(name, files) {
			continue
		}
		switch sidecar, hasSidecar := files[name+sidecarExt]; {
		case hasSidecar:
			sidecar.file = name + sidecarExt
			documents[name] = sidecar
		case isText(name):
			own := files[name]
			own.file = name
			documents[name] = own
		default:
			documents[name] = rendering{}
		}
	}
	return documents, nil
}

func isSidecar(name string, files map[string]rendering) bool {
	document, ok := strings.CutSuffix(name, sidecarExt)
	if !ok {
		return false
	}
	_, exists := files[document]
	return exists
}

// regularFiles returns the size and modification time of every regular,
// visible file directly in the directory.
func regularFiles(root *os.Root) (map[string]rendering, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	files := map[string]rendering{}
	for _, entry := range entries {
		// Hidden files include the temporary files of a copy in progress.
		if strings.HasPrefix(entry.Name(), ".") || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted since the directory was listed
		}
		if err != nil {
			return nil, err
		}
		files[entry.Name()] = rendering{size: info.Size(), mtime: info.ModTime().UnixNano()}
	}
	return files, nil
}

// sync brings the record in step with the library directory: it indexes
// documents that are new or whose markdown changed (by size or modification
// time) and drops those whose file is gone. Files copied in, changed or
// deleted by hand are picked up this way.
func (l *Library) sync() error {
	root, err := l.openDir()
	if err != nil {
		return err
	}
	defer root.Close()
	onDisk, err := documentSources(root)
	if err != nil {
		return err
	}
	recorded, err := l.recorded()
	if err != nil {
		return err
	}
	for name := range recorded {
		if _, exists := onDisk[name]; !exists {
			if err := l.dropDocument(name); err != nil {
				return err
			}
		}
	}
	// One document per transaction: indexing a large library holds one
	// document in memory at a time, and readers are never blocked for long.
	for name, current := range onDisk {
		known, exists := recorded[name]
		if exists && known.markdown == current {
			continue
		}
		entry := record{added: l.now().Unix()}
		if exists {
			entry = known
		}
		if err := l.indexDocument(name, current, readMarkdown(root, current, l.limits().mostBytes()), entry); err != nil {
			return err
		}
	}
	return nil
}

// record is what the library knows of a document beyond its text.
type record struct {
	added    int64 // Unix seconds
	markdown rendering
}

func (l *Library) recorded() (map[string]record, error) {
	rows, err := l.db.Query("SELECT name, added, markdown, size, mtime FROM documents")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := map[string]record{}
	for rows.Next() {
		var name string
		var r record
		if err := rows.Scan(&name, &r.added, &r.markdown.file, &r.markdown.size, &r.markdown.mtime); err != nil {
			return nil, err
		}
		records[name] = r
	}
	return records, rows.Err()
}

// put records a document whose files the library itself just wrote, with
// the time of adding given.
func (l *Library) put(root *os.Root, name string, entry record) error {
	onDisk, err := documentSources(root)
	if err != nil {
		return err
	}
	current := onDisk[name]
	return l.indexDocument(name, current, readMarkdown(root, current, l.limits().mostBytes()), entry)
}

// readMarkdown returns the text to index for a document, or "" when it has
// none that can be indexed: no markdown yet, an unreadable or oversized
// file, or a binary one. Such a document is still listed, with no sections;
// one bad file must not stop the rest of the library from working.
func readMarkdown(root *os.Root, from rendering, most int64) string {
	if from.file == "" || from.size > most {
		return ""
	}
	data, err := root.ReadFile(from.file)
	if err != nil || !looksLikeText(data) {
		return ""
	}
	return strings.ToValidUTF8(string(data), "\uFFFD")
}

// looksLikeText tells text from a binary file given the wrong extension.
// Text never contains a NUL byte; PDFs, archives and UTF-16 files do.
func looksLikeText(data []byte) bool {
	return bytes.IndexByte(data, 0) < 0
}

// dropDocument removes everything the record holds about one document.
func (l *Library) dropDocument(name string) error {
	tx, err := l.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteDocument(tx, name); err != nil {
		return err
	}
	return tx.Commit()
}

func deleteDocument(tx *sql.Tx, name string) error {
	if _, err := tx.Exec("DELETE FROM sections WHERE document = ?", name); err != nil {
		return err
	}
	_, err := tx.Exec("DELETE FROM documents WHERE name = ?", name)
	return err
}

// indexDocument replaces what the record holds about one document with
// the sections of its markdown and when it was added. With no
// markdown the document is recorded without sections.
func (l *Library) indexDocument(name string, from rendering, markdown string, entry record) error {
	limits := l.limits().Documents
	sections := split(name, markdown, limits.SectionChars, limits.HeadingChars)

	tx, err := l.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteDocument(tx, name); err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO documents (name, added, markdown, size, mtime, chars, sections) VALUES (?, ?, ?, ?, ?, ?, ?)",
		name, entry.added, from.file, from.size, from.mtime, utf8.RuneCountInString(markdown), len(sections))
	if err != nil {
		return err
	}
	insert, err := tx.Prepare("INSERT INTO sections (document, ordinal, level, heading, path, part, parts, body) VALUES (?, ?, ?, ?, ?, ?, ?, ?)")
	if err != nil {
		return err
	}
	defer insert.Close()
	for i, s := range sections {
		if _, err := insert.Exec(name, i+1, s.Level, s.Heading, s.Path, s.Part, s.Parts, s.Body); err != nil {
			return err
		}
	}
	return tx.Commit()
}
