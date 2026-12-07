package memory

import (
	"fmt"
	"strings"
	"testing"
)

// Undoing a save, or an exact forget in one topic, takes only the entry in
// the topic it names, even when a hand-written copy stands elsewhere.
func TestAnExactForgetTakesOnlyTheTopicItNames(t *testing.T) {
	f := newFixture(t)
	f.writeFile("people", "- Ana is the site engineer\n")
	f.writeFile("villa", "- Ana is the site engineer\n- the roof is flat\n")
	f.reopen()

	f.ok("", "forget", args{"text": "Ana is the site engineer", "exact": true, "topic": "villa"})
	if got := f.rawFile("people"); got != "- Ana is the site engineer\n" {
		t.Errorf("people.md = %q: the forget in villa took the other copy", got)
	}
	if got := f.readFile("villa"); got != "# Villa\n\n- the roof is flat\n" {
		t.Errorf("villa.md = %q", got)
	}
	if got := f.refused("", "forget", args{"text": "Ana", "topic": "nowhere"}); !strings.Contains(got, "there is no topic") {
		t.Errorf("forget in a missing topic = %q", got)
	}
}

// A correction takes the place of what it corrects: the same topic, the
// same section and the same kind, even when it is saved from another
// chat without a topic.
func TestACorrectionGoesWhereTheEntryItCorrectsWas(t *testing.T) {
	f := newFixture(t)
	f.ok("villa", "save", args{"text": "The site engineer is Ana", "kind": "person", "topic": "villa", "section": "People"})
	corrected := f.ok("office", "save", args{"text": "The site engineer is Ivy", "replaces": "site engineer Ana"})
	if !strings.HasPrefix(corrected, "Remembered in villa › People (person): The site engineer is Ivy") {
		t.Errorf("save = %q", corrected)
	}
	if got := f.rawFile("villa"); got != "# Villa\n\n## People\n- The site engineer is Ivy <!-- person; 2026-11-30; task 1 -->\n" {
		t.Errorf("villa.md = %q", got)
	}
	for _, elsewhere := range []string{"office", UnsortedTopic} {
		if got := f.rawFile(elsewhere); got != "" {
			t.Errorf("%s.md = %q, want nothing there", elsewhere, got)
		}
	}
}

// Recall loads the topics that match whole, the best first, within its
// bounds: no more topics than asked for, none past its own size, and all
// together within the total.
func TestRecallLoadsMatchingTopicsWholeWithinBounds(t *testing.T) {
	f := newFixture(t)
	f.writeFile("northwind-ltd", "# Northwind Ltd\nThe owner's employer, a furniture workshop.\n\n## Equipment\n- The edge bander is an X200\n- The CNC router is an R12\n\n## People\n- Ana runs the workshop crew\n")
	f.writeFile("garden", "# Garden\nThe owner's garden.\n\n- The roses need water on Fridays\n")
	f.writeFile("profile", "- The owner works at Northwind as a cabinet maker\n")
	f.reopen()

	recalled, err := f.recall("Prepare the edge bander settings for Northwind", 8)
	if err != nil || len(recalled) != 1 {
		t.Fatalf("Recall = %q, %v; want the one topic", recalled, err)
	}
	want := "[northwind-ltd] Northwind Ltd: The owner's employer, a furniture workshop.\n  ## Equipment\n  - The edge bander is an X200\n  - The CNC router is an R12\n  ## People\n  - Ana runs the workshop crew"
	if recalled[0] != want {
		t.Errorf("the recalled topic =\n%s\nwant it whole:\n%s", recalled[0], want)
	}
	if none, _ := f.recall("thanks", 8); len(none) != 0 {
		t.Errorf("Recall of a word nothing holds = %q", none)
	}

	// Many large matching topics: the limit and the sizes hold.
	for i := range 6 {
		var topic strings.Builder
		for j := range 300 {
			fmt.Fprintf(&topic, "- timber delivery %d.%d came on time\n", i, j)
		}
		f.writeFile(fmt.Sprintf("site-%d", i), topic.String())
	}
	if two, _ := f.recall("timber delivery", 2); len(two) != 2 {
		t.Errorf("Recall with limit 2 returned %d topics", len(two))
	}
	recalled, _ = f.recall("timber delivery", 8)
	total := 0
	for _, topic := range recalled {
		if len(topic) > Defaults().Shown.RecallTopicChars+80 {
			t.Errorf("a recalled topic has %d characters, past the bound of %d", len(topic), Defaults().Shown.RecallTopicChars)
		}
		if !strings.Contains(topic, " more)") {
			t.Errorf("a cut topic does not say where the rest is:\n%s", topic[len(topic)-200:])
		}
		total += len(topic)
	}
	if total > Defaults().Shown.RecallChars || len(recalled) == 0 {
		t.Errorf("recalled %d topics of %d characters in all, past the bound of %d", len(recalled), total, Defaults().Shown.RecallChars)
	}
}
