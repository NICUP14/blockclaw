package library

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"blockclaw/internal/base/internal/toolcall"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/textutil"
)

const addSchema = `{
	"type": "object",
	"properties": {
		"path": {
			"type": "string",
			"description": "Path of the document in the workspace, for example tasks/12/in/manual.pdf. It is copied into the library and keeps its file name."
		},
		"markdown": {
			"type": "string",
			"description": "Path of the document's markdown rendering in the workspace. Required unless the document is itself a .md, .markdown or .txt file. Its headings become the sections."
		}
	},
	"required": ["path"],
	"additionalProperties": false
}`

const listSchema = `{
	"type": "object",
	"properties": {},
	"additionalProperties": false
}`

const outlineSchema = `{
	"type": "object",
	"properties": {
		"document": {
			"type": "string",
			"description": "Name of the document, as shown by list."
		}
	},
	"required": ["document"],
	"additionalProperties": false
}`

const searchSchema = `{
	"type": "object",
	"properties": {
		"query": {
			"type": "string",
			"description": "Keywords to look for, in the language of the document. Diacritics and case do not matter."
		},
		"document": {
			"type": "string",
			"description": "Search only this document. Default: all documents."
		},
		"limit": {
			"type": "integer",
			"minimum": 1,
			"description": "Maximum number of sections to return, best first; without it, every match."
		}
	},
	"required": ["query"],
	"additionalProperties": false
}`

const readSchema = `{
	"type": "object",
	"properties": {
		"section": {
			"type": "string",
			"description": "Section id as given by search and outline: the document name, '#', and the section number, for example \"manual.pdf#12\"."
		}
	},
	"required": ["section"],
	"additionalProperties": false
}`

const removeSchema = `{
	"type": "object",
	"properties": {
		"document": {
			"type": "string",
			"description": "Name of the document, as shown by list."
		}
	},
	"required": ["document"],
	"additionalProperties": false
}`

const restoreSchema = `{
	"type": "object",
	"properties": {
		"removed": {
			"type": "string",
			"description": "What remove returned for undoing it."
		}
	},
	"required": ["removed"],
	"additionalProperties": false
}`

// Name implements contract.Builtin.
func (l *Library) Name() string { return Name }

// Description implements contract.Builtin.
func (l *Library) Description() string {
	return "Reference library: the owner's documents (contracts, manuals, standards, reports), split into sections. Search them and read one section at a time."
}

// Tools implements contract.Builtin.
func (l *Library) Tools() []contract.Tool {
	return []contract.Tool{
		{
			Name:        "add",
			Description: "Put a document into the library, where it stays until removed, and index its markdown rendering by headings. A document already in the library is not added again. Returns the document name, its number of sections and its size.",
			Schema:      json.RawMessage(addSchema),
			Effect:      guard.Local,
		},
		{
			Name:        "list",
			Description: "List the documents in the library with their number of sections, size in characters.",
			Schema:      json.RawMessage(listSchema),
			Effect:      guard.Read,
		},
		{
			Name:        "outline",
			Description: "Show a document's headings as an indented list with section numbers, to find a chapter.",
			Schema:      json.RawMessage(outlineSchema),
			Effect:      guard.Read,
		},
		{
			Name:        "search",
			Description: "Keyword search over the sections of all documents, or of one. Returns for each match the section id, its heading path and its text. Sections with all the words come first; if there are none, sections with some of them.",
			Schema:      json.RawMessage(searchSchema),
			Effect:      guard.Read,
		},
		{
			Name:        "read",
			Description: "Read the full text of one section: everything under its heading. Sections are numbered in document order, so the next number continues the text.",
			Schema:      json.RawMessage(readSchema),
			Effect:      guard.Read,
		},
		{
			Name:        "remove",
			Description: "Delete a document from the library, with its markdown rendering and its sections.",
			Schema:      json.RawMessage(removeSchema),
			Effect:      guard.Local,
		},
		{
			Name:        "restore",
			Description: "Put a removed document back as it was, to undo a remove.",
			Schema:      json.RawMessage(restoreSchema),
			Effect:      guard.Local,
		},
	}
}

// Call implements contract.Builtin.
func (l *Library) Call(ctx context.Context, tool string, args json.RawMessage) (contract.Result, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Files may have been added or deleted by hand since the last call.
	if err := l.sync(); err != nil {
		return contract.Result{}, err
	}
	switch tool {
	case "add":
		return l.toolAdd(args)
	case "list":
		return toolcall.Result(l.toolList())
	case "outline":
		return toolcall.Result(l.toolOutline(args))
	case "search":
		return toolcall.Result(l.toolSearch(args))
	case "read":
		return toolcall.Result(l.toolRead(args))
	case "remove":
		return l.toolRemove(args)
	case "restore":
		return l.toolRestore(args)
	}
	return contract.ErrorResult(fmt.Sprintf("library has no tool %q: its tools are add, list, outline, search, read, remove and restore", tool)), nil
}

// document is one row of the documents table.
type document struct {
	Name string
	// Markdown is the file it was indexed from, "" when it has none.
	Markdown string
	Chars    int
	Sections int
}

// unindexedReason explains why a document has no sections.
func (d document) unindexedReason() string {
	if d.Markdown == "" {
		return "it has no markdown rendering yet: add it again with markdown"
	}
	return "its markdown is empty or not text"
}

func (l *Library) documents() ([]document, error) {
	rows, err := l.db.Query("SELECT name, markdown, chars, sections FROM documents ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var documents []document
	for rows.Next() {
		var d document
		if err := rows.Scan(&d.Name, &d.Markdown, &d.Chars, &d.Sections); err != nil {
			return nil, err
		}
		documents = append(documents, d)
	}
	return documents, rows.Err()
}

// knownDocument finds a document by name. An unknown name is a Problem that
// lists what the library holds.
func (l *Library) knownDocument(name string) (document, error) {
	documents, err := l.documents()
	if err != nil {
		return document{}, err
	}
	names := make([]string, 0, len(documents))
	for _, d := range documents {
		if d.Name == name {
			return d, nil
		}
		names = append(names, d.Name)
	}
	if len(names) == 0 {
		return document{}, toolcall.Problemf("there is no document %q: the library is empty", name)
	}
	return document{}, toolcall.Problemf("there is no document %q. Documents: %s", name, strings.Join(names, ", "))
}

// toolList lists the documents.
func (l *Library) toolList() (string, error) {
	documents, err := l.documents()
	if err != nil {
		return "", err
	}
	if len(documents) == 0 {
		return "The library is empty.", nil
	}
	var out strings.Builder
	for _, d := range documents {
		if d.Sections == 0 {
			fmt.Fprintf(&out, "%s — not indexed: %s", d.Name, d.unindexedReason())
		} else {
			fmt.Fprintf(&out, "%s — %s, %d characters", d.Name, toolcall.Plural(d.Sections, "section"), d.Chars)
		}
		out.WriteString("\n")
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

// outlineEntry is one heading of a document. A section cut into parts is
// one entry covering all of them.
type outlineEntry struct {
	Ordinal int // of the first part
	Level   int
	Heading string
	Parts   int
}

func (l *Library) toolOutline(raw json.RawMessage) (string, error) {
	var args struct {
		Document string `json:"document"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return "", err
	}
	doc, err := l.knownDocument(args.Document)
	if err != nil {
		return "", err
	}
	if doc.Sections == 0 {
		return "", toolcall.Problemf("%s is not indexed: %s", doc.Name, doc.unindexedReason())
	}
	rows, err := l.db.Query("SELECT ordinal, level, heading, parts FROM sections WHERE document = ? AND part = 1 ORDER BY ordinal", doc.Name)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var entries []outlineEntry
	for rows.Next() {
		var e outlineEntry
		if err := rows.Scan(&e.Ordinal, &e.Level, &e.Heading, &e.Parts); err != nil {
			return "", err
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return formatOutline(doc, entries), nil
}

// formatOutline renders every heading as an indented list.
func formatOutline(doc document, entries []outlineEntry) string {

	var out strings.Builder
	fmt.Fprintf(&out, "%s: %s, %d characters. Read one with section \"%s#N\".\n", doc.Name, toolcall.Plural(doc.Sections, "section"), doc.Chars, doc.Name)
	top := shallowestLevel(entries)
	for _, e := range entries {
		indent := strings.Repeat("  ", max(0, e.Level-top))
		if e.Parts > 1 {
			fmt.Fprintf(&out, "%s#%d-%d %s (%d parts)\n", indent, e.Ordinal, e.Ordinal+e.Parts-1, e.Heading, e.Parts)
			continue
		}
		fmt.Fprintf(&out, "%s#%d %s\n", indent, e.Ordinal, e.Heading)
	}
	return strings.TrimRight(out.String(), "\n")
}

func shallowestLevel(entries []outlineEntry) int {
	top := 6
	for _, e := range entries {
		if e.Level > 0 && e.Level < top {
			top = e.Level
		}
	}
	return top
}

func (l *Library) toolSearch(raw json.RawMessage) (string, error) {
	var args struct {
		Query    string `json:"query"`
		Document string `json:"document"`
		Limit    int    `json:"limit"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return "", err
	}
	if args.Document != "" {
		if _, err := l.knownDocument(args.Document); err != nil {
			return "", err
		}
	}
	if args.Limit <= 0 {
		args.Limit = -1 // every match: SQLite reads a negative LIMIT as none
	}

	hits, err := l.search(args.Query, args.Document, args.Limit)
	if err != nil {
		return "", err
	}
	if len(hits) == 0 {
		where := "the library"
		if args.Document != "" {
			where = args.Document
		}
		return "", toolcall.Problemf("no section of %s matches %q", where, textutil.Flatten(args.Query))
	}
	var out strings.Builder
	for _, hit := range hits {
		fmt.Fprintf(&out, "%s — %s\n%s\n\n", sectionID(hit.Document, hit.Ordinal), hit.Label(), hit.Body)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

// hit is a section found by a search.
type hit struct {
	section
	Document string
	Ordinal  int
}

// search returns the sections that best match the words of query. Sections
// holding every word are the precise answer; only when there are none do
// sections holding some of the words stand in.
func (l *Library) search(query, document string, limit int) ([]hit, error) {
	every, some := textutil.MatchAll(query), textutil.MatchAny(query)
	if every == "" {
		return nil, nil
	}
	hits, err := l.matching(every, document, limit)
	if err != nil || len(hits) > 0 || some == every {
		return hits, err
	}
	return l.matching(some, document, limit)
}

func (l *Library) matching(ftsQuery, document string, limit int) ([]hit, error) {
	// A word in a heading says more about a section than one in its text,
	// so the path column weighs more in the ranking.
	rows, err := l.db.Query(`
		SELECT s.document, s.ordinal, s.path, s.part, s.parts, s.body
		FROM sections_fts
		JOIN sections s ON s.id = sections_fts.rowid
		WHERE sections_fts MATCH ? AND (? = '' OR s.document = ?)
		ORDER BY bm25(sections_fts, ?, 1.0), s.id
		LIMIT ?`, ftsQuery, document, document, l.limits().Search.HeadingWeight, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []hit
	for rows.Next() {
		var h hit
		if err := rows.Scan(&h.Document, &h.Ordinal, &h.Path, &h.Part, &h.Parts, &h.Body); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

// sectionID builds the id the model uses to name a section. It is the
// document name and the section's position, so it stays the same for as
// long as the document's markdown does not change.
func sectionID(document string, ordinal int) string {
	return fmt.Sprintf("%s#%d", document, ordinal)
}

// parseSectionID is the inverse of sectionID. The name may itself contain
// a '#', so the number is what follows the last one.
func parseSectionID(id string) (document string, ordinal int, err error) {
	id = strings.TrimSpace(id)
	at := strings.LastIndex(id, "#")
	if at > 0 {
		ordinal, err = strconv.Atoi(id[at+1:])
	}
	if at <= 0 || err != nil || ordinal < 1 {
		return "", 0, toolcall.Problemf("%q is not a section id: ids look like \"manual.pdf#12\" and come from search and outline", id)
	}
	return id[:at], ordinal, nil
}

func (l *Library) toolRead(raw json.RawMessage) (string, error) {
	var args struct {
		Section string `json:"section"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return "", err
	}
	name, ordinal, err := parseSectionID(args.Section)
	if err != nil {
		return "", err
	}
	doc, err := l.knownDocument(name)
	if err != nil {
		return "", err
	}
	if doc.Sections == 0 {
		return "", toolcall.Problemf("%s is not indexed: %s", doc.Name, doc.unindexedReason())
	}
	if ordinal > doc.Sections {
		return "", toolcall.Problemf("%s has sections 1 to %d; there is no section %d", doc.Name, doc.Sections, ordinal)
	}
	var s section
	err = l.db.QueryRow("SELECT heading, path, part, parts, body FROM sections WHERE document = ? AND ordinal = ?", doc.Name, ordinal).
		Scan(&s.Heading, &s.Path, &s.Part, &s.Parts, &s.Body)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s — %s\n\n%s", sectionID(doc.Name, ordinal), s.Label(), s.Body), nil
}
