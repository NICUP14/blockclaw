package library

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"blockclaw/internal/textutil"
)

// pathSeparator joins the headings of a heading path.
const pathSeparator = " > "

// section is one indexed piece of a document: a heading with the text that
// follows it up to the next heading, or one part of that when it is too long
// to be read at once.
type section struct {
	// Level is the heading level, 1 to 6, or 0 for text that stands under
	// no heading (the start of a document, or a document without headings).
	Level int
	// Heading is the heading text. Level-0 sections are named after the
	// document.
	Heading string
	// Path is the heading with its ancestors: "Chapter 3 > 3.2 Foundations".
	// The parts of a split section share it.
	Path string
	// Part and Parts say which piece of a split section this is, counted
	// from 1. Parts is 1 for a section that was not split.
	Part, Parts int
	// Body is the text, starting with the heading line in a first part.
	Body string
}

// Title is the heading, with the part when the section was split:
// "3.2 Foundations (part 2 of 3)".
func (s section) Title() string { return s.Heading + s.partSuffix() }

// Label is the heading path, with the part when the section was split.
func (s section) Label() string { return s.Path + s.partSuffix() }

func (s section) partSuffix() string {
	if s.Parts <= 1 {
		return ""
	}
	return fmt.Sprintf(" (part %d of %d)", s.Part, s.Parts)
}

// split cuts a document's markdown into sections, in document order. The
// position of a section in the result, counted from 1, is its ordinal.
func split(document, markdown string, sectionChars, headingChars int) []section {
	var sections []section
	for _, block := range headingBlocks(document, normalizeText(markdown), headingChars) {
		parts := splitLong(block.Body, sectionChars)
		for i, part := range parts {
			piece := block
			piece.Part, piece.Parts, piece.Body = i+1, len(parts), part
			sections = append(sections, piece)
		}
	}
	return sections
}

// normalizeText removes what differs between otherwise equal files: a
// UTF-8 byte order mark and Windows or old Mac line endings.
func normalizeText(text string) string {
	text = strings.TrimPrefix(text, "\uFEFF")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.ReplaceAll(text, "\r", "\n")
}

// headingBlocks cuts the text at its headings. Each block runs from one
// heading to the line before the next heading of any level; text before the
// first heading forms a block named after the document. Blocks carry no
// part numbers yet.
func headingBlocks(document, text string, headingChars int) []section {
	var blocks []section
	current := section{Heading: document, Path: document}
	var lines []string
	closeBlock := func() {
		// Leading spaces can be an indented code block; only whole blank
		// lines are dropped from the start.
		body := strings.TrimRight(strings.TrimLeft(strings.Join(lines, "\n"), "\n"), " \t\n")
		lines = nil
		// Only the opening block can be empty: when the document starts
		// with a heading. Every other block holds at least its heading.
		if strings.TrimSpace(body) == "" {
			return
		}
		current.Body = body
		blocks = append(blocks, current)
	}

	var fence codeFence
	var ancestors headingStack
	for line := range strings.SplitSeq(text, "\n") {
		if inCode := fence.observe(line); !inCode {
			if level, heading, ok := parseHeading(line, headingChars); ok {
				closeBlock()
				current = section{Level: level, Heading: heading, Path: ancestors.enter(level, heading)}
			}
		}
		lines = append(lines, line)
	}
	closeBlock()
	return blocks
}

// headingStack tracks the chain of headings the current position is under.
type headingStack []section

// enter records a heading and returns its path. Headings of the same or a
// deeper level end where the new one starts, so they leave the chain first.
func (s *headingStack) enter(level int, heading string) string {
	for len(*s) > 0 && (*s)[len(*s)-1].Level >= level {
		*s = (*s)[:len(*s)-1]
	}
	*s = append(*s, section{Level: level, Heading: heading})
	names := make([]string, len(*s))
	for i, ancestor := range *s {
		names[i] = ancestor.Heading
	}
	return strings.Join(names, pathSeparator)
}

// codeFence follows fenced code blocks (``` or ~~~) through a document, so
// that a "# comment" inside a shell listing is not taken for a heading.
type codeFence struct {
	marker byte // '`' or '~' while inside a block, 0 outside
	length int  // length of the opening fence
}

// observe is called with every line in order and reports whether the line
// belongs to a code block, fence lines included.
func (f *codeFence) observe(line string) (inCode bool) {
	marker, length, rest, isFence := parseFence(line)
	if f.marker == 0 {
		// An opening backtick fence may name a language but cannot hold
		// further backticks: that would be inline code, not a fence.
		if !isFence || (marker == '`' && strings.Contains(rest, "`")) {
			return false
		}
		f.marker, f.length = marker, length
		return true
	}
	// Only a bare fence of the same kind, at least as long, closes a block.
	if isFence && marker == f.marker && length >= f.length && strings.TrimSpace(rest) == "" {
		f.marker = 0
	}
	return true
}

// parseFence recognises a line that starts with three or more backticks or
// tildes after at most three spaces. rest is what follows the fence.
func parseFence(line string) (marker byte, length int, rest string, ok bool) {
	text, ok := withoutIndent(line)
	if !ok || text == "" || (text[0] != '`' && text[0] != '~') {
		return 0, 0, "", false
	}
	marker = text[0]
	rest = strings.TrimLeft(text, string(marker))
	length = len(text) - len(rest)
	return marker, length, rest, length >= 3
}

// withoutIndent strips the up to three spaces that may precede a markdown
// block. With four or more the line is an indented code block instead.
func withoutIndent(line string) (text string, ok bool) {
	text = strings.TrimLeft(line, " ")
	return text, len(line)-len(text) <= 3
}

// parseHeading recognises an ATX heading: one to six '#', then a space or
// the end of the line. "#hashtag" and "####### seven" are ordinary text.
func parseHeading(line string, headingChars int) (level int, heading string, ok bool) {
	text, ok := withoutIndent(line)
	if !ok {
		return 0, "", false
	}
	rest := strings.TrimLeft(text, "#")
	level = len(text) - len(rest)
	if level < 1 || level > 6 || (rest != "" && rest[0] != ' ' && rest[0] != '\t') {
		return 0, "", false
	}
	return level, cleanHeading(rest, headingChars), true
}

// closingHashes matches the optional "##" some authors put after a heading.
var closingHashes = regexp.MustCompile(`(^|[ \t])#+[ \t]*$`)

// cleanHeading turns the raw text of a heading line into a title.
func cleanHeading(raw string, headingChars int) string {
	heading := strings.TrimSpace(closingHashes.ReplaceAllString(raw, ""))
	// PDF converters like to make headings bold as well: "# **1. Scope**".
	for _, wrapper := range []string{"**", "__", "*", "_"} {
		if len(heading) <= 2*len(wrapper) || !strings.HasPrefix(heading, wrapper) || !strings.HasSuffix(heading, wrapper) {
			continue
		}
		// "*a* and *b*" also starts and ends with the marker; only a
		// heading emphasised as a whole is unwrapped.
		if inner := heading[len(wrapper) : len(heading)-len(wrapper)]; !strings.Contains(inner, wrapper) {
			heading = strings.TrimSpace(inner)
		}
		break
	}
	if heading == "" {
		return "(untitled)"
	}
	return textutil.Clip(textutil.Flatten(heading), headingChars)
}

// blankLines matches the gap between two paragraphs, with the spaces that
// trail the first one.
var blankLines = regexp.MustCompile(`[ \t]*\n(?:[ \t]*\n)+`)

// splitLong cuts text into consecutive parts of at most limit characters.
// It cuts between paragraphs where it can, between lines where a paragraph
// alone is too long (a big table), and inside a line only when a single
// line exceeds the limit. Text within the limit comes back as one part.
func splitLong(text string, limit int) []string {
	if utf8.RuneCountInString(text) <= limit {
		return []string{text}
	}
	cutLine := func(line string) []string { return hardCut(line, limit) }
	cutParagraph := func(paragraph string) []string {
		return pack(strings.Split(paragraph, "\n"), "\n", limit, cutLine)
	}
	return pack(blankLines.Split(text, -1), "\n\n", limit, cutParagraph)
}

// pack fills parts greedily with whole units, joined by separator, never
// exceeding limit characters. A unit that is too long on its own is handed
// to breakUp; its last piece stays open so following units can join it.
func pack(units []string, separator string, limit int, breakUp func(string) []string) []string {
	var parts []string
	var open strings.Builder
	openChars := 0
	closePart := func() {
		if openChars > 0 {
			parts = append(parts, open.String())
		}
		open.Reset()
		openChars = 0
	}
	separatorChars := utf8.RuneCountInString(separator)

	for _, unit := range units {
		unitChars := utf8.RuneCountInString(unit)
		if unitChars == 0 && openChars == 0 {
			continue // a part does not start with an empty line
		}
		if unitChars > limit {
			closePart()
			pieces := breakUp(unit)
			parts = append(parts, pieces[:len(pieces)-1]...)
			unit = pieces[len(pieces)-1]
			unitChars = utf8.RuneCountInString(unit)
		}
		if openChars > 0 && openChars+separatorChars+unitChars > limit {
			closePart()
		}
		if openChars > 0 {
			open.WriteString(separator)
			openChars += separatorChars
		}
		open.WriteString(unit)
		openChars += unitChars
	}
	closePart()
	return parts
}

// hardCut cuts one long line into pieces of at most limit characters,
// never inside a character.
func hardCut(line string, limit int) []string {
	runes := []rune(line)
	var pieces []string
	for len(runes) > limit {
		pieces = append(pieces, string(runes[:limit]))
		runes = runes[limit:]
	}
	return append(pieces, string(runes))
}
