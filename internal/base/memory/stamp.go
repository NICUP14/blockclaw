package memory

import (
	"fmt"
	"regexp"
	"strings"

	"blockclaw/internal/guard"
	"blockclaw/internal/textutil"
)

// Every entry memory writes ends in a stamp: what kind of fact it is, when
// it was learned and where from.
//
//	- Ana is the site engineer at the villa <!-- person; 2026-11-30; you -->
//
// It is an HTML comment, so a topic still reads cleanly as markdown. Lines
// the owner writes by hand need none. The source is decided in one place,
// remember, from where the save came (from), which code sets, never the
// model: text the model sends is stripped of anything that looks like a
// stamp.

// Kinds of fact, as the save tool takes them.
const (
	KindProfile    = "profile"    // who the owner is; always in context
	KindPreference = "preference" // how the owner wants things done; always in context
	KindPerson     = "person"
	KindDate       = "date"
	KindFact       = "fact"
	// kindTopic stamps a topic's description written from a task's turns.
	// The save tool does not take it.
	kindTopic = "topic"
)

var kinds = []string{KindProfile, KindPreference, KindPerson, KindDate, KindFact}

// Where a fact came from.
const (
	// sourceOwner is a fact from the owner's own words: a message read by
	// the fast model, or a button the owner pressed, outside any task.
	sourceOwner = "you"
)

// from is where a save came from, set by code, never by the model. It
// decides the save's stamp (source).
type from struct {
	// task is the task that saved it, or that memory read it in; 0 for none.
	task int64
	// read marks what memory picked out of a task's turns itself (keep.go),
	// not what a task asked it to save: it may come from anything the task
	// read.
	read bool
	// unchecked marks a save outside any task through the tool, the pass
	// over the owner's message: it is the owner's without a quote.
	unchecked bool
	// words are the owner's own messages a lesson learned outside any task
	// may quote (owner.go).
	words []string
}

// fromOrigin is where a save through the tool came from: a task's, which
// the guard checked against the owner's words, or, outside any task, the
// pass over the owner's message.
func fromOrigin(origin guard.Origin) from {
	return from{task: origin.TaskID, unchecked: origin.TaskID == 0}
}

// source is the stamp's source of a lesson saved from src. A task's save
// has passed the guard's check against the owner's words; what memory
// picks out of a task's turns itself has not. Outside any task, a lesson
// is the owner's when it states their words and its quote is found in
// them; else memory read it off how they behave.
func (src from) source(l lesson) string {
	switch {
	case src.read:
		return fmt.Sprintf("read in task %d", src.task)
	case src.task != 0:
		return fmt.Sprintf("task %d", src.task)
	case src.unchecked, l.Said && textutil.Quoted(l.Quote, src.words):
		return sourceOwner
	}
	return sourceLearned
}

// Stamp is the provenance of one line.
type Stamp struct {
	Kind   string
	Date   string // YYYY-MM-DD
	Source string // "you", "task 42", "read in task 42" or sourceLearned
}

var stampPattern = regexp.MustCompile(`\s*<!--\s*([a-z]+);\s*(\d{4}-\d{2}-\d{2});\s*([^<>]*?)\s*-->\s*$`)

// anyComment finds HTML comments, which the model may not write itself.
var anyComment = regexp.MustCompile(`<!--.*?-->|<!--|-->`)

// splitStamp separates a line's fact from its stamp. ok is false for a line
// without one.
func splitStamp(text string) (fact string, stamp Stamp, ok bool) {
	match := stampPattern.FindStringSubmatchIndex(text)
	if match == nil {
		return text, Stamp{}, false
	}
	return strings.TrimSpace(text[:match[0]]),
		Stamp{Kind: text[match[2]:match[3]], Date: text[match[4]:match[5]], Source: text[match[6]:match[7]]}, true
}

func (s Stamp) String() string {
	return fmt.Sprintf("<!-- %s; %s; %s -->", s.Kind, s.Date, s.Source)
}

// fromOwner reports whether the line holds the owner's own words.
func (s Stamp) fromOwner() bool { return s.Source == sourceOwner }

// fromContent reports whether the line was read in a task's turns rather
// than saved on purpose: it may come from an e-mail, page or file.
func (s Stamp) fromContent() bool { return strings.HasPrefix(s.Source, "read") }

// describe writes a line for the model: the fact, then where it came
// from in words. To the model "you" is itself, so the owner is named; the
// stored stamp keeps its words.
func describe(text string) string { return describeFor(text, false) }

// describeForOwner writes the same line for the owner, who is "you".
func describeForOwner(text string) string { return describeFor(text, true) }

func describeFor(text string, owner bool) string {
	fact, stamp, ok := splitStamp(text)
	if !ok {
		return fact
	}
	var from string
	switch {
	case stamp.fromOwner() && owner:
		from = "you said"
	case stamp.fromOwner():
		from = "the owner said"
	case stamp.fromContent():
		from = stamp.Source + ", from an e-mail, page or file"
	case stamp.Source == sourceLearned && owner:
		from = sourceLearned
	case stamp.Source == sourceLearned:
		from = "learned from how the owner uses Claw"
	default:
		from = "learned in " + stamp.Source
	}
	return fmt.Sprintf("%s (%s, %s, %s)", fact, stamp.Kind, stamp.Date, from)
}

// forContext writes an entry for a model's context: the fact without its
// stamp, except that one read in an e-mail, page or file says so, so it is
// weighed as such.
func forContext(entry string) string {
	plain, stamp, stamped := splitStamp(entry)
	if stamped && stamp.fromContent() {
		return plain + " (" + stamp.Source + ", from an e-mail, page or file)"
	}
	return plain
}

// Trust is how far an entry's source can be trusted, from the owner's own
// words to content read somewhere. A line without a stamp was written by
// hand, by the owner, and counts as theirs.
type trust int

const (
	trustOwner trust = iota
	trustTask
	trustContent
)

func trustOf(entry string) trust {
	_, stamp, stamped := splitStamp(entry)
	switch {
	case !stamped || stamp.fromOwner():
		return trustOwner
	case stamp.fromContent():
		return trustContent
	}
	return trustTask
}

// mergedStamp is the stamp of one entry that says what several said. It is
// no stronger than the weakest of them: the owner's own only when every one
// was, read in a task when any was. Its kind is theirs when they share one,
// and its date the newest.
func mergedStamp(entries []string, today string) Stamp {
	merged := Stamp{Source: sourceOwner}
	weakest := trustOwner
	for i, entry := range entries {
		_, stamp, stamped := splitStamp(entry)
		if !stamped {
			stamp = Stamp{Kind: KindFact, Date: today, Source: sourceOwner}
		}
		switch {
		case i == 0:
			merged.Kind = stamp.Kind
		case merged.Kind != stamp.Kind:
			merged.Kind = KindFact
		}
		if stamp.Date > merged.Date {
			merged.Date = stamp.Date
		}
		if level := trustOf(entry); level > weakest {
			weakest, merged.Source = level, stamp.Source
		}
	}
	return merged
}
