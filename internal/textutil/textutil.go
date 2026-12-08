// Package textutil holds the small text handling every package shares:
// turning free text into search words, building safe FTS5 queries from
// them, and keeping text short for a line, a message or a model.
package textutil

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Words splits free text into the words a keyword index sees: runs of
// letters and digits. Punctuation and symbols separate words and are dropped.
func Words(text string) []string {
	candidates := strings.FieldsFunc(text, func(r rune) bool { return !isWordRune(r) })
	words := candidates[:0]
	for _, candidate := range candidates {
		// A run of bare combining marks holds nothing to search for.
		if strings.IndexFunc(candidate, isLetterOrDigit) >= 0 {
			words = append(words, candidate)
		}
	}
	return words
}

func isLetterOrDigit(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

// isWordRune also accepts combining marks, so that a decomposed "ț"
// (t followed by a comma-below mark) does not split its word in two.
func isWordRune(r rune) bool { return isLetterOrDigit(r) || unicode.Is(unicode.Mn, r) }

// HasWords reports whether text holds at least one letter or digit.
func HasWords(text string) bool { return strings.IndexFunc(text, isLetterOrDigit) >= 0 }

// MatchAll returns an FTS5 query matching rows that hold every word of text.
// It returns "" when text has no words, and the caller must then skip the
// search: FTS5 rejects an empty query.
//
// Each word is quoted, so nothing the user typed (AND, NEAR, *, -, quotes,
// column filters) is read as query syntax. The last word also matches as a
// prefix, which makes a half-typed or inflected word find its line.
func MatchAll(text string) string { return matchQuery(text, " ") }

// MatchAny is MatchAll for rows that hold at least one of the words. Ranked
// by relevance, it is the fallback when no row holds all of them.
func MatchAny(text string) string { return matchQuery(text, " OR ") }

func matchQuery(text, operator string) string {
	words := distinctWords(text)
	if len(words) == 0 {
		return ""
	}
	terms := make([]string, len(words))
	for i, word := range words {
		terms[i] = `"` + word + `"`
	}
	terms[len(terms)-1] += "*"
	return strings.Join(terms, operator)
}

func distinctWords(text string) []string {
	seen := map[string]bool{}
	var words []string
	for _, word := range Words(text) {
		key := Fold(word)
		if seen[key] {
			continue
		}
		seen[key] = true
		words = append(words, word)
	}
	return words
}

// Fold lower-cases text and strips the diacritics of Latin letters, so that
// "Résumé" and "resume" compare equal. It maps rune for rune: a position
// counted in runes means the same in the folded text and in the original.
func Fold(text string) string {
	return strings.Map(func(r rune) rune {
		r = unicode.ToLower(r)
		if plain, ok := undecorated[r]; ok {
			return plain
		}
		return r
	}, text)
}

// undecorated maps lower-case Latin letters with a diacritic to their base
// letter. The standard library has no Unicode decomposition tables, so the
// letters of Latin-1 and Latin Extended-A are listed here, plus the comma-below
// forms ș and ț (U+0219, U+021B).
var undecorated = baseLetters(map[rune]string{
	'a': "àáâãäåāăą",
	'c': "çćĉċč",
	'd': "ď",
	'e': "èéêëēĕėęě",
	'g': "ĝğġģ",
	'h': "ĥ",
	'i': "ìíîïĩīĭį",
	'j': "ĵ",
	'k': "ķ",
	'l': "ĺļľ",
	'n': "ñńņň",
	'o': "òóôõöōŏő",
	'r': "ŕŗř",
	's': "śŝşšș",
	't': "ţťț",
	'u': "ùúûüũūŭůűų",
	'w': "ŵ",
	'y': "ýÿŷ",
	'z': "źżž",
})

func baseLetters(variants map[rune]string) map[rune]rune {
	table := map[rune]rune{}
	for base, decorated := range variants {
		for _, r := range decorated {
			table[r] = base
		}
	}
	return table
}

// Flatten puts text on one line: every run of whitespace, line breaks
// included, becomes a single space.
func Flatten(text string) string { return strings.Join(strings.Fields(text), " ") }

// Clip shortens text to at most limit characters, ending it with "…" when
// something was cut.
func Clip(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit-1]) + "…"
}

// FirstLine returns the first line of text, trimmed, and clipped to limit
// characters when limit is positive.
func FirstLine(text string, limit int) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.TrimSpace(line)
	if limit > 0 {
		return Clip(line, limit)
	}
	return line
}

// FirstSentence returns the first sentence of text's first line, whole:
// a tool's description in a few words.
func FirstSentence(text string) string {
	line := FirstLine(text, 0)
	if end := strings.Index(line, ". "); end >= 0 {
		line = line[:end+1]
	}
	return line
}

// OneLine puts text on one line and clips it to limit characters.
func OneLine(text string, limit int) string { return Clip(Flatten(text), limit) }

// ClipAtWord shortens text to at most limit characters, "…" included,
// ending at the last whole word that fits (inside a word only when there
// is none); a limit of 0 keeps it whole.
func ClipAtWord(text string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(text) <= limit {
		return text
	}
	cut := string([]rune(text)[:limit-1])
	if space := strings.LastIndexByte(cut, ' '); space > 0 {
		cut = cut[:space]
	}
	return strings.TrimRight(cut, " ,;:.") + "…"
}

// Or returns text, or fallback when text is blank.
func Or(text, fallback string) string {
	if strings.TrimSpace(text) == "" {
		return fallback
	}
	return text
}

// Quoted reports whether quote is found in one of the texts. Only
// whitespace and quotation marks are normalised: a model may join or break
// lines when it quotes, and swap a straight quote or apostrophe for a
// curly one, but every word must be there as written. An empty quote is
// found nowhere.
func Quoted(quote string, texts []string) bool {
	quote = Normalised(quote)
	if quote == "" {
		return false
	}
	for _, text := range texts {
		if strings.Contains(Normalised(text), quote) {
			return true
		}
	}
	return false
}

// Normalised turns every run of whitespace into one space and every
// quotation mark or apostrophe into a straight double quote.
func Normalised(text string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(quoteMarks, r) {
			return '"'
		}
		return r
	}, strings.Join(strings.Fields(text), " "))
}

// quoteMarks are the marks a model may write for one another when it
// copies text: straight and curly quotes and apostrophes, low and reversed
// ones, primes, the modifier apostrophe and guillemets.
const quoteMarks = "\"'\u2018\u2019\u201A\u201B\u201C\u201D\u201E\u201F\u2032\u2033\u02BC\u00AB\u00BB\u2039\u203A"
