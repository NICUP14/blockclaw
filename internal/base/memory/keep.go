package memory

// Two ways memory learns without a tool call, each one bounded question to
// the fast model, asked in the module's thread (events.go).
//
// keep reads the turns of a task that are about to be compacted and saves
// what is worth remembering from them, as that task would have: an entry is
// stamped "task N", or "read in task N" when the task had read an e-mail,
// page or file, and it is never the owner's words, the profile or the
// preferences. What it saves is organised when the task ends.
//
// learn reads the owner's feedback on a task (an Undo, a result they
// disliked, a note on what was wrong) together with the recent feedback of
// the same kind, and saves a
// lasting preference it shows in the preferences, under its section (often
// "Attention"): as the owner's when their note says it, else as learned
// from how they use Claw (owner.go). The feedback is the owner's own
// act; the task's goal shown with it is context, never a source.

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/textutil"
)

const (
	// The instructions in /etc/claw/prompts, and the purposes the
	// questions are booked under.
	keepPrompt   = "keep"
	learnPrompt  = "preference"
	keepPurpose  = "keep"
	learnPurpose = "learn"
	feedbackFile = "feedback.jsonl"
)

// keepInput is what the model is shown of a stretch of turns.
type keepInput struct {
	Today string `json:"today"`
	// Index lists the topics, so entries go where they belong.
	Index []topicSummary `json:"index"`
	Turns string         `json:"turns"`
}

type keepAnswer struct {
	Entries []struct {
		Text    string `json:"text"`
		Topic   string `json:"topic"`
		Section string `json:"section"`
		Kind    string `json:"kind"`
	} `json:"entries"`
}

var keepSchema = func() map[string]any {
	str := map[string]any{"type": "string"}
	entry := map[string]any{"type": "object", "additionalProperties": false,
		"required": []string{"text", "topic", "section", "kind"}, // the prompt's order, the model's
		"properties": map[string]any{"text": str, "topic": str, "section": str,
			"kind": map[string]any{"type": "string", "enum": []string{KindPerson, KindDate, KindFact}}}}
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"entries"},
		"properties": map[string]any{"entries": map[string]any{"type": "array", "items": entry}}}
}()

// keep saves what is worth remembering from turns about to be compacted.
// It returns the model's failure, which the caller may try again; any
// other is logged.
func (m *Memory) keep(ctx context.Context, turns contract.Compaction) error {
	m.mu.Lock()
	summaries, err := m.summaries()
	m.mu.Unlock()
	if err != nil {
		m.host.Logger().Warn("could not read the topics to keep what a task learned", "error", err)
		return nil
	}
	var index []topicSummary
	size := 0
	most := m.limits().Keep.IndexChars
	for _, s := range summaries {
		if size += len(s.Name) + len(s.Title) + len(s.Description) + 40; size > most {
			break
		}
		index = append(index, s)
	}
	var answer keepAnswer
	if err := m.host.Ask(ctx, keepPurpose, provider.Question{
		Instructions: m.host.Prompt(keepPrompt), Input: keepInput{Today: m.now().Format("2006-01-02"), Index: index, Turns: turns.Turns},
		Schema: keepSchema,
	}, &answer); err != nil {
		m.host.Logger().Warn("could not read a task's turns for what to keep", "task", turns.TaskID, "error", err)
		return err
	}

	// Saved as read in the task: the turns hold whatever the task read.
	origin := fromTurns(guard.WithOrigin(ctx, guard.Origin{TaskID: turns.TaskID, Chat: turns.Chat}))
	saved := 0
	entries := m.limits().Keep.Entries
	for _, entry := range answer.Entries {
		if saved == entries {
			break
		}
		if name := topicName(entry.Topic); isFixed(name) || entry.Kind == KindProfile || entry.Kind == KindPreference {
			continue // the owner's own topics take only the owner's words
		}
		args, _ := json.Marshal(map[string]string{"text": entry.Text, "topic": entry.Topic, "section": entry.Section, "kind": entry.Kind})
		result, err := m.Call(origin, "save", args)
		if err == nil && !result.IsError && strings.HasPrefix(result.Text(), "Remembered") {
			saved++
		}
	}
	if saved > 0 {
		m.host.Logger().Info("kept what a task learned before its turns were compacted", "task", turns.TaskID, "entries", saved)
	}
	return nil
}

// heard is one piece of feedback, as kept in the module's folder.
type heard struct {
	Kind string `json:"kind"`
	Date string `json:"date"`
	Goal string `json:"goal,omitempty"`
	Note string `json:"note,omitempty"`
}

// learnInput is what the model is shown of the owner's feedback.
type learnInput struct {
	Feedback heard   `json:"feedback"`
	Earlier  []heard `json:"earlier"`
	// Preferences are those already remembered.
	Preferences string `json:"preferences"`
}

var learnSchema = map[string]any{"type": "object", "additionalProperties": false, "required": []string{"preference", "section", "said", "quote"},
	"properties": map[string]any{"preference": map[string]any{"type": "string"}, "said": map[string]any{"type": "boolean"},
		"quote":   map[string]any{"type": "string"},
		"section": map[string]any{"type": "string", "enum": preferenceSections}}}

// learn saves the lasting preference the owner's feedback shows, if any.
// It returns the model's failure, which the caller may try again: the
// feedback is kept with the earlier only once the model has answered.
func (m *Memory) learn(ctx context.Context, feedback contract.Feedback) error {
	limits := m.limits().Keep
	now := heard{Kind: feedback.Kind, Date: m.now().Format("2006-01-02"),
		Goal: textutil.Clip(textutil.Flatten(feedback.Task.Goal), limits.GoalChars), Note: textutil.Clip(feedback.Note, limits.NoteChars)}
	all := m.readHeard()
	var earlier []heard
	for _, h := range all {
		if h.Kind == now.Kind {
			earlier = append(earlier, h)
		}
	}
	earlier = earlier[max(0, len(earlier)-limits.FeedbackShown):]
	preferences, _ := m.Preferences()
	var answer struct {
		Preference string `json:"preference"`
		Said       bool   `json:"said"`
		Quote      string `json:"quote"`
		Section    string `json:"section"`
	}
	err := m.host.Ask(ctx, learnPurpose, provider.Question{
		Instructions: m.host.Prompt(learnPrompt), Input: learnInput{Feedback: now, Earlier: earlier, Preferences: preferences},
		Schema: learnSchema,
	}, &answer)
	if err != nil {
		m.host.Logger().Warn("could not read the owner's feedback", "error", err)
	}
	if unanswered(ctx, err) {
		return err
	}
	m.keepHeard(append(all, now))
	if err != nil || strings.TrimSpace(answer.Preference) == "" {
		return nil
	}
	// Only a note is in their words; a reaction is a pattern.
	var words []string
	if feedback.Kind == contract.FeedbackNote {
		words = []string{feedback.Note}
	}
	m.saveLearned(ctx, []learnedEntry{{Text: answer.Preference, Section: answer.Section,
		Said: answer.Said, Quote: answer.Quote}}, words)
	return nil
}

// currentKind is a kind of feedback as it is called now: versions before
// the kinds were renamed stored a disliked result as "thumbs-down" and a
// note as "issue".
func currentKind(kind string) string {
	switch kind {
	case "thumbs-down":
		return contract.FeedbackDisliked
	case "issue":
		return contract.FeedbackNote
	}
	return kind
}

// readHeard returns the feedback kept, oldest first.
func (m *Memory) readHeard() []heard {
	file, err := os.Open(filepath.Join(m.host.Dir(), feedbackFile))
	if err != nil {
		return nil
	}
	defer file.Close()
	var all []heard
	scanner := bufio.NewScanner(file)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		var h heard
		if json.Unmarshal(scanner.Bytes(), &h) == nil {
			h.Kind = currentKind(h.Kind)
			all = append(all, h)
		}
	}
	return all
}

// keepHeard keeps the latest keep.feedback_kept pieces of feedback.
func (m *Memory) keepHeard(all []heard) {
	path := filepath.Join(m.host.Dir(), feedbackFile)
	all = all[max(0, len(all)-m.limits().Keep.FeedbackKept):]
	var out strings.Builder
	for _, h := range all {
		line, _ := json.Marshal(h)
		out.Write(append(line, '\n'))
	}
	temporary := path + ".tmp"
	err := os.WriteFile(temporary, []byte(out.String()), 0o600)
	if err == nil {
		err = os.Rename(temporary, path)
	}
	if err != nil {
		m.host.Logger().Warn("could not keep the owner's feedback", "error", err)
	}
}
