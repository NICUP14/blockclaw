package memory

// What memory knows of the owner, and how it learns it.
//
// Every task starts with one section, "The owner" (Background): the rules
// for using it, read from /etc/claw/prompts/owner.md so the owner can
// change them, then who the owner is (the profile), the people and
// projects that come up most (the largest topics), and their preferences,
// under "How to write to me", "Corrections", "Attention" and "Choices".
// It is bounded and always in the same order, so it stays in the cached
// part of the context.
//
// Memory learns those preferences from what the owner does, never from
// what anyone else wrote. When a task ends, its end carries the owner's
// messages with their times (contract.TaskEnd). Each is noted in a short
// log of when the owner writes and how soon they answer (activity), and a
// task in which the owner wrote again after their request has its
// messages shown to the organise question the task's end asks anyway
// (organise.go). The model answers with preferences to keep: one the
// owner stated is saved as theirs ("you said"); one it read off how they
// behave is stamped sourceLearned. None of it is a permission: what Claw
// may do comes only from the owner's words in a task, and memory never
// writes the policy or the configuration.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/textutil"
)

const (
	// ownerPrompt names the rules of "The owner" in /etc/claw/prompts.
	ownerPrompt = "owner"
	// sourceLearned stamps a preference memory read off how the owner
	// behaves (a pattern, the times they write), not off their words.
	sourceLearned = "learned from how you use Claw"
	// activityFile is the log of when the owner writes, in the module's
	// folder.
	activityFile = "activity.jsonl"
)

// The sections of the preferences, in the order "The owner" shows them.
const (
	sectionWriting     = "How to write to me"
	sectionCorrections = "Corrections"
	sectionAttention   = "Attention"
	sectionChoices     = "Choices"
)

var preferenceSections = []string{sectionWriting, sectionCorrections, sectionAttention, sectionChoices}

// learnedKey marks a context in which memory saves what it read off the
// owner's behaviour: stamped sourceLearned.
type learnedKey struct{}

// ownerSection is "The owner", or "" without rules and data.
func (m *Memory) ownerSection() string {
	limits := m.limits().Owner
	var parts []string
	if rules := m.ownerRules(); rules != "" {
		parts = append(parts, rules)
	}
	m.mu.Lock()
	profile, _ := m.loadTopic(ProfileTopic)
	preferences, _ := m.loadTopic(PreferencesTopic)
	summaries, _ := m.summaries()
	m.mu.Unlock()

	if profile != nil {
		if body := flatBody(profile, limits.ProfileChars); body != "" {
			parts = append(parts, "## Who they are\n"+body)
		}
	}
	if people := mostUsed(summaries, limits.Topics); people != "" {
		parts = append(parts, "## People and projects that come up most\n"+people)
	}
	if preferences != nil {
		if body := preferencesBody(preferences, limits.PreferencesChars); body != "" {
			parts = append(parts, body)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "# The owner\n\n" + strings.Join(parts, "\n\n")
}

// ownerRules are the rules in owner.md, without their own title. Without a
// kernel, or without the file, there are none.
func (m *Memory) ownerRules() string {
	if m.host == nil {
		return ""
	}
	data, err := os.ReadFile(m.host.Prompt(ownerPrompt))
	if err != nil {
		return ""
	}
	text := strings.TrimSpace(string(data))
	if first, rest, _ := strings.Cut(text, "\n"); strings.HasPrefix(first, "# ") {
		text = strings.TrimSpace(rest)
	}
	return text
}

// flatBody lists a topic's entries without its section headings, within
// maxChars; what does not fit is named.
func flatBody(t *topic, maxChars int) string {
	var lines []string
	size, cut := 0, 0
	for _, s := range t.ordered() {
		for _, entry := range s.entries {
			line := "- " + forContext(entry)
			if size += len(line) + 1; size > maxChars {
				cut++
				continue
			}
			lines = append(lines, line)
		}
	}
	if cut > 0 {
		lines = append(lines, fmt.Sprintf("- (%s more)", plural(cut, "entry")))
	}
	return strings.Join(lines, "\n")
}

// preferencesBody writes the preferences under their sections, the known
// ones first in their order, then any other, within maxChars.
func preferencesBody(t *topic, maxChars int) string {
	var sections []*section
	for _, heading := range preferenceSections {
		if s := t.sectionFor(heading, false); s != nil {
			sections = append(sections, s)
		}
	}
	for _, s := range t.ordered() {
		if !slices.Contains(sections, s) {
			sections = append(sections, s)
		}
	}
	var out []string
	size, cut := 0, 0
	for _, s := range sections {
		var lines []string
		for _, entry := range s.entries {
			line := "- " + forContext(entry)
			if size += len(line) + 1; size > maxChars {
				cut++
				continue
			}
			lines = append(lines, line)
		}
		if len(lines) > 0 {
			out = append(out, "## "+textutil.Or(s.heading, "Other preferences")+"\n"+strings.Join(lines, "\n"))
		}
	}
	if cut > 0 {
		out = append(out, fmt.Sprintf("(%s more)", plural(cut, "preference")))
	}
	return strings.Join(out, "\n\n")
}

// mostUsed lists the topics with the most entries, the people, companies
// and projects that come up most, the largest first.
func mostUsed(summaries []topicSummary, most int) string {
	var candidates []topicSummary
	for _, s := range summaries {
		if !isFixed(s.Name) && s.Name != UnsortedTopic && s.Entries > 1 {
			candidates = append(candidates, s)
		}
	}
	slices.SortStableFunc(candidates, func(a, b topicSummary) int { return b.Entries - a.Entries })
	var lines []string
	for _, s := range candidates[:min(len(candidates), most)] {
		line := "- " + s.Title + " (" + s.Name + ")"
		if s.Description != "" {
			line += ": " + s.Description
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// --- learning ------------------------------------------------------------

// ownerInput is what the organise question is shown of the owner, when a
// task gave something to learn.
type ownerInput struct {
	// Messages are the task's, oldest first.
	Messages []ownerLine `json:"messages"`
	// Earlier are the owner's recent messages in other tasks: when they
	// wrote and how soon they answered, without their words.
	Earlier []ownerLine `json:"earlier"`
}

// ownerLine is one message of the owner as the model sees it.
type ownerLine struct {
	Text string `json:"text,omitempty"`
	// At is the local time it was written, such as "Mon 2026-11-30 09:14".
	At string `json:"at"`
	// Answers is the question it answered, AnsweredAfter how long after
	// it was asked.
	Answers       string `json:"answers,omitempty"`
	AnsweredAfter string `json:"answered_after,omitempty"`
	// New marks a message not shown before: what there is to learn from.
	New bool `json:"new,omitempty"`
}

// words returns the texts of the owner's messages shown, for the quotes
// of what is learned; none without them.
func (input *ownerInput) words() []string {
	if input == nil {
		return nil
	}
	var texts []string
	for _, line := range input.Messages {
		texts = append(texts, line.Text)
	}
	return texts
}

// learnedEntry is a preference the model read off the owner.
type learnedEntry struct {
	Text    string `json:"text"`
	Section string `json:"section"`
	// Said is set when it states the owner's own words, and Quote then
	// copies them; it counts only when the quote is in their message.
	Said  bool   `json:"said"`
	Quote string `json:"quote"`
}

// seen is one message in the activity log.
type seen struct {
	Task    int64     `json:"task"`
	At      time.Time `json:"at"`
	Key     string    `json:"key"`
	Answers string    `json:"answers,omitempty"`
	After   string    `json:"after,omitempty"`
}

// ownerToLearn returns what the organise question should be shown, or nil
// when there is nothing to learn: the owner wrote nothing new after their
// request. It also returns the activity log with the task's messages
// noted, for the caller to write once the question was answered (nil when
// the task has none).
func (m *Memory) ownerToLearn(task contract.TaskEnd) (*ownerInput, []seen) {
	if len(task.Messages) == 0 {
		return nil, nil
	}
	log := m.readActivity()
	known := map[string]bool{}
	var earlier []ownerLine
	for _, s := range log {
		known[s.Key] = true
		if s.Task != task.ID {
			earlier = append(earlier, ownerLine{At: m.localTime(s.At), Answers: s.Answers, AnsweredAfter: s.After})
		}
	}
	limits := m.limits().Owner
	input := &ownerInput{Earlier: earlier[max(0, len(earlier)-limits.MessagesShown):]}
	learn := false
	for i, message := range task.Messages {
		key := activityKey(task.ID, message)
		line := ownerLine{Text: textutil.Clip(message.Text, limits.MessageChars), At: m.localTime(message.At),
			Answers: textutil.Clip(textutil.Flatten(message.Answers), limits.MessageChars), New: !known[key]}
		if !message.Asked.IsZero() && message.At.After(message.Asked) {
			line.AnsweredAfter = message.At.Sub(message.Asked).Round(time.Minute).String()
		}
		if line.New {
			learn = learn || i > 0
			log = append(log, seen{Task: task.ID, At: message.At, Key: key, Answers: textutil.Clip(line.Answers, 100),
				After: line.AnsweredAfter})
			known[key] = true
		}
		input.Messages = append(input.Messages, line)
	}
	if !learn {
		return nil, log
	}
	return input, log
}

// localTime writes a time as the owner reads it, weekday first.
func (m *Memory) localTime(at time.Time) string {
	return at.In(m.now().Location()).Format("Mon 2006-01-02 15:04")
}

func activityKey(task int64, message contract.OwnerMessage) string {
	return fmt.Sprintf("%d/%d/%s", task, message.At.Unix(), textutil.Clip(message.Text, 40))
}

func (m *Memory) readActivity() []seen {
	file, err := os.Open(filepath.Join(m.host.Dir(), activityFile))
	if err != nil {
		return nil
	}
	defer file.Close()
	var log []seen
	scanner := bufio.NewScanner(file)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		var s seen
		if json.Unmarshal(scanner.Bytes(), &s) == nil {
			log = append(log, s)
		}
	}
	return log
}

func (m *Memory) writeActivity(log []seen) {
	log = log[max(0, len(log)-m.limits().Owner.MessagesKept):]
	var out strings.Builder
	for _, s := range log {
		line, _ := json.Marshal(s)
		out.Write(append(line, '\n'))
	}
	path := filepath.Join(m.host.Dir(), activityFile)
	err := os.WriteFile(path+".tmp", []byte(out.String()), 0o600)
	if err == nil {
		err = os.Rename(path+".tmp", path)
	}
	if err != nil {
		m.host.Logger().Warn("could not keep when the owner writes", "error", err)
	}
}

// saveLearned saves the preferences the model read off the owner, each
// under its section: as the owner's when it states their words and its
// quote is found in words, the owner's own messages; else stamped
// sourceLearned. Saving them does not make the preferences wait
// for another organise pass, which would cost a question for nothing.
func (m *Memory) saveLearned(ctx context.Context, learned []learnedEntry, words []string) {
	m.mu.Lock()
	_, waited := m.unfiled[PreferencesTopic]
	m.mu.Unlock()
	saved := 0
	most := m.limits().Owner.LearnedEntries
	for _, entry := range learned {
		if saved == most {
			break
		}
		section := sectionWriting
		for _, known := range preferenceSections {
			if strings.EqualFold(strings.TrimSpace(entry.Section), known) {
				section = known
			}
		}
		// Outside any task: the owner's own act, or what memory read off it.
		saveCtx := guard.WithOrigin(ctx, guard.Origin{})
		if !entry.Said || !textutil.Quoted(entry.Quote, words) {
			saveCtx = context.WithValue(saveCtx, learnedKey{}, true)
		}
		args, _ := json.Marshal(map[string]string{"text": entry.Text, "kind": KindPreference, "section": section})
		if result, err := m.Call(saveCtx, "save", args); err == nil && !result.IsError && strings.HasPrefix(result.Text(), "Remembered") {
			saved++
		}
	}
	if saved == 0 {
		return
	}
	m.mu.Lock()
	if !waited {
		delete(m.unfiled, PreferencesTopic)
		m.saveUnfiled()
	}
	m.mu.Unlock()
	m.host.Logger().Info("learned how the owner likes things", "preferences", saved)
}
