package telegram

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The kernel writes every message in one small markdown subset: **bold**,
// *italic* or _italic_, `code`, fenced code blocks, [text](url) links and
// "- item" lists. This file turns that subset into what a channel can show.
//
// It is a deliberately small scanner, not a markdown implementation. Three
// choices keep its output predictable on text a model wrote in a hurry:
//
//   - Inline markup never crosses a line break, so one stray "*" cannot
//     italicise the rest of a message.
//   - Markup that is not closed stays in the text as written.
//   - Every construct is rendered from the inside out as one balanced piece,
//     so the HTML can never contain a tag without its partner.

// toHTML renders the neutral subset as the HTML dialect that Telegram and
// Matrix both accept: <b>, <i>, <code>, <pre>, <a href>. Everything else is
// escaped. Lists become lines starting with "• " (or keep "1. "), because
// Telegram has no list tags.
//
// Lines stay separated by "\n". Only http, https, mailto and tg links become
// <a>; any other target is written out as "text (url)". A heading ("# x")
// becomes a bold line, since the subset has no headings.
func toHTML(text string) string { return render(text, asHTML) }

// toPlain strips the markup, for channels with no formatting at all. Links
// are written as "text (url)" and list items start with "• ".
func toPlain(text string) string { return render(text, asPlain) }

// dialect is the output being written.
type dialect int

const (
	asHTML dialect = iota
	asPlain
)

var (
	escapeText = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	escapeAttr = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
)

// text writes characters that carry no markup.
func (d dialect) text(s string) string {
	if d == asHTML {
		return escapeText.Replace(s)
	}
	return s
}

// wrap puts already rendered content inside a tag.
func (d dialect) wrap(tag, inner string) string {
	if d == asHTML {
		return "<" + tag + ">" + inner + "</" + tag + ">"
	}
	return inner
}

// code writes an inline code span.
func (d dialect) code(body string) string { return d.wrap("code", d.text(body)) }

// block writes a fenced code block. The language goes into the class that
// Telegram and Matrix both read for syntax highlighting.
func (d dialect) block(lang, body string) string {
	if d == asHTML && lang != "" {
		return `<pre><code class="language-` + lang + `">` + d.text(body) + "</code></pre>"
	}
	return d.wrap("pre", d.text(body))
}

// link writes a link whose label is already rendered. A target that cannot
// be a real link is spelled out after the label instead of being dropped.
func (d dialect) link(label, rendered, target string) string {
	if d == asHTML && linkable(target) {
		return `<a href="` + escapeAttr.Replace(target) + `">` + rendered + "</a>"
	}
	if strings.TrimSpace(label) == target {
		return d.text(target)
	}
	return rendered + " (" + d.text(target) + ")"
}

// linkable reports whether a link target uses a scheme a chat client may
// open. Anything else (javascript:, file:, a relative path) is not made
// clickable.
func linkable(target string) bool {
	scheme, _, found := strings.Cut(target, ":")
	if !found {
		return false
	}
	switch strings.ToLower(scheme) {
	case "http", "https", "mailto", "tg":
		return true
	}
	return false
}

// --- blocks: code fences, headings, list items ------------------------------

// render walks the text line by line. Fenced code blocks are lifted out
// whole; every other line is rendered on its own.
func render(text string, d dialect) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		ticks, lang, ok := openingFence(lines[i])
		if !ok {
			out = append(out, d.line(lines[i]))
			continue
		}
		// A fence that is never closed runs to the end of the text, as in
		// CommonMark: a message cut off mid-block still shows as code.
		end := i + 1
		for end < len(lines) && !closingFence(lines[end], ticks) {
			end++
		}
		out = append(out, d.block(lang, strings.Join(lines[i+1:end], "\n")))
		i = end
	}
	return strings.Join(out, "\n")
}

// openingFence reports whether a line starts a code block, how many
// backticks its fence has and which language it names.
func openingFence(line string) (ticks int, lang string, ok bool) {
	body := strings.TrimLeft(line, " \t")
	if !strings.HasPrefix(body, "```") {
		return 0, "", false
	}
	ticks = runLength(body, 0)
	info := strings.TrimSpace(body[ticks:])
	// "```code```" on one line is an inline code span, not a fence.
	if strings.Contains(info, "`") {
		return 0, "", false
	}
	return ticks, language(info), true
}

// closingFence reports whether a line ends a block opened with the given
// number of backticks.
func closingFence(line string, ticks int) bool {
	body := strings.TrimSpace(line)
	return len(body) >= ticks && strings.Trim(body, "`") == ""
}

// language returns the language named after an opening fence, or "" when it
// is not a plain word: it ends up inside an HTML attribute.
func language(info string) string {
	name, _, _ := strings.Cut(info, " ")
	for _, r := range name {
		plain := r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("+-_#.", r))
		if !plain {
			return ""
		}
	}
	return name
}

// line renders one line outside a code block. An ordered item ("1. x")
// needs nothing special: it is already the plain text every channel shows.
func (d dialect) line(line string) string {
	if title, ok := heading(line); ok {
		return d.wrap("b", d.inline(title, style{bold: true}))
	}
	body := strings.TrimLeft(line, " \t")
	indent := line[:len(line)-len(body)]
	if item, ok := bullet(body); ok {
		return indent + "• " + d.inline(item, style{})
	}
	return indent + d.inline(body, style{})
}

// heading returns the title of a "# title" line.
func heading(line string) (title string, ok bool) {
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || level == len(line) || !isBlank(line[level]) {
		return "", false
	}
	title = strings.TrimSpace(line[level:])
	return title, title != ""
}

// bullet returns the content of a "- item" or "* item" line.
func bullet(body string) (item string, ok bool) {
	if len(body) < 2 || (body[0] != '-' && body[0] != '*') || !isBlank(body[1]) {
		return "", false
	}
	return strings.TrimLeft(body[2:], " \t"), true
}

func isBlank(c byte) bool { return c == ' ' || c == '\t' }

// --- inline: emphasis, code spans, links -------------------------------------

const (
	// escapable are the characters a backslash turns into plain text. They
	// are only the ones that mean something in the subset, so a backslash
	// anywhere else (a Windows path, a regular expression) is left alone.
	escapable = "\\`*_[]"

	// maxNesting bounds how deep emphasis and link labels may nest. Real
	// messages use two or three levels; the bound keeps hostile input from
	// costing more than a few passes over the line.
	maxNesting = 8

	// maxLabel and maxTarget bound the search for the end of a link, for
	// the same reason.
	maxLabel  = 1000
	maxTarget = 2000
)

// style is what already surrounds the text being rendered. It stops a tag
// from being opened inside itself and counts the nesting depth.
type style struct {
	bold, italic, link bool
	depth              int
}

// scanner renders the inline markup of one piece of text.
type scanner struct {
	src string
	d   dialect
	// unclosed remembers delimiters known to have no partner further on,
	// so that a line full of stray asterisks is scanned once, not once per
	// asterisk.
	unclosed map[string]bool
}

// inline renders the inline markup of src.
func (d dialect) inline(src string, st style) string {
	s := scanner{src: src, d: d}
	return s.render(st)
}

// render writes the scanner's text: plain characters as they are, and each
// construct that starts along the way as one finished piece.
func (s *scanner) render(st style) string {
	var out strings.Builder
	plainFrom := 0
	for i := 0; i < len(s.src); {
		piece, end := s.construct(i, st)
		if end == i {
			i++
			continue
		}
		out.WriteString(s.d.text(s.src[plainFrom:i]))
		out.WriteString(piece)
		i, plainFrom = end, end
	}
	out.WriteString(s.d.text(s.src[plainFrom:]))
	return out.String()
}

// construct renders the markup that starts at i and returns where it ends.
// It returns end == i when the character at i is ordinary text.
func (s *scanner) construct(i int, st style) (rendered string, end int) {
	if c := s.src[i]; c == '*' || c == '_' {
		return s.emphasis(i, st)
	}
	return s.atom(i, st)
}

// atom renders a construct that emphasis cannot reach into: an escaped
// character, a code span, a link or a bare URL. Like construct, it returns
// end == i when nothing of the kind starts at i.
func (s *scanner) atom(i int, st style) (rendered string, end int) {
	switch s.src[i] {
	case '\\':
		if i+1 < len(s.src) && strings.IndexByte(escapable, s.src[i+1]) >= 0 {
			return s.d.text(s.src[i+1 : i+2]), i + 2
		}
	case '`':
		body, end, ok := s.codeSpan(i)
		if !ok {
			return s.d.text(s.src[i:end]), end
		}
		return s.d.code(body), end
	case '[':
		if st.link || st.depth >= maxNesting {
			break
		}
		if label, target, end, ok := s.link(i); ok {
			inside := st
			inside.link, inside.depth = true, st.depth+1
			return s.d.link(label, s.d.inline(label, inside), target), end
		}
	case 'h':
		if end := s.bareURL(i); end > i {
			return s.d.text(s.src[i:end]), end
		}
	}
	return "", i
}

// codeSpan parses `code` at i: a run of backticks, closed by the next run of
// the same length. When there is none, end is just past the opening run,
// which is then ordinary text.
func (s *scanner) codeSpan(i int) (body string, end int, ok bool) {
	ticks := runLength(s.src, i)
	fence := s.src[i : i+ticks]
	if s.unclosed[fence] {
		return "", i + ticks, false
	}
	for j := i + ticks; j < len(s.src); {
		if s.src[j] != '`' {
			j++
			continue
		}
		run := runLength(s.src, j)
		if run == ticks {
			return trimCodePadding(s.src[i+ticks : j]), j + run, true
		}
		j += run
	}
	s.markUnclosed(fence)
	return "", i + ticks, false
}

// trimCodePadding drops the one space on each side that lets a code span
// start or end with a backtick: two backticks, a space, the code, a space,
// two backticks.
func trimCodePadding(body string) string {
	padded := len(body) >= 2 && body[0] == ' ' && body[len(body)-1] == ' '
	if padded && strings.TrimSpace(body) != "" {
		return body[1 : len(body)-1]
	}
	return body
}

// link parses "[label](target)" at i.
func (s *scanner) link(i int) (label, target string, end int, ok bool) {
	labelEnd := matchingBracket(s.src, i, maxLabel)
	if labelEnd < 0 || labelEnd+1 >= len(s.src) || s.src[labelEnd+1] != '(' {
		return "", "", i, false
	}
	targetEnd := matchingBracket(s.src, labelEnd+1, maxTarget)
	if targetEnd < 0 {
		return "", "", i, false
	}
	label = s.src[i+1 : labelEnd]
	target = strings.TrimSpace(s.src[labelEnd+2 : targetEnd])
	if strings.TrimSpace(label) == "" || target == "" || strings.ContainsAny(target, " \t") {
		return "", "", i, false
	}
	return label, target, targetEnd + 1, true
}

// matchingBracket returns the index of the bracket that closes the one at
// open, or -1 when there is none within limit bytes. Nested pairs are
// allowed, so a URL may contain "(parentheses)".
func matchingBracket(src string, open, limit int) int {
	opener, closer := src[open], byte(']')
	if opener == '(' {
		closer = ')'
	}
	depth := 0
	for j := open; j < len(src) && j-open <= limit; j++ {
		switch src[j] {
		case '\\':
			j++
		case opener:
			depth++
		case closer:
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// bareURL returns the end of a URL written out at i without link markup, or
// i when there is none. The URL is copied through untouched: the underscores
// and asterisks inside it are part of the address, not emphasis. Trailing
// punctuation is left outside, so "**https://example.com**" is still bold.
func (s *scanner) bareURL(i int) int {
	rest := s.src[i:]
	if !strings.HasPrefix(rest, "http://") && !strings.HasPrefix(rest, "https://") {
		return i
	}
	if before, _ := utf8.DecodeLastRuneInString(s.src[:i]); isWord(before) {
		return i
	}
	end := strings.IndexAny(rest, " \t<>\"")
	if end < 0 {
		end = len(rest)
	}
	return i + len(strings.TrimRight(rest[:end], "*_.,;:!?)]'"))
}

// emphasis renders *italic*, _italic_ or **bold** starting at the run of
// delimiters at i. A run that opens nothing is returned as ordinary text.
func (s *scanner) emphasis(i int, st style) (rendered string, end int) {
	run := runLength(s.src, i)
	if !s.opens(i, run) || st.depth >= maxNesting {
		return s.d.text(s.src[i : i+run]), i + run
	}
	// Two or more asterisks open bold; opens has already refused a longer
	// run of underscores.
	width := 1
	if run >= 2 {
		width = 2
	}
	closer := s.closer(i+width, s.src[i], width, st)
	if closer < 0 {
		// Only one delimiter becomes text. What is left of the run gets
		// its own try, so "**a*" still ends in an italic a.
		return s.d.text(s.src[i : i+1]), i + 1
	}

	inside, tag, redundant := st, "i", st.italic
	inside.italic = true
	if width == 2 {
		tag, redundant = "b", st.bold
		inside.italic, inside.bold = st.italic, true
	}
	inside.depth++
	inner := s.d.inline(s.src[i+width:closer], inside)
	if redundant {
		return inner, closer + width
	}
	return s.d.wrap(tag, inner), closer + width
}

// opens reports whether the run of delimiters at i can start emphasis: it
// must be followed by text and must not sit inside a word. For underscores
// that keeps snake_case and file_names.txt intact; for asterisks it keeps
// arithmetic such as 2*3*4 intact.
func (s *scanner) opens(i, run int) bool {
	after, size := utf8.DecodeRuneInString(s.src[i+run:])
	if size == 0 || unicode.IsSpace(after) {
		return false
	}
	before, _ := utf8.DecodeLastRuneInString(s.src[:i])
	if s.src[i] == '_' {
		// "__" is not part of the subset, which leaves __init__ alone.
		return run == 1 && !isWord(before)
	}
	// Only ASCII counts as "inside a word" here: scripts written without
	// spaces put emphasis directly against the neighbouring characters.
	return before >= utf8.RuneSelf || !isWord(before)
}

// closer finds the delimiter that ends emphasis whose content starts at
// start, and returns its index or -1. Code spans, links and URLs on the way
// are stepped over whole, because a delimiter inside them is not markup.
func (s *scanner) closer(start int, delimiter byte, width int, st style) int {
	key := s.src[start-width : start]
	if s.unclosed[key] {
		return -1
	}
	for j := start; j < len(s.src); {
		if s.src[j] != delimiter {
			_, end := s.atom(j, st)
			j = max(end, j+1)
			continue
		}
		run := runLength(s.src, j)
		if j > start && s.closes(j, run, width) {
			// A longer run closes with its last characters, so that the
			// italic inside "**bold *both***" is closed first.
			return j + run - width
		}
		j += run
	}
	s.markUnclosed(key)
	return -1
}

// closes reports whether the run of delimiters at j can end emphasis opened
// with width delimiters: it must directly follow text and, for an
// underscore, must not sit inside a word.
func (s *scanner) closes(j, run, width int) bool {
	before, _ := utf8.DecodeLastRuneInString(s.src[:j])
	if unicode.IsSpace(before) {
		return false
	}
	if s.src[j] == '_' {
		after, _ := utf8.DecodeRuneInString(s.src[j+run:])
		return run == 1 && !isWord(after)
	}
	if width == 2 {
		return run >= 2
	}
	// A run of exactly two is a bold delimiter of its own, never the end
	// of an italic.
	return run != 2
}

func (s *scanner) markUnclosed(delimiter string) {
	if s.unclosed == nil {
		s.unclosed = map[string]bool{}
	}
	s.unclosed[delimiter] = true
}

// runLength counts how many times the byte at i repeats from there on.
func runLength(s string, i int) int {
	n := 1
	for i+n < len(s) && s[i+n] == s[i] {
		n++
	}
	return n
}

// isWord reports whether r is a letter or a digit.
func isWord(r rune) bool {
	return r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsDigit(r))
}
