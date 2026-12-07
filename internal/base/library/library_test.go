package library

import (
	"blockclaw/internal/contract"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"blockclaw/internal/guard"
	"blockclaw/internal/paths"
)

// fixture is a library in a temporary workspace.
type fixture struct {
	*Library
	t      *testing.T
	layout paths.Layout
	// private is the module's own folder, with library.db.
	private string
	// ctx is the context tools are called in: a clean task unless a test
	// says otherwise.
	ctx context.Context
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	layout := paths.Under(t.TempDir())
	if err := os.MkdirAll(layout.Home, 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, layout: layout, private: layout.ModuleDir("library"),
		ctx: guard.WithOrigin(context.Background(), guard.Origin{TaskID: 1})}
	f.reopen()
	t.Cleanup(func() { f.Close() })
	return f
}

func (f *fixture) reopen() {
	f.t.Helper()
	if f.Library != nil {
		f.Close()
	}
	l, err := Open(f.layout.Home, filepath.Join(f.layout.Home, "library"), f.private)
	if err != nil {
		f.t.Fatalf("Open: %v", err)
	}
	f.Library = l
}

type args map[string]any

func (f *fixture) call(tool string, a args) contract.Result {
	f.t.Helper()
	raw, err := json.Marshal(a)
	if err != nil {
		f.t.Fatal(err)
	}
	result, err := f.Call(f.ctx, tool, raw)
	if err != nil {
		f.t.Fatalf("%s(%s): %v", tool, raw, err)
	}
	return result
}

// ok is call for a tool that must succeed; it returns the text.
func (f *fixture) ok(tool string, a args) string {
	f.t.Helper()
	result := f.call(tool, a)
	if result.IsError {
		f.t.Fatalf("%s(%v) reported: %s", tool, a, result.Text())
	}
	return result.Text()
}

// refused is call for a tool that must report a problem; it returns the text.
func (f *fixture) refused(tool string, a args) string {
	f.t.Helper()
	result := f.call(tool, a)
	if !result.IsError {
		f.t.Fatalf("%s(%v) succeeded with %q, want an error result", tool, a, clip(result.Text()))
	}
	return result.Text()
}

func clip(text string) string {
	if len(text) > 300 {
		return text[:300] + "…"
	}
	return text
}

// write puts a file into the workspace and returns its workspace path.
func (f *fixture) write(relative, content string) string {
	f.t.Helper()
	path := filepath.Join(f.layout.Home, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return relative
}

func (f *fixture) inLibrary(name string) string {
	return filepath.Join(filepath.Join(f.layout.Home, "library"), name)
}

func (f *fixture) libraryFiles() string {
	f.t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.layout.Home, "library"))
	if err != nil {
		f.t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return strings.Join(names, ",")
}

const permit = `Emitida por el Ayuntamiento de Brookvale.

# Licencia de obra

N.º 118 de 2026.

## 1. Cimentación

La cimentación se ejecuta con hormigón HA-25, a una profundidad de 1,20 m.

## 2. Cubierta

Estructura de madera aserrada, cubierta de teja cerámica.
`

func TestAddTextDocument(t *testing.T) {
	f := newFixture(t)
	path := f.write("tasks/7/in/autorizacion.md", permit)

	got := f.ok("add", args{"path": path})
	want := fmt.Sprintf(`Added autorizacion.md: 4 sections, %d characters.`, utf8.RuneCountInString(permit))
	if !strings.HasPrefix(got, want) {
		t.Errorf("add replied %q, want it to start with %q", got, want)
	}
	// A text document is its own markdown: one file, a copy of the original.
	if files := f.libraryFiles(); files != "autorizacion.md" {
		t.Errorf("library holds %q, want only the document", files)
	}
	if stored, _ := os.ReadFile(f.inLibrary("autorizacion.md")); string(stored) != permit {
		t.Error("the stored document differs from the original")
	}
	if got := f.ok("list", nil); got != fmt.Sprintf("autorizacion.md — 4 sections, %d characters", utf8.RuneCountInString(permit)) {
		t.Errorf("list = %q", got)
	}

	// Adding the same document again, from either place, changes nothing.
	for _, again := range []string{path, "library/autorizacion.md", f.inLibrary("autorizacion.md")} {
		if got := f.ok("add", args{"path": again}); !strings.HasPrefix(got, want) {
			t.Errorf("adding %s again replied %q", again, got)
		}
	}
	// Naming the file as its own markdown is accepted; naming another is not.
	f.ok("add", args{"path": path, "markdown": path})
	other := f.write("tasks/7/in/other.md", "# Other")
	if got := f.refused("add", args{"path": path, "markdown": other}); !strings.Contains(got, "its own markdown") {
		t.Errorf("a text document with a foreign markdown reported %q", got)
	}
}

func TestAddDocumentWithMarkdownSidecar(t *testing.T) {
	f := newFixture(t)
	pdf := f.write("tasks/7/in/Autorización.pdf", "%PDF-1.7\x00\x01binary")
	markdown := f.write("tasks/7/out/converted.md", permit)

	if got := f.refused("add", args{"path": pdf}); !strings.Contains(got, "pass that file as markdown") {
		t.Errorf("a PDF without markdown reported %q", got)
	}
	if files := f.libraryFiles(); files != "" {
		t.Errorf("a refused add left %q in the library", files)
	}

	got := f.ok("add", args{"path": pdf, "markdown": markdown})
	if !strings.HasPrefix(got, "Added Autorización.pdf: 4 sections") {
		t.Errorf("add replied %q", got)
	}
	if files := f.libraryFiles(); files != "Autorización.pdf,Autorización.pdf.md" {
		t.Errorf("library holds %q, want the original and its sidecar", files)
	}
	// The sidecar is the document's markdown, not a second document.
	if got := f.ok("list", nil); strings.Count(got, "\n") != 0 || !strings.HasPrefix(got, "Autorización.pdf — 4 sections") {
		t.Errorf("list = %q", got)
	}
	// Once the sidecar is there, the original can be re-added on its own.
	f.ok("add", args{"path": pdf})
}

func TestAddRefusesWhatItCannotStore(t *testing.T) {
	f := newFixture(t)
	f.ok("add", args{"path": f.write("a/report.md", "# Report\nfirst version")})
	f.ok("add", args{"path": f.write("a/scan.pdf", "%PDF\x00one"), "markdown": f.write("a/scan-text.md", "# Scan\none")})
	outside := filepath.Join(filepath.Dir(f.layout.Home), "outside.md")
	if err := os.WriteFile(outside, []byte("# Outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.layout.Home, "link.md")); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args args
		want string
	}{
		{"same name, different content", args{"path": f.write("b/report.md", "# Report\nsecond version")}, "already holds a different report.md"},
		{"same name, same size, different content", args{"path": f.write("c/report.md", "# Report\nthird! version")}, "already holds a different report.md"},
		{"same original, different markdown", args{"path": "a/scan.pdf", "markdown": f.write("b/scan-text.md", "# Scan\ntwo")}, "already holds a different scan.pdf.md"},
		{"a name that would become a sidecar", args{"path": f.write("b/scan.pdf.md", "# Other")}, "taken for its markdown rendering"},
		{"a name that would adopt a document as its sidecar", args{"path": f.write("b/report", "%PDF\x00"), "markdown": "a/scan-text.md"}, "would be taken for the markdown rendering of report"},
		{"missing file", args{"path": "a/nothing.md"}, "there is no file"},
		{"directory", args{"path": "a"}, "is a directory"},
		{"empty path", args{"path": ""}, "path is empty"},
		{"outside the workspace", args{"path": outside}, "outside the workspace"},
		{"dots out of the workspace", args{"path": "../outside.md"}, "outside the workspace"},
		{"link out of the workspace", args{"path": "link.md"}, "outside the workspace"},
		{"markdown outside the workspace", args{"path": f.write("b/x.pdf", "%PDF\x00"), "markdown": outside}, "outside the workspace"},
		{"binary passed as markdown", args{"path": "b/x.pdf", "markdown": "b/x.pdf"}, "not UTF-8 text"},
		{"text in another encoding", args{"path": f.write("b/latin2.txt", "Cimentaci\xf3n")}, "not UTF-8 text"},
		{"empty markdown", args{"path": "b/x.pdf", "markdown": f.write("b/empty.md", " \n\n")}, "is empty"},
		{"hidden file", args{"path": f.write("b/.secret.md", "# Hidden")}, "hidden file"},
	}
	before := f.libraryFiles()
	for _, c := range cases {
		if got := f.refused("add", c.args); !strings.Contains(got, c.want) {
			t.Errorf("%s: reported %q, want it to mention %q", c.name, got, c.want)
		}
	}
	if after := f.libraryFiles(); after != before {
		t.Errorf("refused adds changed the library from %q to %q", before, after)
	}
	if stored, _ := os.ReadFile(f.inLibrary("report.md")); string(stored) != "# Report\nfirst version" {
		t.Errorf("a refused add replaced the stored document: %q", stored)
	}
}

func TestOutlineSearchReadRemove(t *testing.T) {
	f := newFixture(t)
	f.ok("add", args{"path": f.write("tasks/1/in/autorizacion.md", permit)})
	f.ok("add", args{"path": f.write("tasks/1/in/contract.txt", "Contrato de ejecución.\n\nEl contratista ejecuta la cimentación en 30 días.")})

	wantOutline := strings.Join([]string{
		fmt.Sprintf(`autorizacion.md: 4 sections, %d characters. Read one with section "autorizacion.md#N".`, utf8.RuneCountInString(permit)),
		"#1 autorizacion.md",
		"#2 Licencia de obra",
		"  #3 1. Cimentación",
		"  #4 2. Cubierta",
	}, "\n")
	if got := f.ok("outline", args{"document": "autorizacion.md"}); got != wantOutline {
		t.Errorf("outline =\n%s\nwant\n%s", got, wantOutline)
	}

	// Without diacritics, in another case, and across documents.
	got := f.ok("search", args{"query": "CIMENTACION hormigon"})
	wantHit := "autorizacion.md#3 — Licencia de obra > 1. Cimentación\n  ## 1. Cimentación La cimentación se ejecuta con hormigón HA-25, a una profundidad de 1,20 m."
	if got != wantHit {
		t.Errorf("search =\n%s\nwant\n%s", got, wantHit)
	}
	both := f.ok("search", args{"query": "cimentacion"})
	if !strings.HasPrefix(both, "autorizacion.md#3 — ") || !strings.Contains(both, "\ncontract.txt#1 — contract.txt\n") {
		t.Errorf("search across documents = %q, want the section with the word in its heading first", both)
	}
	if only := f.ok("search", args{"query": "cimentacion", "document": "contract.txt"}); !strings.HasPrefix(only, "contract.txt#1") || strings.Contains(only, "autorizacion") {
		t.Errorf("search in one document = %q", only)
	}
	if got := f.ok("search", args{"query": "cimentacion", "limit": 1}); strings.Count(got, "\n") != 1 {
		t.Errorf("search with limit 1 = %q, want one hit", got)
	}

	if got, want := f.ok("read", args{"section": "autorizacion.md#4"}),
		"autorizacion.md#4 — Licencia de obra > 2. Cubierta\n\n## 2. Cubierta\n\nEstructura de madera aserrada, cubierta de teja cerámica."; got != want {
		t.Errorf("read = %q, want %q", got, want)
	}

	if got := f.ok("remove", args{"document": "autorizacion.md"}); got != "Removed autorizacion.md and its 4 sections from the library." {
		t.Errorf("remove replied %q", got)
	}
	if files := f.libraryFiles(); files != "contract.txt" {
		t.Errorf("library holds %q after the removal", files)
	}
	if got := f.refused("search", args{"query": "cerámica"}); !strings.Contains(got, "no section of the library matches") {
		t.Errorf("searching for removed text reported %q", got)
	}
	if got := f.ok("list", nil); !strings.HasPrefix(got, "contract.txt — 1 section,") {
		t.Errorf("list after the removal = %q", got)
	}
}

func TestProblemsTheModelCanActOn(t *testing.T) {
	f := newFixture(t)
	if got := f.ok("list", nil); got != "The library is empty." {
		t.Errorf("list of an empty library = %q", got)
	}
	if got := f.refused("outline", args{"document": "x.pdf"}); !strings.Contains(got, "the library is empty") {
		t.Errorf("outline in an empty library reported %q", got)
	}
	f.ok("add", args{"path": f.write("tasks/1/in/a.md", "# A\ntext")})
	f.ok("add", args{"path": f.write("tasks/1/in/b.md", "# B\ntext")})

	cases := []struct {
		tool string
		args args
		want string
	}{
		{"outline", args{"document": "c.md"}, `there is no document "c.md". Documents: a.md, b.md`},
		{"search", args{"query": "text", "document": "c.md"}, "Documents: a.md, b.md"},
		{"search", args{"query": "unicorn"}, `no section of the library matches "unicorn"`},
		{"search", args{"query": "unicorn", "document": "a.md"}, "no section of a.md matches"},
		{"search", args{"query": "?!"}, "no section of the library matches"},
		{"read", args{"section": "a.md#2"}, "a.md has sections 1 to 1"},
		{"read", args{"section": "c.md#1"}, `there is no document "c.md"`},
		{"read", args{"section": "a.md"}, "is not a section id"},
		{"read", args{"section": "a.md#0"}, "is not a section id"},
		{"read", args{"section": "a.md#x"}, "is not a section id"},
		{"read", args{"section": "#3"}, "is not a section id"},
		{"remove", args{"document": "c.md"}, `there is no document "c.md"`},
		{"remove", args{"document": "../../home/tasks/1/in/a.md"}, "there is no document"},
		{"remove", args{"document": ""}, "there is no document"},
		{"shred", args{}, "library has no tool"},
	}
	for _, c := range cases {
		if got := f.refused(c.tool, c.args); !strings.Contains(got, c.want) {
			t.Errorf("%s(%v) reported %q, want it to mention %q", c.tool, c.args, got, c.want)
		}
	}
	if _, err := os.Stat(filepath.Join(f.layout.Home, "tasks", "1", "in", "a.md")); err != nil {
		t.Errorf("a remove with a path as name deleted a workspace file: %v", err)
	}

	result, err := f.Call(context.Background(), "read", json.RawMessage(`{"section": 12}`))
	if err != nil || !result.IsError {
		t.Errorf("malformed arguments gave %+v, %v; want an error result", result, err)
	}
}

func TestSearchToleratesAnyQuery(t *testing.T) {
	f := newFixture(t)
	f.ok("add", args{"path": f.write("tasks/1/in/a.md", "# Gate\nthe gate code is 4812")})

	for _, query := range []string{
		"", "   ", `"`, `""`, "*", "-", "()", "AND", "OR NOT", "gate AND", "NEAR(", "body:", "path : gate", "^gate",
		`gate"`, "gate*", "{gate}", "4812)", "'", ";--", "\x00", "😀", "😀 gate", "\u0301", "-gate", "gate NOT code",
		strings.Repeat("gate ", 500),
		// Letters newer than the tokenizer's Unicode tables are no words to it.
		"\U0001E900", "\U0001E900\U0001E901 gate", "gate \U0001E900",
	} {
		raw, _ := json.Marshal(args{"query": query})
		if _, err := f.Call(context.Background(), "search", raw); err != nil {
			t.Errorf("search(%q) broke the ability: %v", query, err)
		}
	}
	if got := f.ok("search", args{"query": `"gate" -(code) 48`}); !strings.HasPrefix(got, "a.md#1") {
		t.Errorf("search with query syntax = %q, want it read as plain words", got)
	}
}

// presupuesto builds a synthetic bill of quantities of well over a megabyte: a
// title, chapters and, in each, articles whose tables are far longer than
// one section may be. The word "impermeabilización" occurs in one article only.
func presupuesto(chapters int) (markdown string, marked string) {
	var doc strings.Builder
	doc.WriteString("# Presupuesto general\n\nObjeto: vivienda unifamiliar de dos plantas.\n\n")
	for chapter := 1; chapter <= chapters; chapter++ {
		fmt.Fprintf(&doc, "## Cap. %d Obras de la categoría %d\n\nResumen del capítulo.\n\n", chapter, chapter)
		for article := 1; article <= 4; article++ {
			fmt.Fprintf(&doc, "### %d.%d Partidas del presupuesto\n\n", chapter, article)
			doc.WriteString("| N.º | Código | Descripción | Ud | Cantidad | Precio unitario |\n|---|---|---|---|---|---|\n")
			for row := 1; row <= 90; row++ {
				name := "Hormigón en masa vertido en encofrado, clase HM-20, incluida mano de obra"
				if chapter == 37 && article == 2 && row == 80 {
					name = "Impermeabilización bituminosa en dos capas en la cimentación"
				}
				fmt.Fprintf(&doc, "| %d | CA%02d%c%d | %s | m3 | %d,%02d | %d,00 |\n", row, chapter, 'A'+article, row, name, row*3, row%100, 400+row)
			}
			doc.WriteString("\n")
		}
	}
	return doc.String(), "Cap. 37 Obras de la categoría 37 > 37.2 Partidas del presupuesto"
}

func TestLargeDocumentIsReachedOneSectionAtATime(t *testing.T) {
	f := newFixture(t)
	const chapters = 40
	markdown, marked := presupuesto(chapters)
	if len(markdown) < 1<<20 {
		t.Fatalf("the synthetic presupuesto is %d bytes, want at least 1 MB", len(markdown))
	}
	pdf := f.write("tasks/1/in/presupuesto.pdf", "%PDF\x00scan")
	added := f.ok("add", args{"path": pdf, "markdown": f.write("out/presupuesto.md", markdown)})
	if !strings.Contains(added, fmt.Sprintf("%d characters", utf8.RuneCountInString(markdown))) {
		t.Errorf("add replied %q, want the size in characters", added)
	}

	// The term that occurs in one article leads straight to it.
	found := f.ok("search", args{"query": "impermeabilizacion"})
	first, excerpt, _ := strings.Cut(found, "\n")
	id, label, _ := strings.Cut(first, " — ")
	if !strings.HasPrefix(label, "Presupuesto general > "+marked) {
		t.Fatalf("search led to %q, want a part of %q", label, marked)
	}
	if strings.Count(found, "\n") != 1 {
		t.Errorf("search returned more than the one section holding the term:\n%s", found)
	}
	if !strings.Contains(excerpt, "Impermeabilización bituminosa") || utf8.RuneCountInString(excerpt) > Defaults().Search.SnippetChars+10 {
		t.Errorf("the excerpt is %q, want about %d characters around the match", excerpt, Defaults().Search.SnippetChars)
	}

	section := f.ok("read", args{"section": id})
	if !strings.Contains(section, "Impermeabilización bituminosa en dos capas") {
		t.Errorf("section %s does not hold the term it was found by", id)
	}
	if n := utf8.RuneCountInString(section); n > Defaults().Documents.SectionChars+200 {
		t.Errorf("read returned %d characters, want at most about %d", n, Defaults().Documents.SectionChars)
	}

	// A long outline shows chapters, not every article, and says so.
	outline := f.ok("outline", args{"document": "presupuesto.pdf"})
	if !strings.Contains(outline, "\n  #2 Cap. 1 Obras de la categoría 1\n") || strings.Contains(outline, "Partidas del presupuesto") ||
		!strings.Contains(outline, "only the top 2 heading levels are shown") {
		t.Errorf("outline of a long document:\n%s", clip(outline))
	}
	if lines := strings.Count(outline, "\n") + 1; lines != chapters+3 {
		t.Errorf("the outline has %d lines, want the header, the title, %d chapters and the note", lines, chapters)
	}

	// Whatever is asked, no answer comes anywhere near the whole document.
	answers := map[string]string{
		"add": added, "search": found, "read": section, "outline": outline,
		"list":         f.ok("list", nil),
		"broad search": f.ok("search", args{"query": "hormigon encofrado obra", "limit": 20}),
		"first":        f.ok("read", args{"section": "presupuesto.pdf#1"}),
	}
	for name, answer := range answers {
		if n := utf8.RuneCountInString(answer); n > 2*Defaults().Documents.SectionChars {
			t.Errorf("%s returned %d characters of a %d-character document", name, n, utf8.RuneCountInString(markdown))
		}
	}

	// Every section respects the limit, and together they hold the document.
	var count, longest int
	if err := f.db.QueryRow("SELECT COUNT(*), MAX(LENGTH(body)) FROM sections").Scan(&count, &longest); err != nil {
		t.Fatal(err)
	}
	if longest > Defaults().Documents.SectionChars || count < len(markdown)/Defaults().Documents.SectionChars {
		t.Errorf("%d sections, the longest of %d characters; want all within %d", count, longest, Defaults().Documents.SectionChars)
	}
}

func TestOutlineOfSplitAndFlatDocuments(t *testing.T) {
	doc := document{Name: "d.md", Sections: 9, Chars: 100}
	got := formatOutline(doc, []outlineEntry{
		{Ordinal: 1, Level: 0, Heading: "d.md"},
		{Ordinal: 2, Level: 2, Heading: "Chapter", Parts: 1},
		{Ordinal: 3, Level: 4, Heading: "Long article", Parts: 3},
		{Ordinal: 6, Level: 2, Heading: "Next", Parts: 1},
	}, Defaults().Outline.Headings, Defaults().Outline.Levels)
	want := strings.Join([]string{
		`d.md: 9 sections, 100 characters. Read one with section "d.md#N".`,
		"#1 d.md",
		"#2 Chapter",
		// The parts of a cut section are one entry; levels indent from the shallowest in use.
		"    #3-5 Long article (3 parts)",
		"#6 Next",
	}, "\n")
	if got != want {
		t.Errorf("outline =\n%s\nwant\n%s", got, want)
	}

	// A document of hundreds of same-level headings cannot be reduced to
	// its top levels; the list is cut instead.
	var flat []outlineEntry
	for i := 1; i <= 500; i++ {
		flat = append(flat, outlineEntry{Ordinal: i, Level: 3, Heading: fmt.Sprintf("Article %d", i), Parts: 1})
	}
	got = formatOutline(document{Name: "flat.md", Sections: 500}, flat, Defaults().Outline.Headings, Defaults().Outline.Levels)
	if strings.Count(got, "\n#") != Defaults().Outline.Headings || !strings.Contains(got, "300 more headings are not shown") || strings.Contains(got, "Article 201\n") {
		t.Errorf("flat outline has %d entries:\n%s", strings.Count(got, "\n#"), clip(got))
	}
}

func TestExcerpt(t *testing.T) {
	long := strings.Repeat("relleno ", 100) + "Impermeabilización bituminosa " + strings.Repeat("compactación ", 100)
	cases := []struct {
		name     string
		body     string
		words    []string
		contains string
		prefix   string
	}{
		{"short body is shown whole", "## Título\n\nuna   línea", []string{"linea"}, "## Título una línea", "## Título"},
		{"the window follows the match", long, []string{"impermeabilizacion"}, "Impermeabilización bituminosa compactación", "…relleno"},
		{"the earliest word wins", long, []string{"compactacion", "bituminosa"}, "bituminosa", "…"},
		{"no match in the text shows the start", long, []string{"absent"}, "relleno relleno", "relleno"},
		{"a match inside one endless word", strings.Repeat("x", 500) + "needle" + strings.Repeat("y", 500), []string{"needle"}, "needle", "…x"},
	}
	for _, c := range cases {
		got := excerpt(c.body, c.words, Defaults().Search.SnippetChars)
		if !strings.Contains(got, c.contains) || !strings.HasPrefix(got, c.prefix) || utf8.RuneCountInString(got) > Defaults().Search.SnippetChars+2 || strings.Contains(got, "\n") {
			t.Errorf("%s: excerpt = %q", c.name, got)
		}
	}
}

// A library kept before library.db existed had its documents in the
// folder and an index that held nothing else. Opening it keeps every
// document and deletes the old index, and needs nothing from the owner.
func TestOpeningAnOldLibraryKeepsEveryDocumentAndDropsTheOldIndex(t *testing.T) {
	layout := paths.Under(t.TempDir())
	library := filepath.Join(layout.Home, "library")
	private := layout.ModuleDir("library")
	for _, dir := range []string{library, private} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(library, "autorizacion.md"), []byte(permit), 0o644)
	os.WriteFile(filepath.Join(library, "scan.pdf"), []byte("%PDF\x00"), 0o644)
	os.WriteFile(filepath.Join(library, "scan.pdf.md"), []byte("# Informe de bomberos\nSeguridad contra incendios."), 0o644)
	os.WriteFile(filepath.Join(private, "index.db"), []byte("the old index"), 0o600)

	f := &fixture{t: t, layout: layout, private: private,
		ctx: guard.WithOrigin(context.Background(), guard.Origin{TaskID: 1})}
	f.reopen()
	t.Cleanup(func() { f.Close() })

	list := f.ok("list", nil)
	if !strings.Contains(list, "autorizacion.md — 4 sections") || !strings.Contains(list, "scan.pdf — 1 section") {
		t.Errorf("list after opening = %q, want both documents", list)
	}
	for _, query := range []string{"incendios", "cimentacion"} {
		if result := f.call("search", args{"query": query}); result.IsError {
			t.Errorf("search %q after opening = %+v", query, result)
		}
	}
	if _, err := os.Stat(filepath.Join(private, "index.db")); !os.IsNotExist(err) {
		t.Errorf("the old index is still there: %v", err)
	}

}

func TestLibraryAddAndRemoveCanBeUndone(t *testing.T) {
	f := newFixture(t)
	added := f.call("add", args{"path": f.write("tasks/7/in/scan.pdf", "%PDF\x00"), "markdown": f.write("tasks/7/out/scan.md", "# Informe\nincendios")})
	if len(added.Reverse) != 1 || added.Reverse[0].Tool != "library.remove" {
		t.Fatalf("add returned %+v, want a remove to undo it", added.Reverse)
	}
	// Adding it again changes nothing, so there is nothing to undo.
	if again := f.call("add", args{"path": "tasks/7/in/scan.pdf"}); again.IsError || len(again.Reverse) != 0 {
		t.Errorf("adding the same document again = %+v, want no undo", again)
	}

	run := func(c contract.Call) contract.Result {
		t.Helper()
		tool := strings.TrimPrefix(c.Tool, "library.")
		result, err := f.Call(f.ctx, tool, c.Args)
		if err != nil || result.IsError {
			t.Fatalf("%s(%s) = %+v, %v", c.Tool, c.Args, result, err)
		}
		return result
	}
	removed := run(added.Reverse[0])
	if files := f.libraryFiles(); files != "" {
		t.Errorf("undoing the add left %q in the library", files)
	}
	if len(removed.Reverse) != 1 || removed.Reverse[0].Tool != "library.restore" {
		t.Fatalf("remove returned %+v, want a restore to undo it", removed.Reverse)
	}

	// Undoing the removal puts the files back.
	restored := run(removed.Reverse[0])
	if files := f.libraryFiles(); files != "scan.pdf,scan.pdf.md" {
		t.Errorf("library holds %q after undoing the removal", files)
	}
	if got := f.ok("list", nil); got != "scan.pdf — 1 section, 19 characters" {
		t.Errorf("list after undoing the removal = %q", got)
	}
	if len(restored.Reverse) != 1 || restored.Reverse[0].Tool != "library.remove" {
		t.Errorf("restore returned %+v, want a remove to undo it", restored.Reverse)
	}
	// What was put back is put back once.
	if got := f.refused("restore", args{"removed": mustArg(t, removed.Reverse[0], "removed")}); !strings.Contains(got, "nothing to put back") {
		t.Errorf("restoring twice reported %q", got)
	}

}

func TestRemovedDocumentsAreKeptForAWhile(t *testing.T) {
	f := newFixture(t)
	f.ok("add", args{"path": f.write("tasks/7/in/a.md", "# A\ntext")})
	gone := f.call("remove", args{"document": "a.md"})
	id := mustArg(t, gone.Reverse[0], "removed")
	if _, err := os.Stat(filepath.Join(f.private, ".undo", id, "a.md")); err != nil {
		t.Fatalf("the removed document is not kept: %v", err)
	}
	f.Close()
	f.Library = nil
	l, err := Open(f.layout.Home, filepath.Join(f.layout.Home, "library"), f.private)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if _, err := os.Stat(filepath.Join(f.private, ".undo", id)); err != nil {
		t.Errorf("a fresh removal was pruned: %v", err)
	}
	l, err = Open(f.layout.Home, filepath.Join(f.layout.Home, "library"), f.private)
	if err != nil {
		t.Fatal(err)
	}
	l.now = func() time.Time { return time.Now().Add(Defaults().Documents.RemovedKept + time.Hour) }
	if err := l.pruneUndo(); err != nil {
		t.Fatal(err)
	}
	f.Library = l
	if _, err := os.Stat(filepath.Join(f.private, ".undo", id)); !os.IsNotExist(err) {
		t.Errorf("a removal older than %s is still kept: %v", Defaults().Documents.RemovedKept, err)
	}
	if got := f.refused("restore", args{"removed": id}); !strings.Contains(got, "nothing to put back") {
		t.Errorf("restoring an expired removal reported %q", got)
	}
}

func mustArg(t *testing.T, c contract.Call, name string) string {
	t.Helper()
	var decoded map[string]string
	if err := json.Unmarshal(c.Args, &decoded); err != nil || decoded[name] == "" {
		t.Fatalf("%s has no %s: %s", c.Tool, name, c.Args)
	}
	return decoded[name]
}

func TestFilesChangedByHandAreFollowed(t *testing.T) {
	f := newFixture(t)
	f.ok("add", args{"path": f.write("tasks/1/in/normas.md", "# Normas\nel texto antiguo sobre granito")})

	// Edited in place.
	edited := f.inLibrary("normas.md")
	if err := os.WriteFile(edited, []byte("# Normas\nel texto nuevo sobre mármol\n## Anexo\ntabla"), 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Second)
	os.Chtimes(edited, later, later)
	if got := f.ok("search", args{"query": "marmol"}); !strings.HasPrefix(got, "normas.md#1") {
		t.Errorf("search after an edit by hand = %q", got)
	}
	if got := f.refused("search", args{"query": "granito"}); !strings.Contains(got, "no section") {
		t.Errorf("text edited away is still found: %q", got)
	}
	if got := f.ok("list", nil); !strings.HasPrefix(got, "normas.md — 2 sections") {
		t.Errorf("list after an edit by hand = %q", got)
	}

	// Copied in by hand: a text file is indexed, a PDF waits for its markdown.
	os.WriteFile(f.inLibrary("standard.txt"), []byte("UNE-EN 1992 Eurocode"), 0o644)
	os.WriteFile(f.inLibrary("plan.pdf"), []byte("%PDF\x00"), 0o644)
	os.WriteFile(f.inLibrary("fake.md"), []byte("%PDF\x00 binary with a text name"), 0o644)
	os.Mkdir(f.inLibrary("folder"), 0o755)
	os.WriteFile(f.inLibrary(".hidden.md"), []byte("# Hidden\neurocode"), 0o644)
	list := f.ok("list", nil)
	for _, want := range []string{
		"standard.txt — 1 section, 20 characters",
		"plan.pdf — not indexed: it has no markdown rendering yet",
		"fake.md — not indexed: its markdown is empty or not text",
	} {
		if !strings.Contains(list, want) {
			t.Errorf("list =\n%s\nwant a line %q", list, want)
		}
	}
	if strings.Contains(list, "folder —") || strings.Contains(list, "hidden") {
		t.Errorf("list shows a directory or a hidden file:\n%s", list)
	}
	if got := f.ok("search", args{"query": "eurocode"}); !strings.HasPrefix(got, "standard.txt#1") || strings.Contains(got, "hidden") {
		t.Errorf("search for a file copied in by hand = %q", got)
	}
	if got := f.refused("outline", args{"document": "plan.pdf"}); !strings.Contains(got, "no markdown rendering yet") {
		t.Errorf("outline of a document without markdown reported %q", got)
	}

	// Its sidecar arrives: the PDF becomes searchable.
	os.WriteFile(f.inLibrary("plan.pdf.md"), []byte("# Plan parter\nscara 1:50"), 0o644)
	if got := f.ok("search", args{"query": "parter"}); !strings.HasPrefix(got, "plan.pdf#1 — Plan parter") {
		t.Errorf("search after the sidecar arrived = %q", got)
	}

	// Deleted by hand.
	os.Remove(f.inLibrary("standard.txt"))
	if got := f.refused("search", args{"query": "eurocode"}); !strings.Contains(got, "no section") {
		t.Errorf("a document deleted by hand is still found: %q", got)
	}

	// After all that indexing and dropping, the keyword index still agrees
	// with the sections it was built from.
	if _, err := f.db.Exec("INSERT INTO sections_fts (sections_fts, rank) VALUES ('integrity-check', 1)"); err != nil {
		t.Errorf("the keyword index is out of step with the sections: %v", err)
	}
}

func TestLinksInTheLibraryAreNotFollowed(t *testing.T) {
	f := newFixture(t)
	f.ok("add", args{"path": f.write("tasks/1/in/a.md", "# A\ntext")})
	secret := filepath.Join(filepath.Dir(f.layout.Home), "credentials.md")
	if err := os.WriteFile(secret, []byte("# Key\nhunter2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, f.inLibrary("leak.md")); err != nil {
		t.Fatal(err)
	}

	if got := f.ok("list", nil); strings.Contains(got, "leak") {
		t.Errorf("list shows a link: %q", got)
	}
	if got := f.refused("search", args{"query": "hunter2"}); !strings.Contains(got, "no section") {
		t.Errorf("a file behind a link was indexed: %q", got)
	}
	f.refused("remove", args{"document": "leak.md"})
	if _, err := os.Stat(secret); err != nil {
		t.Errorf("the target of a link was deleted: %v", err)
	}
}

func TestBuiltinContract(t *testing.T) {
	f := newFixture(t)
	var _ contract.Builtin = f.Library
	if f.Name() != "library" || f.Description() == "" {
		t.Errorf("Name() = %q, Description() = %q", f.Name(), f.Description())
	}
	effects := map[string]guard.Effect{
		"add": guard.Local, "remove": guard.Local, "restore": guard.Local,
		"list": guard.Read, "outline": guard.Read, "search": guard.Read, "read": guard.Read,
	}
	tools := f.Tools()
	if len(tools) != len(effects) {
		t.Fatalf("Tools() lists %d tools, want %d", len(tools), len(effects))
	}
	for _, tool := range tools {
		if tool.Effect != effects[tool.Name] {
			t.Errorf("tool %s has effect %q, want %q", tool.Name, tool.Effect, effects[tool.Name])
		}
		checkSchema(t, tool)
	}
	// A tool without arguments may be called with none at all.
	if result, err := f.Call(context.Background(), "list", nil); err != nil || result.IsError {
		t.Errorf("list without arguments = %+v, %v", result, err)
	}
}

// checkSchema verifies what every tool schema in this repo promises: an
// object that rejects unknown properties and describes each one it has.
func checkSchema(t *testing.T, tool contract.Tool) {
	t.Helper()
	var schema struct {
		Type                 string   `json:"type"`
		AdditionalProperties *bool    `json:"additionalProperties"`
		Required             []string `json:"required"`
		Properties           map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatalf("schema of %s is not JSON: %v", tool.Name, err)
	}
	if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Errorf("schema of %s must be an object with additionalProperties false", tool.Name)
	}
	for name, property := range schema.Properties {
		if property.Description == "" {
			t.Errorf("%s.%s has no description", tool.Name, name)
		}
	}
	for _, name := range schema.Required {
		if _, ok := schema.Properties[name]; !ok {
			t.Errorf("%s requires %q, which is not a property", tool.Name, name)
		}
	}
	if tool.Description == "" {
		t.Errorf("tool %s has no description", tool.Name)
	}
}
