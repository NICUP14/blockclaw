package library

import (
	"fmt"
	"strings"
	"testing"
)

// brief renders sections as "level|path|part/parts|first line of the body",
// which is enough to compare a split against what was expected.
func brief(sections []section) []string {
	var out []string
	for _, s := range sections {
		firstLine, _, _ := strings.Cut(s.Body, "\n")
		out = append(out, fmt.Sprintf("%d|%s|%d/%d|%s", s.Level, s.Path, s.Part, s.Parts, firstLine))
	}
	return out
}

func assertSections(t *testing.T, got []section, want ...string) {
	t.Helper()
	if g := brief(got); strings.Join(g, "\n") != strings.Join(want, "\n") {
		t.Errorf("sections =\n  %s\nwant\n  %s", strings.Join(g, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestSplitAtHeadingsWithPaths(t *testing.T) {
	markdown := strings.Join([]string{
		"Issued by the county council.",
		"",
		"# Permit",
		"General terms.",
		"## 1. Scope",
		"Scope text.",
		"### 1.1 Limits",
		"Limits text.",
		"## 2. Fees",
		"#### 2.0.0.1 Deep",
		"Deep text.",
		"# Annex",
		"Annex text.",
	}, "\n")

	got := splitDoc("permit.md", markdown)
	assertSections(t, got,
		"0|permit.md|1/1|Issued by the county council.",
		"1|Permit|1/1|# Permit",
		"2|Permit > 1. Scope|1/1|## 1. Scope",
		"3|Permit > 1. Scope > 1.1 Limits|1/1|### 1.1 Limits",
		// A heading of the same level replaces its sibling in the path.
		"2|Permit > 2. Fees|1/1|## 2. Fees",
		// Levels may be skipped; the path follows the nesting, not the numbers.
		"4|Permit > 2. Fees > 2.0.0.1 Deep|1/1|#### 2.0.0.1 Deep",
		// A higher heading leaves all the deeper ones behind.
		"1|Annex|1/1|# Annex",
	)
	if got[0].Heading != "permit.md" {
		t.Errorf("text before the first heading is titled %q, want the document name", got[0].Heading)
	}
	if got[2].Body != "## 1. Scope\nScope text." {
		t.Errorf("a section is its heading and the text up to the next heading; got %q", got[2].Body)
	}
	// A heading directly followed by another is still a section of its own.
	if got[4].Body != "## 2. Fees" {
		t.Errorf("section of a heading without text = %q", got[4].Body)
	}
}

func TestSplitRecognisesOnlyRealHeadings(t *testing.T) {
	cases := []struct {
		line    string
		level   int // 0: not a heading
		heading string
	}{
		{"# Title", 1, "Title"},
		{"###### Six", 6, "Six"},
		{"####### Seven", 0, ""},
		{"#hashtag", 0, ""},
		{"#5 is the answer", 0, ""},
		{"   ## Three spaces", 2, "Three spaces"},
		{"    ## Four spaces is code", 0, ""},
		{"\t# Tab is code", 0, ""},
		{"#\tAfter a tab", 1, "After a tab"},
		{"## Closed ##", 2, "Closed"},
		{"## Closed with more ####   ", 2, "Closed with more"},
		{"# C#", 1, "C#"},
		{"# Issue #12", 1, "Issue #12"},
		{"#", 1, "(untitled)"},
		{"## ##", 2, "(untitled)"},
		{"# **1. Bold title**", 1, "1. Bold title"},
		{"## __Underlined__", 2, "Underlined"},
		{"## *a* and *b*", 2, "*a* and *b*"},
		{"## Spaced    out   title", 2, "Spaced out title"},
		{"Setext is not ATX", 0, ""},
		{"=====", 0, ""},
		{"text # not a heading", 0, ""},
		{"# " + strings.Repeat("long ", 100), 1, strings.TrimSpace(strings.Repeat("long ", 100))},
	}
	for _, c := range cases {
		level, heading, ok := parseHeading(c.line)
		if ok != (c.level > 0) || (ok && (level != c.level || heading != c.heading)) {
			t.Errorf("parseHeading(%q) = %d, %q, %v; want %d, %q", c.line, level, heading, ok, c.level, c.heading)
		}
	}
}

func TestSplitIgnoresHeadingsInCodeBlocks(t *testing.T) {
	markdown := strings.Join([]string{
		"# Install",
		"```sh",
		"# update first",
		"apt update",
		"```",
		"## Configure",
		"~~~~",
		"# a comment",
		"```",
		"## still code: the fence above is of another kind",
		"~~~",
		"## still code: this fence is shorter than the opening one",
		"~~~~",
		"Inline ``` is no fence, so:",
		"``` not ` a fence",
		"## Verify",
		"````",
		"```",
		"# nested fence, still code",
		"```",
		"````",
		"## Done",
	}, "\n")

	assertSections(t, splitDoc("guide.md", markdown),
		"1|Install|1/1|# Install",
		"2|Install > Configure|1/1|## Configure",
		"2|Install > Verify|1/1|## Verify",
		"2|Install > Done|1/1|## Done",
	)

	// An unclosed fence runs to the end of the document, as in CommonMark.
	assertSections(t, splitDoc("x.md", "# A\n```\n# B\n# C"), "1|A|1/1|# A")
}

func TestSplitHandlesCRLFAndBOM(t *testing.T) {
	markdown := "\uFEFF# Capítulo 1\r\nText.\r\n\r\n## Sección 1.1\r\nMás texto.\r\n"
	got := splitDoc("doc.md", markdown)
	assertSections(t, got,
		"1|Capítulo 1|1/1|# Capítulo 1",
		"2|Capítulo 1 > Sección 1.1|1/1|## Sección 1.1",
	)
	for _, s := range got {
		if strings.ContainsAny(s.Body, "\r\uFEFF") {
			t.Errorf("section %q kept a carriage return or the byte order mark", s.Body)
		}
	}
	// Old Mac line endings split lines too.
	assertSections(t, splitDoc("doc.md", "# A\rtext\r# B"), "1|A|1/1|# A", "1|B|1/1|# B")
}

func TestSplitOfDocumentsWithoutContent(t *testing.T) {
	for _, markdown := range []string{"", "\n\n", "  \r\n\t\n", "\uFEFF"} {
		if got := splitDoc("empty.md", markdown); len(got) != 0 {
			t.Errorf("split(%q) = %v, want no sections", markdown, brief(got))
		}
	}
	// Blank lines before the first heading do not make a section.
	assertSections(t, splitDoc("x.md", "\n\n# Only\ntext"), "1|Only|1/1|# Only")
}

// A section is everything under its heading, however long: nothing cuts
// it into parts, and a document without headings is one section.
func TestASectionIsWholeHoweverLong(t *testing.T) {
	paragraph := strings.Repeat("Lorem ipsum dolor sit amet. ", 50) // 1400 characters
	var body strings.Builder
	body.WriteString("## 3.2 Cimentación\n\n")
	for i := range 10 {
		fmt.Fprintf(&body, "P%d %s\n\n", i, paragraph)
	}
	got := splitDoc("deviz.md", "# Cap. 3\nintro\n"+body.String()+"## 3.3 Next\nshort")
	assertSections(t, got,
		"1|Cap. 3|1/1|# Cap. 3",
		"2|Cap. 3 > 3.2 Cimentación|1/1|## 3.2 Cimentación",
		"2|Cap. 3 > 3.3 Next|1/1|## 3.3 Next",
	)
	if !strings.Contains(got[1].Body, "P9 ") || got[1].Label() != "Cap. 3 > 3.2 Cimentación" {
		t.Errorf("the long section is not whole: %q", got[1].Label())
	}

	var table strings.Builder
	for i := range 400 {
		fmt.Fprintf(&table, "| %d | Tubo de acero galvanizado, unión roscada en obra | m | %d,50 |\n", i, i*3)
	}
	if flat := splitDoc("lista.txt", table.String()); len(flat) != 1 || flat[0].Title() != "lista.txt" {
		t.Errorf("a document without headings gave %d sections", len(flat))
	}
}

// withoutSpace removes all whitespace, to compare what sections hold with
// the text they were cut from.
func withoutSpace(text string) string {
	return strings.Join(strings.Fields(text), "")
}

func bodies(sections []section) string {
	var all strings.Builder
	for _, s := range sections {
		all.WriteString(s.Body + "\n")
	}
	return all.String()
}

func TestSplitLosesNoText(t *testing.T) {
	markdown := "intro áéíóúñ\n\n# One\n\n" + strings.Repeat("word ", 3000) + "\n\n## Two\n```\n# code\n```\n" +
		strings.Repeat("y", 15000) + "\n# Three\r\nend"
	got := splitDoc("doc.md", markdown)
	if withoutSpace(bodies(got)) != withoutSpace(markdown) {
		t.Error("splitting lost or changed text")
	}
}

// splitDoc splits a document at its headings.
func splitDoc(document, markdown string) []section {
	return split(document, markdown)
}
