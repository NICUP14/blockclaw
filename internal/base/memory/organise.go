package memory

// The organise pass files what was saved into topics and sections. When a
// task that saved something ends (events.go), the fast model sees the
// topics it saved into and the index of all topics, and answers with how
// they should be laid out: which entries go in which topic and section,
// which say the same thing and become one, what each topic is called and
// covers. The tidy, at most once a week when Claw is idle, is the same
// pass over every topic, which may also drop entries that a newer one made
// stale, as long as a newer one of the same topic and section stays. A
// dropped entry is archived, not deleted (archive.go).
//
// The model only proposes; apply decides, with the same rules as the
// tools. It cannot write a word in the owner's name: an entry it merges
// is no more trusted than the least trusted of what it merged, the owner's
// profile and preferences take nothing but the owner's own words and lose
// nothing to other topics, and a pass that has seen anything read in an
// e-mail, page or file may move the owner's words but never reword or drop
// them. A description it writes after seeing such content is stamped so.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"blockclaw/internal/base/internal/toolcall"
	"blockclaw/internal/provider"
	"blockclaw/internal/textutil"
)

const (
	// organisePurpose books the pass's model calls in the budget.
	organisePurpose = "organise"
	// organisePrompt names the pass's instructions in /etc/claw/prompts.
	organisePrompt = "organise"
)

// organiseInput is what the model is shown.
type organiseInput struct {
	// Tidy allows dropping stale entries.
	Tidy   bool           `json:"tidy"`
	Today  string         `json:"today"`
	Index  []topicSummary `json:"index"`
	Topics []shownTopic   `json:"topics"`
	// Owner is what the owner wrote in the task that just ended, when
	// there is something to learn from it (owner.go).
	Owner *ownerInput `json:"owner,omitempty"`
}

type shownTopic struct {
	Topic       string `json:"topic"`
	Title       string `json:"title"`
	Description string `json:"description"`
	// Fixed marks the owner's profile and preferences.
	Fixed bool `json:"fixed,omitempty"`
	// Partial says that the topic has more entries than are shown.
	Partial  bool           `json:"partial,omitempty"`
	Sections []shownSection `json:"sections"`
}

type shownSection struct {
	Heading string       `json:"heading"`
	Entries []shownEntry `json:"entries"`
}

type shownEntry struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	Kind string `json:"kind"`
	Date string `json:"date,omitempty"`
	// Source is "owner", "task" or "content", the trust levels.
	Source string `json:"source"`
}

// organisePlan is the model's answer.
type organisePlan struct {
	Topics []plannedTopic `json:"topics"`
	Drop   []string       `json:"drop"`
	// Learned are the preferences read off the owner's messages.
	Learned []learnedEntry `json:"learned"`
}

type plannedTopic struct {
	Topic       string           `json:"topic"`
	Title       string           `json:"title"`
	Description string           `json:"description"`
	Sections    []plannedSection `json:"sections"`
}

type plannedSection struct {
	Heading string         `json:"heading"`
	Entries []plannedEntry `json:"entries"`
}

type plannedEntry struct {
	IDs  []string `json:"ids"`
	Text string   `json:"text"`
}

var planSchema = func() map[string]any {
	str := map[string]any{"type": "string"}
	// object takes its fields as name and schema in turn: the model
	// writes them in that order, the order the prompt describes them.
	object := func(fields ...any) map[string]any {
		properties := map[string]any{}
		required := make([]string, 0, len(fields)/2)
		for i := 0; i+1 < len(fields); i += 2 {
			name := fields[i].(string)
			properties[name] = fields[i+1]
			required = append(required, name)
		}
		return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
	}
	list := func(items any) map[string]any { return map[string]any{"type": "array", "items": items} }
	entry := object("ids", list(str), "text", str)
	section := object("heading", str, "entries", list(entry))
	planned := object("topic", str, "title", str, "description", str, "sections", list(section))
	learned := object("text", str, "section", map[string]any{"type": "string", "enum": preferenceSections},
		"said", map[string]any{"type": "boolean"}, "quote", str)
	return object("topics", list(planned), "learned", list(learned), "drop", list(str))
}()

// ref is an entry as it was shown.
type ref struct{ topic, section, entry string }

// question is one question of a pass and what its ids stand for.
type question struct {
	input organiseInput
	refs  map[string]ref
	// clean is set when nothing shown was read in a task's turns.
	clean bool
	// contentSource is the source of something shown that was, for the
	// stamp of a description written after seeing it.
	contentSource string
}

// organised is what a pass did.
type organised struct {
	moved, merged, mergedInto, dropped int
	// refused says why entries were left as they were.
	refused []string
	// written are the topics changed, and documents how to put them back.
	written   []string
	documents []document
	// partial names the topics shown in part, and unasked those not shown
	// at all for want of questions; a later pass takes them.
	partial, unasked []string
	// learned are the preferences the model read off the owner.
	learned []learnedEntry
}

// document is a topic's file as it was before a pass, for undoing it.
type document struct {
	Topic string `json:"topic"`
	// Text is the earlier content; "" means the topic did not exist.
	Text string `json:"text"`
	// Expect identifies what the pass wrote (contentHash): a topic changed
	// since is not put back.
	Expect string `json:"expect"`
}

func (o *organised) add(more organised) {
	o.moved += more.moved
	o.merged += more.merged
	o.mergedInto += more.mergedInto
	o.dropped += more.dropped
	o.refused = append(o.refused, more.refused...)
	o.written = append(o.written, more.written...)
	o.documents = append(o.documents, more.documents...)
	o.partial = append(o.partial, more.partial...)
	o.unasked = append(o.unasked, more.unasked...)
	o.learned = append(o.learned, more.learned...)
}

// organise runs the pass over the named topics, every topic when none are
// named, in at most questions questions. With owner, the first question
// also shows what the owner wrote, to learn from; it is asked even when
// no topic is shown. The caller holds m.organising.
func (m *Memory) organise(ctx context.Context, names []string, tidy bool, questions int, owner *ownerInput) (organised, error) {
	var done organised
	m.mu.Lock()
	asked, err := m.prepare(names, tidy, owner != nil)
	m.mu.Unlock()
	if err != nil {
		return done, err
	}
	if owner != nil {
		asked[0].input.Owner = owner
	}
	for i, q := range asked {
		if i >= questions {
			for _, shown := range q.input.Topics {
				done.unasked = append(done.unasked, shown.Topic)
			}
			continue
		}
		var plan organisePlan
		if err := m.host.Ask(ctx, organisePurpose, provider.Question{
			Instructions: m.host.Prompt(organisePrompt), Input: q.input, Schema: planSchema,
		}, &plan); err != nil {
			return done, err
		}
		m.mu.Lock()
		applied, err := m.apply(q, plan, tidy)
		m.mu.Unlock()
		if q.input.Owner != nil {
			applied.learned = plan.Learned
		}
		for _, shown := range q.input.Topics {
			if shown.Partial {
				applied.partial = append(applied.partial, shown.Topic)
			}
		}
		done.add(applied)
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

// prepare reads the topics to organise and splits them into questions of
// a bounded size, each with the index of every topic; with atLeastOne,
// there is a question even when no topic is shown. The caller holds mu.
func (m *Memory) prepare(names []string, tidy, atLeastOne bool) ([]*question, error) {
	root, err := m.openDir()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	all, err := m.allTopicsIn(root)
	if err != nil {
		return nil, err
	}
	today := m.now().Format("2006-01-02")

	// One question holds the entries whose JSON fits the input guard;
	// what does not waits for the next.
	most := m.host.InputBytes()
	var index []topicSummary
	indexFromContent := ""
	for _, t := range all {
		summary := topicSummary{Name: t.name, Title: t.displayTitle(), Description: t.displayDescription(), Entries: t.count()}
		index = append(index, summary)
		if _, stamp, ok := splitStamp(t.description); ok && stamp.fromContent() && indexFromContent == "" {
			indexFromContent = stamp.Source
		}
	}

	var chosen []*topic
	for _, t := range all {
		if len(names) == 0 || slices.Contains(names, t.name) {
			chosen = append(chosen, t)
		}
	}

	var asked []*question
	var current *question
	entriesShown := 0 // bytes of the entries the current question shows, as JSON
	next := 1
	start := func() {
		current = &question{input: organiseInput{Tidy: tidy, Today: today, Index: index}, refs: map[string]ref{},
			clean: indexFromContent == "", contentSource: indexFromContent}
		asked = append(asked, current)
		entriesShown = 0
	}
	for _, t := range chosen {
		size := topicSize(t, next)
		if current == nil || (entriesShown > 0 && entriesShown+size > most) {
			start()
		}
		view := shownTopic{Topic: t.name, Title: t.displayTitle(), Description: t.displayDescription(), Fixed: isFixed(t.name)}
		if _, stamp, ok := splitStamp(t.description); ok && stamp.fromContent() {
			current.sawContent(stamp.Source)
		}
		for _, s := range t.ordered() {
			section := shownSection{Heading: s.heading}
			for _, entry := range s.entries {
				id := fmt.Sprintf("e%d", next)
				shown := shownAs(entry, id)
				size := jsonSize(shown)
				if entriesShown+size > most && len(current.refs) > 0 {
					view.Partial = true
					continue
				}
				entriesShown += size
				next++
				current.refs[id] = ref{topic: t.name, section: s.heading, entry: entry}
				if _, stamp, stamped := splitStamp(entry); stamped && stamp.fromContent() {
					current.sawContent(stamp.Source)
				}
				section.Entries = append(section.Entries, shown)
			}
			if len(section.Entries) > 0 {
				view.Sections = append(view.Sections, section)
			}
		}
		current.input.Topics = append(current.input.Topics, view)
	}
	if current == nil && atLeastOne {
		start()
	}
	return asked, nil
}

func (q *question) sawContent(source string) {
	q.clean = false
	if q.contentSource == "" {
		q.contentSource = source
	}
}

// shownAs is an entry as a question shows it, under id.
func shownAs(entry, id string) shownEntry {
	plain, stamp, stamped := splitStamp(entry)
	shown := shownEntry{ID: id, Text: plain, Kind: KindFact, Source: trustName(trustOf(entry))}
	if stamped {
		shown.Kind, shown.Date = stamp.Kind, stamp.Date
	}
	return shown
}

// jsonSize is how many bytes v takes in a question, as JSON.
func jsonSize(v any) int {
	data, _ := json.Marshal(v)
	return len(data)
}

// newestThatFit returns the newest of items, oldest first, that together
// take at most most bytes in a question as a JSON list: the input guard
// on what earlier records a question shows. Each is shown whole.
func newestThatFit[T any](items []T, most int) []T {
	size := len("[]")
	first := len(items)
	for i := len(items) - 1; i >= 0; i-- {
		needed := jsonSize(items[i])
		if first < len(items) {
			needed += len(",")
		}
		if size+needed > most {
			break
		}
		size += needed
		first = i
	}
	return items[first:]
}

// topicSize is how many bytes a topic's entries take as a question shows
// them, numbered from next.
func topicSize(t *topic, next int) int {
	size := 0
	for _, s := range t.sections {
		for _, entry := range s.entries {
			size += jsonSize(shownAs(entry, fmt.Sprintf("e%d", next)))
			next++
		}
	}
	return size
}

func trustName(level trust) string {
	switch level {
	case trustOwner:
		return "owner"
	case trustTask:
		return "task"
	}
	return "content"
}

// isFixed names the owner's own topics, which keep their entries and take
// only the owner's words.
func isFixed(name string) bool { return name == ProfileTopic || name == PreferencesTopic }

// placement is where an entry goes.
type placement struct{ topic, section, entry string }

// apply carries out a plan as far as the rules allow, on the topics as they
// are now: an entry that changed since it was shown is left alone, and so
// is every entry the plan does not mention. The caller holds mu.
func (m *Memory) apply(q *question, plan organisePlan, tidy bool) (organised, error) {
	var done organised
	root, err := m.openDir()
	if err != nil {
		return done, err
	}
	defer root.Close()
	today := m.now().Format("2006-01-02")

	fresh := map[string]*topic{}
	before := map[string]string{}
	load := func(name string) (*topic, error) {
		if t, ok := fresh[name]; ok {
			return t, nil
		}
		content, err := m.readTopicIn(root, name)
		if err != nil {
			return nil, err
		}
		before[name] = content
		fresh[name] = parseTopic(name, content)
		return fresh[name], nil
	}
	for _, shown := range q.input.Topics {
		if _, err := load(shown.Topic); err != nil {
			return done, err
		}
	}
	used := map[string]bool{}
	take := func(id string) (ref, bool) {
		id = strings.TrimSpace(id)
		r, ok := q.refs[id]
		if !ok || used[id] || !fresh[r.topic].holds(r.entry) {
			return ref{}, false
		}
		used[id] = true
		return r, true
	}
	refuse := func(why string) {
		if !slices.Contains(done.refused, why) {
			done.refused = append(done.refused, why)
		}
	}

	var removals []ref
	var placements []placement
	// archived are the entries dropped, by the topic they leave.
	archived := map[string][]ref{}
	touched := map[string]bool{}
	planned := map[string][]string{}
	for _, pt := range plan.Topics {
		name := topicName(pt.Topic)
		if name == "" {
			refuse(fmt.Sprintf("%q is not a topic name", pt.Topic))
			continue
		}
		dest, err := load(name)
		if err != nil {
			return done, err
		}
		if m.describe(dest, pt, q, today) {
			touched[name] = true
		}
		for _, ps := range pt.Sections {
			heading := cleanHeading(ps.Heading)
			planned[name] = append(planned[name], heading)
			for _, pe := range ps.Entries {
				var refs []ref
				for _, id := range pe.IDs {
					if r, ok := take(id); ok {
						refs = append(refs, r)
					}
				}
				if len(refs) > 1 && strings.TrimSpace(pe.Text) != "" {
					merged, why := m.mergeEntries(refs, pe.Text, name, q.clean, today)
					if why == "" {
						removals = append(removals, refs...)
						placements = append(placements, placement{name, heading, merged})
						done.merged += len(refs)
						done.mergedInto++
						continue
					}
					refuse(why)
				}
				for _, r := range refs {
					if why := movable(r, name); why != "" {
						refuse(why)
						continue
					}
					removals = append(removals, r)
					placements = append(placements, placement{name, heading, r.entry})
					if r.topic != name || !strings.EqualFold(r.section, heading) {
						done.moved++
					}
				}
			}
		}
	}
	if tidy {
		// What the plan drops, of what it has not placed: an entry dropped
		// here does not survive to replace another.
		dropping := map[string]bool{}
		for _, id := range plan.Drop {
			if id = strings.TrimSpace(id); q.refs[id] != (ref{}) && !used[id] {
				dropping[id] = true
			}
		}
		for _, id := range plan.Drop {
			r, ok := take(id)
			if !ok {
				continue
			}
			if why := droppable(r, q.clean); why != "" {
				refuse(why)
				continue
			}
			if !replaced(q, strings.TrimSpace(id), dropping) {
				refuse("an entry is dropped as stale only while a newer one of its topic and section stays")
				continue
			}
			removals = append(removals, r)
			archived[r.topic] = append(archived[r.topic], r)
			done.dropped++
		}
	}

	for _, r := range removals {
		fresh[r.topic].remove(r.entry)
		touched[r.topic] = true
	}
	gaining := map[string]bool{}
	for _, p := range placements {
		fresh[p.topic].add(p.section, p.entry)
		touched[p.topic], gaining[p.topic] = true, true
	}
	for name, headings := range planned {
		fresh[name].reorder(headings)
	}
	for name, entries := range archived {
		into, err := load(archiveOf(name))
		if err != nil {
			return done, err
		}
		archive(into, fresh[name], entries, today)
		touched[into.name], gaining[into.name] = true, true
	}
	return done, m.write(root, fresh, before, touched, gaining, &done)
}

// write saves the topics a plan changed: those that gain entries first, so
// that a crash between two files can double an entry but never lose one.
func (m *Memory) write(root *os.Root, fresh map[string]*topic, before map[string]string,
	touched, gaining map[string]bool, done *organised) error {
	var names []string
	for name := range touched {
		names = append(names, name)
	}
	sort.Slice(names, func(a, b int) bool {
		if gaining[names[a]] != gaining[names[b]] {
			return gaining[names[a]]
		}
		return names[a] < names[b]
	})
	for _, name := range names {
		t := fresh[name]
		after := ""
		if t.count() > 0 {
			after = t.render()
		}
		unchanged := before[name] == "" && after == ""
		if before[name] != "" && after != "" {
			unchanged = parseTopic(name, before[name]).render() == after
		}
		if unchanged {
			continue
		}
		if err := writeTopicIn(root, t); err != nil {
			return err
		}
		done.written = append(done.written, name)
		done.documents = append(done.documents, document{Topic: name, Text: before[name], Expect: contentHash(after)})
	}
	return m.sync(done.written...)
}

// describe sets a topic's title and description from the plan, and reports
// whether either changed. The owner's own topics keep theirs. After seeing
// content read somewhere, the description is stamped with where from.
func (m *Memory) describe(t *topic, pt plannedTopic, q *question, today string) bool {
	if isFixed(t.name) {
		return false
	}
	limits := m.limits().Topics
	title := textutil.Clip(cleanHeading(pt.Title), limits.TitleChars)
	description := textutil.Clip(textutil.Flatten(anyComment.ReplaceAllString(pt.Description, " ")), limits.DescriptionChars)
	changed := false
	if title != "" && title != t.title {
		t.title, changed = title, true
	}
	if plain, _, _ := splitStamp(t.description); description != "" && description != plain {
		t.description, changed = description, true
	}
	if changed && !q.clean {
		plain, _, _ := splitStamp(t.description)
		t.description = strings.TrimSpace(plain + " " + Stamp{Kind: kindTopic, Date: today, Source: q.contentSource}.String())
	}
	return changed
}

// topicName is the topic a plan names, or "" for a name that cannot be one.
func topicName(name string) string {
	name = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(name), topicExt))
	slug := Slug(name)
	if slug == fallbackSlug && !strings.EqualFold(name, fallbackSlug) {
		return ""
	}
	return slug
}

// movable says why an entry may not go to a topic, or "".
func movable(r ref, dest string) string {
	switch {
	case isFixed(r.topic) && dest != r.topic:
		return "the owner's profile and preferences keep their entries"
	case isFixed(dest) && dest != r.topic && trustOf(r.entry) != trustOwner:
		return "the profile and preferences take only the owner's own words"
	}
	return ""
}

// droppable says why an entry may not be dropped, or "".
func droppable(r ref, clean bool) string {
	switch {
	case isFixed(r.topic):
		return "the owner's profile and preferences lose nothing to a tidy"
	case trustOf(r.entry) == trustOwner && !clean:
		return "the owner's own words are not dropped by a pass that saw content read somewhere"
	}
	return ""
}

// replaced reports whether the entry shown as id has one that replaces it
// and survives the pass: another entry shown in the same topic and section,
// dated the same day or later, that the plan does not drop. A tidy drops an
// entry only because a newer one made it stale; without that one, the drop
// would lose the fact. The plan does not say which entry replaces which, so
// any newer one of the section counts. Entries whose dates cannot be read
// count as older than every dated one.
func replaced(q *question, id string, dropping map[string]bool) bool {
	stale := q.refs[id]
	date := entryDate(stale.entry)
	for other, r := range q.refs {
		if other == id || dropping[other] || r.topic != stale.topic || r.section != stale.section {
			continue
		}
		if entryDate(r.entry) >= date {
			return true
		}
	}
	return false
}

// entryDate is the date an entry is stamped with, or "" when it has none.
func entryDate(entry string) string {
	_, stamp, _ := splitStamp(entry)
	return stamp.Date
}

// mergeEntries makes one entry of several, or says why it may not.
func (m *Memory) mergeEntries(refs []ref, text, dest string, clean bool, today string) (string, string) {
	entries := make([]string, len(refs))
	owners := 0
	for i, r := range refs {
		entries[i] = r.entry
		if trustOf(r.entry) == trustOwner {
			owners++
		}
		if isFixed(r.topic) && r.topic != dest {
			return "", "the owner's profile and preferences keep their entries"
		}
	}
	switch {
	case owners > 0 && owners < len(refs):
		return "", "the owner's own words are not merged with anything else"
	case owners > 0 && !clean:
		return "", "the owner's own words are not reworded by a pass that saw content read somewhere"
	case isFixed(dest) && owners < len(refs):
		return "", "the profile and preferences take only the owner's own words"
	}
	fact, err := m.cleanFact(text)
	if err != nil {
		return "", "a merged entry must be a short fact"
	}
	return fact + " " + mergedStamp(entries, today).String(), ""
}

// reorder puts the named sections first, in the order given.
func (t *topic) reorder(headings []string) {
	var ordered []*section
	for _, heading := range headings {
		if s := t.sectionFor(heading, false); s != nil && !slices.Contains(ordered, s) {
			ordered = append(ordered, s)
		}
	}
	for _, s := range t.sections {
		if !slices.Contains(ordered, s) {
			ordered = append(ordered, s)
		}
	}
	t.sections = ordered
}

// contentHash identifies a topic's content; "" is a topic that is not there.
func contentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:8])
}

// summary says in a line what a pass did.
func (o organised) summary() string {
	var parts []string
	if o.moved > 0 {
		parts = append(parts, "filed "+toolcall.Plural(o.moved, "entry"))
	}
	if o.merged > 0 {
		parts = append(parts, fmt.Sprintf("merged %d into %d", o.merged, o.mergedInto))
	}
	if o.dropped > 0 {
		parts = append(parts, "archived "+toolcall.Plural(o.dropped, "stale entry"))
	}
	text := "Nothing needed changing."
	topics := slices.DeleteFunc(slices.Clone(o.written), isArchive)
	if len(topics) > 0 {
		text = fmt.Sprintf("Organised %s (%s): %s.", toolcall.Plural(len(topics), "topic"), strings.Join(topics, ", "),
			textutil.Or(strings.Join(parts, ", "), "renamed or reordered"))
	}
	if len(o.refused) > 0 {
		text += " Left as they were, because " + strings.Join(o.refused, "; ") + "."
	}
	if waiting := append(append([]string(nil), o.partial...), o.unasked...); len(waiting) > 0 {
		text += fmt.Sprintf(" Not looked at yet, for size: %s.", strings.Join(waiting, ", "))
	}
	return text
}
