package textutil

import (
	"strings"
	"testing"
)

func TestWords(t *testing.T) {
	cases := map[string]string{
		"":                             "",
		"  ?!  ":                       "",
		"Hello, world!":                "Hello|world",
		"C25/30 la 1,20 m":             "C25|30|la|1|20|m",
		"maxțo eș păl":                 "maxțo|eș|păl",
		"browser.open(task_12)":        "browser|open|task|12",
		`"quoted" AND -minus col:x*`:   "quoted|AND|minus|col|x",
		"țokă":                       "țokă", // decomposed diacritics stay in their word
		"́ ̦":                          "",       // marks without a letter are not words
		"😀 emoji 中文":                   "emoji|中文",
		"tab\tand\nnewline\x00and nul": "tab|and|newline|and|nul",
	}
	for text, want := range cases {
		if got := strings.Join(Words(text), "|"); got != want {
			t.Errorf("Words(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestMatchQueries(t *testing.T) {
	cases := []struct {
		text     string
		all, any string
	}{
		{"", "", ""},
		{`"*-()^:`, "", ""},
		{"oak", `"oak"*`, `"oak"*`},
		{"oak flooring", `"oak" "flooring"*`, `"oak" OR "flooring"*`},
		// Whatever the user typed is words, never query syntax.
		{`"oak" AND (floor* OR NEAR) -x text:y`, `"oak" "AND" "floor" "OR" "NEAR" "x" "text" "y"*`, `"oak" OR "AND" OR "floor" OR "OR" OR "NEAR" OR "x" OR "text" OR "y"*`},
		// A repeated word, in any case or spelling, is asked for once.
		{"Țokă toka TOKA roof", `"Țokă" "roof"*`, `"Țokă" OR "roof"*`},
	}
	for _, c := range cases {
		if got := MatchAll(c.text); got != c.all {
			t.Errorf("MatchAll(%q) = %q, want %q", c.text, got, c.all)
		}
		if got := MatchAny(c.text); got != c.any {
			t.Errorf("MatchAny(%q) = %q, want %q", c.text, got, c.any)
		}
	}

	var long strings.Builder
	for i := range 200 {
		long.WriteString("w")
		long.WriteString(strings.Repeat("x", i))
		long.WriteString(" ")
	}
	if terms := strings.Count(MatchAll(long.String()), `" "`) + 1; terms != 200 {
		t.Errorf("a 200-word query became %d terms, want every word", terms)
	}
}

func TestFold(t *testing.T) {
	cases := map[string]string{
		"Maxțo ȘE Țokă":       "maxto se toka",
		"ÎVĂRO îx pelă":       "ivaro ix pela",
		"ţoxă şu ȚOXĂ":        "toxa su toxa", // cedilla forms too
		"Müller, Señor, Café": "muller, senor, cafe",
		"plain ASCII 123":     "plain ascii 123",
		"Проект 中文":           "проект 中文",
	}
	for text, want := range cases {
		got := Fold(text)
		if got != want {
			t.Errorf("Fold(%q) = %q, want %q", text, got, want)
		}
		// Callers rely on positions carrying over to the original.
		if len([]rune(got)) != len([]rune(text)) {
			t.Errorf("Fold(%q) changed the number of characters", text)
		}
	}
}

func TestFlattenAndClip(t *testing.T) {
	if got := Flatten("  a\n\tb \r\n  c  "); got != "a b c" {
		t.Errorf("Flatten = %q", got)
	}
	cases := []struct {
		text  string
		limit int
		want  string
	}{
		{"short", 10, "short"},
		{"exactly10!", 10, "exactly10!"},
		{"longer than ten", 10, "longer th…"},
		{"țțțțțț", 4, "țțț…"},
		{"anything", 1, "…"},
		{"anything", 0, ""},
	}
	for _, c := range cases {
		if got := Clip(c.text, c.limit); got != c.want {
			t.Errorf("Clip(%q, %d) = %q, want %q", c.text, c.limit, got, c.want)
		}
	}
}

func TestFirstSentenceKeepsADescriptionsOpeningSentence(t *testing.T) {
	cases := map[string]string{
		"Remove a feed. Its stories stay.":   "Remove a feed.",
		"Remove a feed\nmore lines":          "Remove a feed",
		"Version 1.2 of the tool, no period": "Version 1.2 of the tool, no period",
		"  Add a site to watch.  ":           "Add a site to watch.",
	}
	for text, want := range cases {
		if got := FirstSentence(text); got != want {
			t.Errorf("FirstSentence(%q) = %q, want %q", text, got, want)
		}
	}
	// A first sentence is never cut, however long.
	long := strings.Repeat("word ", 100) + "end. More."
	if got := FirstSentence(long); got != strings.TrimSuffix(long, " More.") {
		t.Errorf("a long first sentence = %q", got)
	}
}

func TestClipAtWordEndsAtAWordWithAnEllipsis(t *testing.T) {
	text := "Reads the feeds, scores every item against the topics and groups them into stories."
	if got := ClipAtWord(text, 30); got != "Reads the feeds, scores…" {
		t.Errorf("ClipAtWord = %q", got)
	}
	if got := ClipAtWord(text, 0); got != text {
		t.Errorf("a limit of 0 changed the text: %q", got)
	}
	if got := ClipAtWord(text, len(text)); got != text {
		t.Errorf("a text that fits changed: %q", got)
	}
}
