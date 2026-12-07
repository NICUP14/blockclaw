package library

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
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
		{"# " + strings.Repeat("long ", 100), 1, strings.Repeat("long ", 23) + "long…"},
	}
	for _, c := range cases {
		level, heading, ok := parseHeading(c.line, Defaults().Documents.HeadingChars)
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

func TestLongSectionsAreCutIntoParts(t *testing.T) {
	paragraph := strings.Repeat("Lorem ipsum dolor sit amet. ", 50) // 1400 characters
	var body strings.Builder
	body.WriteString("## 3.2 Cimentación\n\n")
	for i := range 10 {
		fmt.Fprintf(&body, "P%d %s\n\n", i, paragraph)
	}
	markdown := "# Cap. 3\nintro\n" + body.String() + "## 3.3 Next\nshort"

	got := splitDoc("deviz.md", markdown)
	assertSections(t, got,
		"1|Cap. 3|1/1|# Cap. 3",
		"2|Cap. 3 > 3.2 Cimentación|1/3|## 3.2 Cimentación",
		"2|Cap. 3 > 3.2 Cimentación|2/3|P4 "+strings.TrimSpace(paragraph),
		"2|Cap. 3 > 3.2 Cimentación|3/3|P8 "+strings.TrimSpace(paragraph),
		"2|Cap. 3 > 3.3 Next|1/1|## 3.3 Next",
	)
	if title := got[2].Title(); title != "3.2 Cimentación (part 2 of 3)" {
		t.Errorf("Title() of a part = %q", title)
	}
	if label := got[3].Label(); label != "Cap. 3 > 3.2 Cimentación (part 3 of 3)" {
		t.Errorf("Label() of a part = %q", label)
	}
	if got[0].Title() != "Cap. 3" || got[0].Label() != "Cap. 3" {
		t.Errorf("an uncut section is titled %q / %q, want no part suffix", got[0].Title(), got[0].Label())
	}
	assertWithinLimit(t, got)
}

func assertWithinLimit(t *testing.T, sections []section) {
	t.Helper()
	for i, s := range sections {
		if n := utf8.RuneCountInString(s.Body); n > Defaults().Documents.SectionChars || n == 0 {
			t.Errorf("section %d (%s) has %d characters, want 1 to %d", i+1, s.Label(), n, Defaults().Documents.SectionChars)
		}
	}
}

// withoutSpace removes all whitespace, to compare what parts hold with the
// text they were cut from regardless of where the cuts fell.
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

func TestSplitLongChoosesTheGentlestCut(t *testing.T) {
	const limit = 100
	line := func(tag string, length int) string { return tag + strings.Repeat("x", length-len(tag)) }

	cases := []struct {
		name string
		text string
		want []string
	}{
		{
			"short text is one part",
			"one\n\ntwo",
			[]string{"one\n\ntwo"},
		},
		{
			"paragraphs are kept whole and packed together",
			line("A", 40) + "\n\n" + line("B", 40) + "\n\n" + line("C", 40) + "\n \t\n\n" + line("D", 40),
			[]string{line("A", 40) + "\n\n" + line("B", 40), line("C", 40) + "\n\n" + line("D", 40)},
		},
		{
			"a long paragraph is cut between lines",
			line("A", 60) + "\n" + line("B", 60) + "\n" + line("C", 30),
			[]string{line("A", 60), line("B", 60) + "\n" + line("C", 30)},
		},
		{
			"the tail of a cut paragraph is joined by what follows",
			line("A", 60) + "\n" + line("B", 60) + "\n\n" + line("C", 30),
			[]string{line("A", 60), line("B", 60) + "\n\n" + line("C", 30)},
		},
		{
			"a line longer than the limit is cut hard",
			line("A", 250),
			[]string{line("A", 100), strings.Repeat("x", 100), strings.Repeat("x", 50)},
		},
		{
			"a hard cut never lands inside a character",
			strings.Repeat("ñ", 150),
			[]string{strings.Repeat("ñ", 100), strings.Repeat("ñ", 50)},
		},
		{
			"exactly the limit is not cut",
			line("A", 100),
			[]string{line("A", 100)},
		},
	}
	for _, c := range cases {
		got := splitLong(c.text, limit)
		if strings.Join(got, "\x00") != strings.Join(c.want, "\x00") {
			t.Errorf("%s:\n got  %q\n want %q", c.name, got, c.want)
		}
		for _, part := range got {
			if n := utf8.RuneCountInString(part); n > limit {
				t.Errorf("%s: a part has %d characters, over the limit of %d", c.name, n, limit)
			}
		}
		if withoutSpace(strings.Join(got, "\n")) != withoutSpace(c.text) {
			t.Errorf("%s: the parts do not add up to the text", c.name)
		}
	}
}

func TestDocumentWithoutHeadingsIsCutIntoParts(t *testing.T) {
	var text strings.Builder
	for i := range 400 {
		fmt.Fprintf(&text, "| %d | Tubo de acero galvanizado, unión roscada en obra | m | %d,50 |\n", i, i*3)
	}

	got := splitDoc("lista.txt", text.String())
	if len(got) < 4 {
		t.Fatalf("a %d-character document without headings gave %d sections", utf8.RuneCountInString(text.String()), len(got))
	}
	for i, s := range got {
		if s.Level != 0 || s.Path != "lista.txt" || s.Part != i+1 || s.Parts != len(got) {
			t.Errorf("part %d = level %d, path %q, part %d of %d", i+1, s.Level, s.Path, s.Part, s.Parts)
		}
		// A table has no blank lines; it must still be cut between rows.
		if !strings.HasPrefix(s.Body, "| ") || !strings.HasSuffix(s.Body, " |") {
			t.Errorf("part %d was cut inside a table row: %q … %q", i+1, s.Body[:20], s.Body[len(s.Body)-20:])
		}
	}
	if got[1].Title() != fmt.Sprintf("lista.txt (part 2 of %d)", len(got)) {
		t.Errorf("part title = %q", got[1].Title())
	}
	assertWithinLimit(t, got)
	if withoutSpace(bodies(got)) != withoutSpace(text.String()) {
		t.Error("the parts do not add up to the document: text was lost or changed")
	}
}

func TestSplitLosesNoText(t *testing.T) {
	markdown := "intro áéíóúñ\n\n# One\n\n" + strings.Repeat("word ", 3000) + "\n\n## Two\n```\n# code\n```\n" +
		strings.Repeat("y", 15000) + "\n# Three\r\nend"
	got := splitDoc("doc.md", markdown)
	assertWithinLimit(t, got)
	if withoutSpace(bodies(got)) != withoutSpace(markdown) {
		t.Error("splitting lost or changed text")
	}
}

// splitDoc splits with the default settings.
func splitDoc(document, markdown string) []section {
	limits := Defaults().Documents
	return split(document, markdown, limits.SectionChars, limits.HeadingChars)
}
