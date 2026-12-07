package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// archiveFile returns a topic's archive as it stands on disk, or "".
func (f *fixture) archiveFile(name string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.topics, archiveDir, name+topicExt))
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	return string(data)
}

// An entry the tidy drops as stale goes to its topic's archive: no task
// is shown it, a search finds it there, /memory counts it, and it can be
// saved again or forgotten.
func TestATidyArchivesWhatItDropsInsteadOfDeletingIt(t *testing.T) {
	const old, newer = "Ana's phone is 555 0101", "Ana's phone changed to 555 0199"
	p := &planner{plan: func(in organiseInput) organisePlan {
		if !in.Tidy {
			return organisePlan{}
		}
		for _, topic := range in.Topics {
			for _, section := range topic.Sections {
				for _, entry := range section.Entries {
					if entry.Text == old {
						return organisePlan{Drop: []string{entry.ID}}
					}
				}
			}
		}
		return organisePlan{}
	}}
	f, _ := newOrganising(t, p)
	f.writeFile("contacts", "# Contacts\n\n## People\n"+
		"- "+old+" <!-- person; 2026-09-30; task 3 -->\n"+
		"- "+newer+" <!-- person; 2026-11-30; task 4 -->\n")
	f.reopen()
	f.idle(time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC))

	if got := f.rawFile("contacts"); strings.Contains(got, old) || !strings.Contains(got, newer) {
		t.Errorf("contacts.md after the tidy =\n%s", got)
	}
	want := "# Contacts\n\n## People (archived 2026-11-30)\n- " + old + " <!-- person; 2026-09-30; task 3 -->\n"
	if got := f.archiveFile("contacts"); got != want {
		t.Errorf("the archive =\n%s\nwant\n%s", got, want)
	}

	// No task is shown it.
	if background := f.Background(""); strings.Contains(background, "0101") || strings.Contains(background, archiveDir) {
		t.Errorf("a task's background shows the archive:\n%s", background)
	}
	if recalled, err := f.Recall("Ana phone 0101", 0); err != nil || strings.Contains(strings.Join(recalled.Items, "\n"), "0101") {
		t.Errorf("recall = %v, %v; want the archived entry left out", recalled.Items, err)
	}
	// A search finds it, marked as archived.
	if got := f.ok("", "search", args{"query": "0101"}); !strings.Contains(got, "[archive/contacts › People (archived 2026-11-30)]\n- "+old) {
		t.Errorf("search = %q", got)
	}
	// /memory counts it.
	if got := f.overview(f.now()); !strings.Contains(got, "1 topic\n1 entry archived as stale by the tidy") {
		t.Errorf("/memory =\n%s", got)
	}

	// It can be saved again: the archived copy does not count as remembered.
	if got := f.ok("", "save", args{"text": old, "topic": "contacts", "section": "People", "kind": "person"}); !strings.HasPrefix(got, "Remembered") {
		t.Errorf("saving an archived entry again = %q", got)
	}
	// Forgetting a topic's entry takes its archived copy too, and Undo
	// puts each back where it was.
	result := f.call("", "forget", args{"text": "555 0101", "topic": "contacts"})
	if result.IsError || !strings.Contains(result.Text(), "Forgot 2 entries") {
		t.Fatalf("forget = %q", result.Text())
	}
	if got := f.archiveFile("contacts"); got != "" {
		t.Errorf("the archive after forget = %q", got)
	}
	f.undo(result.Reverse)
	if got := f.archiveFile("contacts"); got != want {
		t.Errorf("the archive after undo =\n%s\nwant\n%s", got, want)
	}
}
