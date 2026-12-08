package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/settings"
)

// fixture is a memory in a temporary folder, with the paths kept so a test
// can edit topics by hand or throw the index away.
type fixture struct {
	*Memory
	t      *testing.T
	topics string
	dbPath string
	// host, when set, is given to every memory the fixture opens.
	host contract.Host
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{t: t, topics: filepath.Join(root, "memory"), dbPath: filepath.Join(root, "db", "memory.db")}
	f.reopen()
	t.Cleanup(func() {
		if f.Memory != nil {
			f.Close()
		}
	})
	return f
}

func (f *fixture) reopen() {
	f.t.Helper()
	if f.Memory != nil {
		f.Close()
	}
	m, err := openWith(f.topics, f.dbPath, settings.Open("", Defaults(), nil))
	if err != nil {
		f.t.Fatalf("openWith: %v", err)
	}
	m.now = func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }
	m.host = f.host
	f.Memory = m
}

// call runs a tool as a task in the given chat ("" for none).
func (f *fixture) call(chat, tool string, args any) contract.Result {
	f.t.Helper()
	return f.callAs(guard.Origin{TaskID: 1, Chat: chat}, tool, args)
}

// ok is call for a tool that must succeed; it returns the text.
func (f *fixture) ok(chat, tool string, args any) string {
	f.t.Helper()
	result := f.call(chat, tool, args)
	if result.IsError {
		f.t.Fatalf("%s(%v) reported: %s", tool, args, result.Text())
	}
	return result.Text()
}

// refused is call for a tool that must report a problem; it returns the text.
func (f *fixture) refused(chat, tool string, args any) string {
	f.t.Helper()
	result := f.call(chat, tool, args)
	if !result.IsError {
		f.t.Fatalf("%s(%v) succeeded with %q, want an error result", tool, args, result.Text())
	}
	return result.Text()
}

func (f *fixture) topicFile(name string) string { return filepath.Join(f.topics, name+".md") }

// readFile returns a topic's file without the stamps memory adds to the
// entries it writes; rawFile keeps them. A missing file reads as "".
func (f *fixture) readFile(name string) string {
	f.t.Helper()
	return stampText.ReplaceAllString(f.rawFile(name), "")
}

var stampText = regexp.MustCompile(` <!-- [^>]*-->`)

func (f *fixture) rawFile(name string) string {
	f.t.Helper()
	data, err := os.ReadFile(f.topicFile(name))
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	return string(data)
}

// testDay is the date the fixture's clock gives every new entry.
const testDay = "2026-11-30"

// asSaved is how search and recent show an entry a test task (task 1) saved.
func asSaved(fact string) string { return fact + " (fact, " + testDay + ", learned in task 1)" }

func (f *fixture) writeFile(name, content string) {
	f.t.Helper()
	if err := os.MkdirAll(f.topics, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.topicFile(name), []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

type args map[string]any

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"villa":                            "villa",
		"Casa Peñón (piso 2)":              "casa-penon-piso-2",
		"Café Rosé (floor 2)":              "cafe-rose-floor-2",
		"  --Offer / 2026--  ":             "offer-2026",
		"../../etc/passwd":                 "etc-passwd",
		"a.b_c":                            "a-b-c",
		"проект":                           "проект",
		"":                                 "unnamed",
		"!!!":                              "unnamed",
		strings.Repeat("x", 300) + " tail": strings.Repeat("x", 80),
	}
	for chat, want := range cases {
		if got := Slug(chat); got != want {
			t.Errorf("Slug(%q) = %q, want %q", chat, got, want)
		}
	}
}

func TestSaveFilesAFactUnderItsTopicAndSection(t *testing.T) {
	f := newFixture(t)

	got := f.ok("", "save", args{"text": "The edge bander is an X200", "topic": "Northwind Ltd", "section": "Equipment"})
	if !strings.Contains(got, "Remembered in northwind-ltd › Equipment (fact): The edge bander is an X200") {
		t.Errorf("save replied %q", got)
	}
	f.ok("", "save", args{"text": "Ana is the site engineer", "topic": "northwind-ltd", "section": "People", "kind": "person"})
	// A section is found whatever its case, and multi-line text stays one entry.
	f.ok("", "save", args{"text": "  The CNC router\nis a  R12  ", "topic": "northwind-ltd", "section": "equipment"})
	f.ok("", "save", args{"text": "- answers in Spanish", "kind": "preference"})
	f.ok("Casa Peñón", "save", args{"text": "the permit number is 118/2026", "topic": "casa-penon"})

	want := "# Northwind ltd\n\n## Equipment\n- The edge bander is an X200\n- The CNC router is a R12\n\n## People\n- Ana is the site engineer\n"
	if got := f.readFile("northwind-ltd"); got != want {
		t.Errorf("northwind-ltd.md =\n%s\nwant\n%s", got, want)
	}
	if got := f.readFile("preferences"); got != "# The owner's preferences\n\n- answers in Spanish\n" {
		t.Errorf("preferences.md = %q: a bullet the model sent must not be doubled", got)
	}
	if got := f.readFile("casa-penon"); got != "# Casa penon\n\n- the permit number is 118/2026\n" {
		t.Errorf("casa-penon.md = %q", got)
	}

	// The same fact again changes nothing, wherever it would go.
	if got := f.ok("", "save", args{"text": "The edge bander is an  X200", "topic": "elsewhere"}); !strings.Contains(got, "Already remembered in northwind-ltd") {
		t.Errorf("saving a known fact replied %q", got)
	}
	if _, err := os.Stat(f.topicFile("elsewhere")); !os.IsNotExist(err) {
		t.Errorf("a refused duplicate created a topic: %v", err)
	}
}

func TestAFactWithoutATopicWaitsInUnsorted(t *testing.T) {
	f := newFixture(t)
	if got := f.ok("", "save", args{"text": "The office is on Mill Lane"}); !strings.Contains(got, "Remembered in unsorted (fact)") {
		t.Errorf("save replied %q", got)
	}
	if got := f.readFile("unsorted"); got != "# Unsorted\n\n- The office is on Mill Lane\n" {
		t.Errorf("unsorted.md = %q", got)
	}
	if !f.waiting(UnsortedTopic) {
		t.Error("the save did not leave unsorted for the next organise pass")
	}
}

func TestSaveRefusesWhatIsNotAFact(t *testing.T) {
	f := newFixture(t)
	cases := []struct {
		name string
		args args
		want string
	}{
		{"no words", args{"text": " \n - "}, "nothing to remember"},
		{"too long", args{"text": strings.Repeat("word ", 300)}, "short facts"},
		{"topic without letters", args{"text": "x", "topic": "!!!"}, "not a topic name"},
		{"unknown kind", args{"text": "x", "kind": "rumour"}, "must be one of"},
	}
	for _, c := range cases {
		if got := f.refused("", "save", c.args); !strings.Contains(got, c.want) {
			t.Errorf("%s: reported %q, want it to mention %q", c.name, got, c.want)
		}
	}
	if entries, _ := os.ReadDir(f.topics); len(entries) != 0 {
		t.Errorf("refused saves left %d files behind", len(entries))
	}
}

func TestAFactSavedInOneChatIsFoundFromAnother(t *testing.T) {
	f := newFixture(t)
	f.ok("villa", "save", args{"text": "the villa client prefers oak flooring", "topic": "villa", "section": "Client"})

	got := f.ok("office tower", "search", args{"query": "oak flooring"})
	if got != "[villa › Client]\n- "+asSaved("the villa client prefers oak flooring") {
		t.Errorf("search from another chat = %q", got)
	}
}

func TestSearchGroupsMatchesByTopicAndSection(t *testing.T) {
	f := newFixture(t)
	f.writeFile("northwind-ltd", strings.Join([]string{
		"# Northwind Ltd",
		"The owner's employer, a furniture workshop.",
		"",
		"## People",
		"- Ana Reyes is the structural engineer",
		"- Leo handles the marquetería and the timber orders",
		"",
		"## Suppliers",
		"* the timber supplier is Elmwood",
		"---",
	}, "\n"))
	f.writeFile("villa", "- timber class for the villa is C25/30\n")
	f.reopen()

	cases := []struct {
		name  string
		query string
		want  string
	}{
		{"one word", "Elmwood", "[northwind-ltd › Suppliers]\n- the timber supplier is Elmwood"},
		{"case is ignored", "ANA", "[northwind-ltd › People]\n- Ana Reyes is the structural engineer"},
		{"diacritics are ignored", "marqueteria", "[northwind-ltd › People]\n- Leo handles the marquetería and the timber orders"},
		{"prefix of the last word", "struct", "[northwind-ltd › People]\n- Ana Reyes is the structural engineer"},
		{"all words win over some", "timber villa", "[villa]\n- timber class for the villa is C25/30"},
		{"a topic is found by what it is about", "furniture workshop", "[northwind-ltd]\n- the topic itself: Northwind Ltd The owner's employer, a furniture workshop. (memory.read reads it whole)"},
		{"query syntax is plain text", `"villa" -(class) c25:*`, "[villa]\n- timber class for the villa is C25/30"},
	}
	for _, c := range cases {
		if got := f.ok("", "search", args{"query": c.query}); got != c.want {
			t.Errorf("%s: search(%q) =\n%s\nwant\n%s", c.name, c.query, got, c.want)
		}
	}
	// Several sections and topics come back grouped.
	got := f.ok("", "search", args{"query": "timber"})
	for _, want := range []string{"[northwind-ltd › People]\n- Leo", "[northwind-ltd › Suppliers]\n- the timber supplier", "[villa]\n- timber class"} {
		if !strings.Contains(got, want) {
			t.Errorf("search(timber) lacks %q:\n%s", want, got)
		}
	}
	// Rules are layout, not facts.
	if got := f.refused("", "search", args{"query": "---"}); !strings.Contains(got, "nothing remembered matches") {
		t.Errorf("searching for a rule reported %q", got)
	}
}

func TestSearchToleratesAnyQuery(t *testing.T) {
	f := newFixture(t)
	f.ok("", "save", args{"text": "the gate code is 4812"})

	// Without a single word there is nothing to look for, and no error.
	for _, query := range []string{"", "   ", `"`, `""`, `"""`, "*", "-", "()", "^", "'", ";--", "?!.,", "\x00", "😀", "\u0301"} {
		if lines, err := f.Search(query, 5); err != nil || len(lines) != 0 {
			t.Errorf("Search(%q) = %v, %v; want nothing", query, lines, err)
		}
	}
	// FTS5 operators and punctuation around words are just text.
	for _, query := range []string{
		"AND", "OR NOT", "a AND", "NEAR(", "col:", "text : gate", `gate"`, "{gate}", "4812)", "😀 gate",
		"gate NOT code", "-gate", "gate + code", strings.Repeat("gate ", 500),
		"\U0001E900", "\U0001E900\U0001E901 gate", "gate \U0001E900",
	} {
		if _, err := f.Search(query, 5); err != nil {
			t.Errorf("Search(%q) failed: %v", query, err)
		}
	}
	if lines, _ := f.Search("gate*", 5); len(lines) != 1 {
		t.Errorf(`Search("gate*") = %v, want the one entry`, lines)
	}
}

func TestSearchLimit(t *testing.T) {
	f := newFixture(t)
	var topic strings.Builder
	for i := range 50 {
		fmt.Fprintf(&topic, "- supplier number %d delivers gravel\n", i)
	}
	f.writeFile("suppliers", topic.String())

	// Without a limit, every match.
	for limit, want := range map[int]int{0: 50, -3: 50, 3: 3, 30: 30, 1000: 50} {
		lines, err := f.Search("gravel", limit)
		if err != nil || len(lines) != want {
			t.Errorf("Search with limit %d returned %d entries, %v; want %d", limit, len(lines), err, want)
		}
	}
	if got := strings.Count(f.ok("", "search", args{"query": "gravel", "limit": 4}), "\n- "); got != 4 {
		t.Errorf("search tool with limit 4 returned %d entries", got)
	}
}

func TestForgetDeletesTheEntryFromItsTopic(t *testing.T) {
	f := newFixture(t)
	f.writeFile("northwind-ltd", "# Northwind\n\n## Contacts\n- Ana's phone is 555 0101\n- the office is on Mill Lane\n")
	f.ok("villa", "save", args{"text": "the villa has a flat roof", "topic": "villa"})

	got := f.ok("", "forget", args{"text": "phone ANA"})
	if !strings.Contains(got, "Forgot 1 entry") || !strings.Contains(got, "[northwind-ltd › Contacts] Ana's phone is 555 0101") {
		t.Errorf("forget replied %q, want the deleted entry", got)
	}
	if got, want := f.readFile("northwind-ltd"), "# Northwind\n\n## Contacts\n- the office is on Mill Lane\n"; got != want {
		t.Errorf("northwind-ltd.md after forget = %q, want %q", got, want)
	}
	if got := f.refused("", "search", args{"query": "phone"}); !strings.Contains(got, "nothing remembered") {
		t.Errorf("the forgotten entry is still found: %q", got)
	}

	// Diacritics do not matter, and a topic left empty goes.
	f.ok("villa", "save", args{"text": "the zócalo is 80 mm high", "topic": "villa"})
	f.ok("", "forget", args{"text": "zocalo high"})
	f.ok("", "forget", args{"text": "flat roof"})
	if _, err := os.Stat(f.topicFile("villa")); !os.IsNotExist(err) {
		t.Errorf("an empty topic was kept: %v", err)
	}

	if got := f.refused("", "forget", args{"text": "unicorn"}); !strings.Contains(got, "nothing remembered contains") {
		t.Errorf("forgetting an unknown fact reported %q", got)
	}
	if got := f.refused("", "forget", args{"text": "?!"}); !strings.Contains(got, "no words") {
		t.Errorf("forgetting without words reported %q", got)
	}
	// Headings are never deleted, even when they match.
	if got := f.refused("", "forget", args{"text": "Contacts"}); !strings.Contains(got, "nothing remembered contains") {
		t.Errorf("forgetting a heading reported %q", got)
	}
}

func TestForgetRefusesAVagueRequest(t *testing.T) {
	f := newFixture(t)
	var topic strings.Builder
	for i := range 6 {
		fmt.Fprintf(&topic, "- supplier %d delivers gravel\n", i)
	}
	f.writeFile("suppliers", topic.String())

	got := f.refused("", "forget", args{"text": "supplier"})
	if !strings.Contains(got, "6 entries match") || !strings.Contains(got, "[suppliers] supplier 5 delivers gravel") {
		t.Errorf("a vague forget reported %q, want the count and the candidates", got)
	}
	if f.readFile("suppliers") != topic.String() {
		t.Error("a vague forget changed the topic")
	}

	// Five is still allowed.
	f.ok("", "forget", args{"text": "supplier 0"})
	if got := f.ok("", "forget", args{"text": "delivers gravel"}); !strings.Contains(got, "Forgot 5 entries") {
		t.Errorf("forgetting five entries replied %q", got)
	}
}

func TestDeletingTheIndexRebuildsItFromTheTopics(t *testing.T) {
	f := newFixture(t)
	f.ok("", "save", args{"text": "the cabinet maker is Dan", "topic": "people"})
	f.ok("villa", "save", args{"text": "the villa plot is 600 square metres", "topic": "villa"})
	f.Close()

	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(f.dbPath + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	f.Memory = nil
	f.reopen()

	for query, want := range map[string]string{"cabinet": "[people]\n- " + asSaved("the cabinet maker is Dan"), "plot": "[villa]\n- " + asSaved("the villa plot is 600 square metres")} {
		if got := f.ok("", "search", args{"query": query}); got != want {
			t.Errorf("after rebuilding, search(%q) = %q, want %q", query, got, want)
		}
	}
}

func TestTopicsEditedByHandAreSearchable(t *testing.T) {
	f := newFixture(t)
	f.ok("", "save", args{"text": "the old fact about granite", "topic": "stone"})

	// The owner rewrites the topic in an editor while the kernel runs.
	f.writeFile("stone", "- the new fact about marble\n")
	bumpMtime(t, f.topicFile("stone"))
	if got := f.ok("", "search", args{"query": "marble"}); got != "[stone]\n- the new fact about marble" {
		t.Errorf("search after a manual edit = %q", got)
	}
	if got := f.refused("", "search", args{"query": "granite"}); !strings.Contains(got, "nothing remembered") {
		t.Errorf("an entry removed by hand is still found: %q", got)
	}

	// A topic created by hand appears, one deleted by hand disappears.
	f.writeFile("Suppliers", "- Elmwood Timber delivers oak\n")
	if got := f.ok("", "search", args{"query": "oak"}); got != "[Suppliers]\n- Elmwood Timber delivers oak" {
		t.Errorf("search in a hand-made topic = %q", got)
	}
	if err := os.Remove(f.topicFile("stone")); err != nil {
		t.Fatal(err)
	}
	if got := f.refused("", "search", args{"query": "marble"}); !strings.Contains(got, "nothing remembered") {
		t.Errorf("an entry of a deleted topic is still found: %q", got)
	}
}

// bumpMtime moves a file's modification time forward, standing in for the
// time that passes between two real edits.
func bumpMtime(t *testing.T, path string) {
	t.Helper()
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
}

func TestRewritesOfTheSameSizeAreIndexed(t *testing.T) {
	// Forgetting one fact and saving another of the same length leaves the
	// topic with the size it had and, where the file system's clock is
	// coarse, the same modification time. The index must follow anyway.
	f := newFixture(t)
	f.ok("", "save", args{"text": "padding keeps the topic alive", "topic": "markers"})
	previous := ""
	for i := range 40 {
		fact := fmt.Sprintf("marker%02d is the current one", i)
		if previous != "" {
			f.ok("", "forget", args{"text": previous})
		}
		f.ok("", "save", args{"text": fact, "topic": "markers"})
		if got := f.ok("", "search", args{"query": "current"}); got != "[markers]\n- "+asSaved(fact) {
			t.Fatalf("round %d: search = %q, want only %q", i, got, fact)
		}
		previous = fact
	}
}

func TestConcurrentSavesLoseNothing(t *testing.T) {
	f := newFixture(t)
	const writers, factsEach = 6, 10

	var wg sync.WaitGroup
	for writer := range writers {
		wg.Go(func() {
			for i := range factsEach {
				f.ok("shared", "save", args{"text": fmt.Sprintf("writer %d knows fact %d", writer, i), "topic": "shared", "section": fmt.Sprintf("Writer %d", writer)})
				if _, err := f.Search("fact", 5); err != nil {
					t.Errorf("Search: %v", err)
				}
				f.Background("shared")
			}
		})
	}
	wg.Wait()

	if entries := strings.Count(f.readFile("shared"), "\n- "); entries != writers*factsEach {
		t.Errorf("the topic has %d entries, want %d: no save may be lost", entries, writers*factsEach)
	}
	if found, _ := f.Search("writer knows fact", 30); len(found) != 30 {
		t.Errorf("Search found %d entries, want the limit of 30", len(found))
	}
}

func TestReadReturnsAWholeTopic(t *testing.T) {
	f := newFixture(t)
	f.ok("", "save", args{"text": "short answers", "kind": "preference"})
	f.ok("Casa Peñón", "save", args{"text": "roof is flat", "topic": "casa-penon", "section": "Structure"})

	for _, name := range []string{"preferences", "preferences.md", " preferences "} {
		if got := f.ok("", "read", args{"topic": name}); got != "# The owner's preferences (topic preferences)\nHow the owner wants things done.\n\n- short answers\n" {
			t.Errorf("read(%q) = %q", name, got)
		}
	}
	for _, name := range []string{"Casa Peñón", "casa-penon"} {
		if got := f.ok("", "read", args{"topic": name}); got != "# Casa penon (topic casa-penon)\n\n## Structure\n- roof is flat\n" {
			t.Errorf("read(%q) = %q, want the chat's topic by name and by slug", name, got)
		}
	}
	if got := f.refused("", "read", args{"topic": "garage"}); !strings.Contains(got, "casa-penon, preferences") {
		t.Errorf("reading an unknown topic reported %q, want the list of topics", got)
	}

	f.writeFile("long", strings.Repeat("- áéíñ line of filler\n", 1000))
	// A long topic is read whole; only the task's input guard bounds it.
	if got := f.ok("", "read", args{"topic": "long"}); strings.Count(got, "- áéíñ line of filler") != 1000 || strings.Contains(got, "cut") {
		t.Errorf("a long topic came back with %d of its 1000 lines", strings.Count(got, "- áéíñ line of filler"))
	}
}

func TestTopicNamesCannotLeaveTheFolder(t *testing.T) {
	f := newFixture(t)
	f.ok("", "save", args{"text": "a fact"})
	secret := filepath.Join(filepath.Dir(f.topics), "secret.md")
	if err := os.WriteFile(secret, []byte("- the api key is hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"../secret", "../secret.md", "/etc/passwd", "..", ".", "", ".hidden", `a\b`, secret} {
		if got := f.refused("", "read", args{"topic": name}); strings.Contains(got, "hunter2") {
			t.Errorf("read(%q) leaked a file outside the topics: %q", name, got)
		}
	}
	// A path given as a topic to save into becomes a plain name.
	f.ok("", "save", args{"text": "another fact", "topic": "../secret"})
	if data, _ := os.ReadFile(secret); string(data) != "- the api key is hunter2\n" {
		t.Errorf("a save named a file outside the topics: %q", data)
	}

	// A link planted in the folder is neither read nor indexed.
	if err := os.Symlink(secret, f.topicFile("preferences")); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Preferences(); err != nil || got != "" {
		t.Errorf("Preferences() through a link = %q, %v; want nothing", got, err)
	}
	if lines, err := f.Search("hunter2 api key", 5); err != nil || len(lines) != 0 {
		t.Errorf("Search found a linked file: %v, %v", lines, err)
	}
	// Saving replaces the link itself and leaves its target alone.
	f.ok("", "save", args{"text": "be brief", "kind": "preference"})
	if data, _ := os.ReadFile(secret); string(data) != "- the api key is hunter2\n" {
		t.Errorf("a save through a link changed the target: %q", data)
	}
	if got, _ := f.Preferences(); got != "- be brief" {
		t.Errorf("Preferences() after replacing the link = %q", got)
	}
}

func TestTheOwnersTopicsAndTheChatsAreReadWhole(t *testing.T) {
	f := newFixture(t)
	if got, err := f.Preferences(); err != nil || got != "" {
		t.Errorf("Preferences() of an empty memory = %q, %v", got, err)
	}
	if got := f.Background("villa"); !strings.Contains(got, "(topic villa)\nNothing yet.") {
		t.Errorf("Background of an unknown chat = %q", got)
	}

	f.ok("", "save", args{"text": "metric units", "kind": "preference"})
	f.ok("Villa 2", "save", args{"text": "two floors", "topic": "villa-2", "section": "Structure"})
	if got, _ := f.Preferences(); got != "- metric units" {
		t.Errorf("Preferences() = %q", got)
	}
	if got := f.Background("Villa 2"); !strings.Contains(got, "(topic villa-2)\n## Structure\n- two floors") {
		t.Errorf("Background = %q", got)
	}
	if got := f.Background(""); strings.Contains(got, "pinned to this chat") {
		t.Errorf("Background of no chat = %q, want no chat's topic", got)
	}
}

func TestBuiltinContract(t *testing.T) {
	f := newFixture(t)
	var _ contract.Builtin = f.Memory
	var (
		_ contract.TaskListener       = f.Memory
		_ contract.IdleListener       = f.Memory
		_ contract.CompactionListener = f.Memory
		_ contract.FeedbackListener   = f.Memory
		_ contract.Runner             = f.Memory
	)
	if f.Name() != "memory" || f.Description() == "" {
		t.Errorf("Name() = %q, Description() = %q", f.Name(), f.Description())
	}

	effects := map[string]guard.Effect{"save": guard.Local, "forget": guard.Local, "restore": guard.Local, "organise": guard.Local,
		"search": guard.Read, "recent": guard.Read, "read": guard.Read}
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

	// The agent files a preference under the same sections as memory's
	// own helpers, so the owner's preferences stay in four groups.
	skill, err := os.ReadFile("../../../etc/skills/using-memory/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, section := range preferenceSections {
		if !strings.Contains(string(skill), `"`+section+`"`) {
			t.Errorf("using-memory does not name the preference section %q", section)
		}
	}

	if got := f.refused("", "delete_everything", args{}); !strings.Contains(got, "no tool") {
		t.Errorf("an unknown tool reported %q", got)
	}
	result, err := f.Call(context.Background(), "save", json.RawMessage(`{"text": 5}`))
	if err != nil || !result.IsError {
		t.Errorf("malformed arguments gave %+v, %v; want an error result", result, err)
	}
	if got := f.refused("", "organise", args{}); !strings.Contains(got, "fast model") {
		t.Errorf("organise without a host reported %q", got)
	}
}

// checkSchema verifies what every tool schema in this repo promises: an
// object that rejects unknown properties and describes each one it has.
func checkSchema(t *testing.T, tool contract.Tool) {
	t.Helper()
	var schema struct {
		Type                 string `json:"type"`
		AdditionalProperties *bool  `json:"additionalProperties"`
		Required             []string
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
