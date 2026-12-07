package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"blockclaw/internal/base/internal/atomicfile"
	"blockclaw/internal/base/internal/toolcall"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/textutil"
)

const saveSchema = `{
	"type": "object",
	"properties": {
		"text": {
			"type": "string",
			"description": "The fact to remember."
		},
		"topic": {
			"type": "string",
			"description": "The topic it belongs to: one per company, project, person, place or subject, such as \"northwind-ltd\" or \"house-renovation\". A new name creates the topic. A chat's own topic is named after the chat. Without a topic the fact waits in \"unsorted\" until it is filed."
		},
		"section": {
			"type": "string",
			"description": "The section of the topic it goes under, such as \"People\", \"Equipment\", \"Prices\" or \"Decisions\"."
		},
		"kind": {
			"type": "string",
			"enum": ["profile", "preference", "person", "date", "fact"],
			"description": "profile: who the owner is (name, language, family, work, home), always kept in topic profile; preference: how the owner wants things done, always kept in topic preferences; person: someone in the owner's life or work; date: a deadline, appointment or anniversary; fact: anything else (default). Profile and preference only hold what the owner said."
		},
		"replaces": {
			"type": "string",
			"description": "Words that identify an older entry this fact corrects or updates. That entry is removed and the fact takes its place, in its topic and section and as its kind, unless it holds the owner's own words and this fact was read in an e-mail or on a page."
		}
	},
	"required": ["text"],
	"additionalProperties": false
}`

const forgetSchema = `{
	"type": "object",
	"properties": {
		"text": {
			"type": "string",
			"description": "Words that identify the entry or entries to delete. An entry is deleted when it contains every one of these words, in any order, ignoring case."
		},
		"exact": {
			"type": "boolean",
			"description": "Delete only an entry that is exactly this text."
		},
		"topic": {
			"type": "string",
			"description": "Only in this topic. Without it, every topic."
		}
	},
	"required": ["text"],
	"additionalProperties": false
}`

const restoreSchema = `{
	"type": "object",
	"properties": {
		"lines": {
			"type": "array",
			"items": {
				"type": "object",
				"properties": {"topic": {"type": "string"}, "section": {"type": "string"}, "line": {"type": "string"}},
				"required": ["topic", "line"],
				"additionalProperties": false
			},
			"description": "Entries to put back, as forget or save returned them for undoing."
		},
		"documents": {
			"type": "array",
			"items": {
				"type": "object",
				"properties": {"topic": {"type": "string"}, "text": {"type": "string"}, "expect": {"type": "string"}},
				"required": ["topic", "text", "expect"],
				"additionalProperties": false
			},
			"description": "Whole topics to put back, as organise returned them for undoing."
		}
	},
	"additionalProperties": false
}`

const recentSchema = `{
	"type": "object",
	"properties": {
		"days": {"type": "integer", "minimum": 1, "maximum": 90, "description": "How many days back; defaults to 1"}
	},
	"additionalProperties": false
}`

const searchSchema = `{
	"type": "object",
	"properties": {
		"query": {
			"type": "string",
			"description": "Keywords to look for, for example a name, a place or a subject."
		},
		"limit": {
			"type": "integer",
			"minimum": 1,
			"maximum": 30,
			"description": "Maximum number of entries to return. Default 8."
		}
	},
	"required": ["query"],
	"additionalProperties": false
}`

const readSchema = `{
	"type": "object",
	"properties": {
		"topic": {
			"type": "string",
			"description": "The topic to read, by name as the index lists it: \"profile\", \"preferences\", a chat's name, or any other topic."
		}
	},
	"required": ["topic"],
	"additionalProperties": false
}`

const organiseSchema = `{
	"type": "object",
	"properties": {
		"topics": {
			"type": "array",
			"items": {"type": "string"},
			"description": "The topics to organise. Without any, every topic."
		},
		"tidy": {
			"type": "boolean",
			"description": "Also archive entries that a newer one has made stale. Merging and moving happen either way."
		}
	},
	"additionalProperties": false
}`

// Name implements contract.Builtin.
func (m *Memory) Name() string { return Name }

// Description implements contract.Builtin.
func (m *Memory) Description() string {
	return "Long-term memory: what is known about the owner, their work, the people, companies, projects and tools in it, " +
		"and how they like things done, kept as one document per topic with the facts grouped under sections. " +
		"Save facts into topics, read a topic whole, search, and forget."
}

// Tools implements contract.Builtin.
func (m *Memory) Tools() []contract.Tool {
	return []contract.Tool{
		{
			Name: "save",
			Description: "Remember one durable fact, filed under a topic and a section: about the owner, a person, a company, a project, a date, a decision or a preference. " +
				"A fact already remembered is not stored twice.",
			Schema: json.RawMessage(saveSchema),
			Effect: guard.Local,
		},
		{
			Name:        "forget",
			Description: "Delete remembered entries that contain every given word, from any topic or from the one named, archived entries included. Returns the deleted entries. If more than a few match, nothing is deleted and the candidates are returned.",
			Schema:      json.RawMessage(forgetSchema),
			Effect:      guard.Local,
		},
		{
			Name: "search",
			Description: "Keyword search over everything remembered. Returns the best matching entries grouped by topic and section, and topics whose title or description match. Entries with all the words come first; if there are none, entries with some of them. " +
				"It also finds the entries a tidy archived as stale, which no task is shown: they are grouped under archive/<topic> and a section that says the day they were archived.",
			Schema: json.RawMessage(searchSchema),
			Effect: guard.Read,
		},
		{
			Name:        "read",
			Description: "Read one whole topic: its title, what it covers, and every entry by section. A long topic is cut, and says where.",
			Schema:      json.RawMessage(readSchema),
			Effect:      guard.Read,
		},
		{
			Name:        "recent",
			Description: "List what was remembered in the last days, newest first, with its topic and where each fact came from.",
			Schema:      json.RawMessage(recentSchema),
			Effect:      guard.Read,
		},
		{
			Name: "organise",
			Description: "Have the topics reorganised: entries moved to the topic and section they belong to, entries that say the same thing merged, topics titled and described. " +
				"It runs on its own after every task that saved something. Returns what changed.",
			Schema: json.RawMessage(organiseSchema),
			Effect: guard.Local,
		},
		{
			Name:        "restore",
			Description: "What the owner's Undo runs to put back entries or topics exactly as they were before a forget, a replacement or an organise. It is refused in a task.",
			Schema:      json.RawMessage(restoreSchema),
			Effect:      guard.Local,
		},
	}
}

// Call implements contract.Builtin.
func (m *Memory) Call(ctx context.Context, tool string, args json.RawMessage) (contract.Result, error) {
	if tool == "organise" {
		// It asks the model, which takes a while: it takes the lock only
		// to read and to write.
		return m.toolOrganise(ctx, args)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch tool {
	case "save":
		return m.toolSave(ctx, args)
	case "forget":
		return m.toolForget(args)
	case "restore":
		return m.toolRestore(ctx, args)
	case "recent":
		return toolcall.Result(m.toolRecent(args))
	case "search":
		return toolcall.Result(m.toolSearch(args))
	case "read":
		return toolcall.Result(m.toolRead(args))
	}
	return contract.ErrorResult(fmt.Sprintf("memory has no tool %q: its tools are save, forget, search, read, recent, organise and restore", tool)), nil
}

func (m *Memory) toolSave(ctx context.Context, raw json.RawMessage) (contract.Result, error) {
	var l lesson
	if err := toolcall.Decode(raw, &l); err != nil {
		return toolcall.Result("", err)
	}
	result, _, err := m.remember(fromOrigin(guard.OriginFrom(ctx)), l)
	return result, err
}

// lesson is one fact to remember, as the save tool takes it. Said and
// Quote are set only by a lesson learned off the owner (owner.go), never
// by the tool.
type lesson struct {
	Text     string `json:"text"`
	Topic    string `json:"topic"`
	Section  string `json:"section"`
	Kind     string `json:"kind"`
	Replaces string `json:"replaces"`
	Said     bool   `json:"-"`
	Quote    string `json:"-"`
}

// remember saves one lesson from src: the only writer of new entries, and
// the only place a stamp is decided (from.source). saved is set when it
// was stored; a lesson refused or already remembered is not. The caller
// holds mu.
func (m *Memory) remember(src from, l lesson) (result contract.Result, saved bool, err error) {
	kind := l.Kind
	if kind == "" {
		kind = KindFact
	}
	if !slices.Contains(kinds, kind) {
		result, err = toolcall.Result("", toolcall.Problemf("kind %q must be one of %s", kind, strings.Join(kinds, ", ")))
		return result, false, err
	}
	name := ""
	if strings.TrimSpace(l.Topic) != "" {
		if name = topicName(l.Topic); name == "" {
			result, err = toolcall.Result("", toolcall.Problemf("%q is not a topic name: use a few words such as northwind-ltd", l.Topic))
			return result, false, err
		}
	}
	// The owner's own topics and kinds go together.
	switch {
	case kind == KindProfile:
		name = ProfileTopic
	case kind == KindPreference:
		name = PreferencesTopic
	case name == ProfileTopic:
		kind = KindProfile
	case name == PreferencesTopic:
		kind = KindPreference
	}
	stamp := Stamp{Kind: kind, Date: m.now().Format("2006-01-02"), Source: src.source(l)}
	replaced, kept, err := m.replacements(l.Replaces, stamp)
	if err != nil {
		result, err = toolcall.Result("", err)
		return result, false, err
	}
	// A correction takes the place of what it corrects: the topic and
	// section the replaced entries are in, and their kind, when they are
	// all in one.
	at, heading, replacedKind := whereFrom(replaced)
	if replacedKind != "" {
		kind = replacedKind
	}
	if name == "" {
		name = textutil.Or(at, UnsortedTopic)
	}
	// The profile and preferences hold nothing but their own kind, which
	// only the owner's words may be.
	switch {
	case name == ProfileTopic:
		kind = KindProfile
	case name == PreferencesTopic:
		kind = KindPreference
	case kind == KindProfile || kind == KindPreference:
		kind = KindFact // a correction of the profile, filed elsewhere, is a plain fact
	}
	stamp.Kind = kind
	if (kind == KindProfile || kind == KindPreference) && stamp.fromContent() {
		result, err = toolcall.Result("", toolcall.Problemf("the profile and preferences hold only what the owner said; this task has read an e-mail, page or file, so save it as a fact"))
		return result, false, err
	}
	if section := cleanHeading(l.Section); section != "" || at != name {
		heading = section
	}
	fact, err := m.cleanFact(l.Text)
	if err != nil {
		result, err = toolcall.Result("", err)
		return result, false, err
	}

	if where, err := m.whereIs(fact); err != nil {
		return contract.Result{}, false, err
	} else if where != "" && !slices.ContainsFunc(replaced, func(old located) bool { plain, _, _ := splitStamp(old.fact); return plain == fact }) {
		return contract.TextResult(fmt.Sprintf("Already remembered in %s.", where)), false, nil
	}
	entry := fact + " " + stamp.String()
	if err := m.deleteEntries(replaced); err != nil {
		return contract.Result{}, false, err
	}
	if _, err := m.addEntry(name, heading, fact, entry); err != nil {
		return contract.Result{}, false, err
	}
	if err := m.sync(append(topicsOf(replaced), name)...); err != nil {
		return contract.Result{}, false, err
	}
	m.markUnfiled(src.task, name)

	answer := fmt.Sprintf("Remembered in %s (%s): %s", place(name, heading), kind, fact)
	for _, old := range replaced {
		answer += "\nReplaced: " + describe(old.fact)
	}
	for _, old := range kept {
		answer += "\nKept, because the owner said it and this was only read: " + describe(old.fact)
	}
	result = contract.TextResult(answer)
	result.Reverse = []contract.Call{toolcall.Call(Name, "forget", map[string]any{"text": entry, "exact": true, "topic": name})}
	if len(replaced) > 0 {
		result.Reverse = append(result.Reverse, restoreCall(replaced))
	}
	return result, true, nil
}

// rememberAll remembers lessons from src until most are saved, for the
// routes that learn several at once without a tool call (keep, the
// owner's preferences). It takes mu for each, and returns how many were
// saved. What is refused or fails is only logged: no one waits on it.
func (m *Memory) rememberAll(src from, lessons []lesson, most int) int {
	saved := 0
	for _, l := range lessons {
		if saved == most {
			break
		}
		m.mu.Lock()
		result, ok, err := m.remember(src, l)
		m.mu.Unlock()
		switch {
		case err != nil:
			m.host.Logger().Warn("memory could not save what it learned", "task", src.task, "error", err)
		case result.IsError:
			m.host.Logger().Info("memory did not save what it learned", "task", src.task, "reason", result.Text())
		case ok:
			saved++
		}
	}
	return saved
}

// place names a topic and section as the owner reads it: "topic › Section".
func place(topic, section string) string {
	if section == "" {
		return topic
	}
	return topic + " › " + section
}

// replacements finds the entries a new fact replaces, named by words. An
// entry goes unless the owner said it and the new fact was only read
// somewhere: the owner's own words are never overruled by an e-mail or a
// page. Such an entry is kept, and both stand, each with its source.
func (m *Memory) replacements(words string, stamp Stamp) (replaced, kept []located, err error) {
	folded := textutil.Words(textutil.Fold(words))
	if len(folded) == 0 {
		return nil, nil, nil
	}
	found, err := m.entriesContaining(folded, false)
	if err != nil {
		return nil, nil, err
	}
	if len(found) > m.limits().Tools.ForgetMost {
		return nil, nil, toolcall.Problemf("replaces matches %d entries; add words so it names the one this fact corrects", len(found))
	}
	for _, old := range found {
		if stamp.fromContent() && trustOf(old.fact) != trustContent {
			kept = append(kept, old)
			continue
		}
		replaced = append(replaced, old)
	}
	return replaced, kept, nil
}

// whereFrom returns the topic and section entries are in when they are all
// in one, else "", and their kind when they all have the same stamped one,
// else "".
func whereFrom(lines []located) (topic, section, kind string) {
	for i, line := range lines {
		_, stamp, stamped := splitStamp(line.fact)
		lineKind := ""
		if stamped && slices.Contains(kinds, stamp.Kind) {
			lineKind = stamp.Kind
		}
		if i == 0 {
			topic, section, kind = line.topic, line.section, lineKind
			continue
		}
		if line.topic != topic {
			return "", "", ""
		}
		if line.section != section {
			section = ""
		}
		if lineKind != kind {
			kind = ""
		}
	}
	return topic, section, kind
}

// restoreCall is the call that puts deleted entries back.
func restoreCall(lines []located) contract.Call {
	restore := make([]map[string]string, len(lines))
	for i, line := range lines {
		restore[i] = map[string]string{"topic": line.topic, "section": line.section, "line": line.fact}
	}
	return toolcall.Call(Name, "restore", map[string]any{"lines": restore})
}

// cleanFact turns what the model sent into the text of one entry.
func (m *Memory) cleanFact(text string) (string, error) {
	// A stamp is the kernel's to write: one sent by the model could claim
	// that the owner said something they never said.
	fact := textutil.Flatten(anyComment.ReplaceAllString(text, " "))
	// The model sometimes sends the line as it would appear in the topic.
	fact = strings.TrimSpace(strings.TrimPrefix(fact, "- "))
	if !textutil.HasWords(fact) {
		return "", toolcall.Problemf("there is nothing to remember: text holds no words")
	}
	if length, most := utf8.RuneCountInString(fact), m.limits().Tools.FactChars; length > most {
		return "", toolcall.Problemf("text is %d characters long; memory holds short facts of at most %d: save the essence, or keep the full text in a file", length, most)
	}
	return fact, nil
}

func (m *Memory) toolForget(raw json.RawMessage) (contract.Result, error) {
	var args struct {
		Text  string `json:"text"`
		Exact bool   `json:"exact"`
		Topic string `json:"topic"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return toolcall.Result("", err)
	}
	words := textutil.Words(textutil.Fold(args.Text))
	if len(words) == 0 {
		return toolcall.Result("", toolcall.Problemf("text holds no words: say which words the entry to forget contains"))
	}
	found, err := m.entriesContaining(words, true)
	if err != nil {
		return contract.Result{}, err
	}
	if args.Topic != "" {
		name, err := m.findTopic(args.Topic)
		if err != nil {
			return toolcall.Result("", err)
		}
		found = slices.DeleteFunc(found, func(line located) bool { return line.topic != name && line.topic != archiveOf(name) })
	}
	if args.Exact {
		var exact []located
		for _, candidate := range found {
			if plain, _, _ := splitStamp(candidate.fact); candidate.fact == strings.TrimSpace(args.Text) || plain == strings.TrimSpace(args.Text) {
				exact = append(exact, candidate)
			}
		}
		found = exact
	}
	switch {
	case len(found) == 0:
		return toolcall.Result("", toolcall.Problemf("nothing remembered contains all of these words: %s. Use search to see how the entry is worded", strings.Join(words, " ")))
	case len(found) > m.limits().Tools.ForgetMost:
		return toolcall.Result("", toolcall.Problemf("%d entries match, which is too many to forget at once; nothing was deleted. Add words to pick the ones you mean:\n%s",
			len(found), formatLocated(found, m.limits().Tools.ForgetShown)))
	}
	if err := m.deleteEntries(found); err != nil {
		return contract.Result{}, err
	}
	if err := m.sync(topicsOf(found)...); err != nil {
		return contract.Result{}, err
	}
	result := contract.TextResult(fmt.Sprintf("Forgot %s:\n%s", toolcall.Plural(len(found), "entry"), formatLocated(found, len(found))))
	result.Reverse = []contract.Call{restoreCall(found)}
	return result, nil
}

func (m *Memory) toolRestore(ctx context.Context, raw json.RawMessage) (contract.Result, error) {
	var args struct {
		Lines []struct {
			Topic   string `json:"topic"`
			Section string `json:"section"`
			Line    string `json:"line"`
		} `json:"lines"`
		Documents []document `json:"documents"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return toolcall.Result("", err)
	}
	// Restored entries keep their stamps as they were, so restoring is for
	// the owner's Undo alone, outside any task: in a task it would let the
	// agent write an entry that claims to be the owner's own.
	if guard.OriginFrom(ctx).TaskID != 0 {
		return toolcall.Result("", toolcall.Problemf("restore only undoes, through the owner's Undo button; use save"))
	}
	var restored []located
	for _, line := range args.Lines {
		if !validName(line.Topic) {
			return toolcall.Result("", toolcall.Problemf("%q is not a topic name", line.Topic))
		}
		text := textutil.Flatten(line.Line)
		if fact, ok := factOf("- " + text); ok {
			plain, _, _ := splitStamp(fact)
			heading := cleanHeading(line.Section)
			if _, err := m.addEntry(line.Topic, heading, plain, fact); err != nil {
				return contract.Result{}, err
			}
			restored = append(restored, located{topic: line.Topic, section: heading, fact: fact})
		}
	}
	var answer []string
	if len(restored) > 0 {
		answer = append(answer, fmt.Sprintf("Put back %s:\n%s", toolcall.Plural(len(restored), "entry"), formatLocated(restored, len(restored))))
	}
	putBack, err := m.restoreDocuments(args.Documents)
	if err != nil {
		return toolcall.Result("", err)
	}
	answer = append(answer, putBack...)
	if len(answer) == 0 {
		return toolcall.Result("", toolcall.Problemf("there was nothing to put back"))
	}
	written := topicsOf(restored)
	for _, doc := range args.Documents {
		written = append(written, doc.Topic)
	}
	if err := m.sync(written...); err != nil {
		return contract.Result{}, err
	}
	// Entries put back are organised again, except into an archive;
	// topics put back as they were before an organise pass are not, or
	// the pass would be redone.
	m.markUnfiled(guard.OriginFrom(ctx).TaskID, slices.DeleteFunc(topicsOf(restored), isArchive)...)
	reverse := make([]contract.Call, len(restored))
	for i, line := range restored {
		reverse[i] = toolcall.Call(Name, "forget", map[string]any{"text": line.fact, "exact": true, "topic": line.topic})
	}
	result := contract.TextResult(strings.Join(answer, "\n"))
	result.Reverse = reverse
	return result, nil
}

// restoreDocuments puts whole topics back as they were before an organise
// pass, each only while it still holds what the pass wrote.
func (m *Memory) restoreDocuments(documents []document) ([]string, error) {
	if len(documents) == 0 {
		return nil, nil
	}
	root, err := m.openDir()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var answer []string
	var changed []string
	for _, doc := range documents {
		if !validName(doc.Topic) {
			return nil, toolcall.Problemf("%q is not a topic name", doc.Topic)
		}
		if int64(len(doc.Text)) > m.limits().topicBytes() {
			return nil, toolcall.Problemf("topic %s is too large to put back", doc.Topic)
		}
		current, err := m.readTopicIn(root, doc.Topic)
		if err != nil {
			return nil, err
		}
		if contentHash(current) != doc.Expect {
			changed = append(changed, doc.Topic)
			continue
		}
		if doc.Text == "" {
			err = root.Remove(doc.Topic + topicExt)
			if errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		} else if err = makeFolderFor(root, doc.Topic); err == nil {
			err = atomicfile.Write(root, doc.Topic+topicExt, []byte(doc.Text), topicFilePerm)
		}
		if err != nil {
			return nil, err
		}
		answer = append(answer, "Put back topic "+doc.Topic+" as it was.")
	}
	if len(changed) > 0 {
		answer = append(answer, "Not put back, because they changed since: "+strings.Join(changed, ", ")+".")
	}
	return answer, nil
}

// validTopicName accepts the plain file names topics have.
func validTopicName(name string) bool {
	return name != "" && !strings.HasPrefix(name, ".") && !strings.ContainsAny(name, "/\\\x00") && Slug(name) == name
}

func (m *Memory) toolRecent(raw json.RawMessage) (string, error) {
	var args struct {
		Days int `json:"days"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return "", err
	}
	days := max(args.Days, 1)
	lines, err := m.stampedSince(m.now().AddDate(0, 0, -days))
	if err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return fmt.Sprintf("Nothing was remembered in the last %s.", toolcall.Plural(days, "day")), nil
	}
	var out strings.Builder
	for _, line := range lines {
		fmt.Fprintf(&out, "[%s] %s\n", place(line.topic, line.section), describe(line.fact))
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

// stampedSince returns the stamped entries dated on or after since, newest
// first.
func (m *Memory) stampedSince(since time.Time) ([]located, error) {
	root, err := m.openDir()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	topics, err := m.allTopicsIn(root)
	if err != nil {
		return nil, err
	}
	cutoff := since.Format("2006-01-02")
	var lines []located
	for _, t := range topics {
		for _, s := range t.ordered() {
			for _, entry := range s.entries {
				if _, stamp, ok := splitStamp(entry); ok && stamp.Kind != kindTopic && stamp.Date >= cutoff {
					lines = append(lines, located{topic: t.name, section: s.heading, fact: entry})
				}
			}
		}
	}
	slices.SortStableFunc(lines, func(a, b located) int {
		_, x, _ := splitStamp(a.fact)
		_, y, _ := splitStamp(b.fact)
		return strings.Compare(y.Date, x.Date)
	})
	return lines, nil
}

func formatLocated(found []located, limit int) string {
	var out strings.Builder
	for i, f := range found {
		if i == limit {
			fmt.Fprintf(&out, "… and %d more\n", len(found)-limit)
			break
		}
		fmt.Fprintf(&out, "[%s] %s\n", place(f.topic, f.section), describe(f.fact))
	}
	return strings.TrimRight(out.String(), "\n")
}

func (m *Memory) toolSearch(raw json.RawMessage) (string, error) {
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return "", err
	}
	lines, err := m.search(args.Query, args.Limit)
	if err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", toolcall.Problemf("nothing remembered matches %q", textutil.Clip(textutil.Flatten(args.Query), 80))
	}
	return grouped(lines), nil
}

// grouped writes found entries under their topic and section, the groups
// in the order of their best match.
func grouped(lines []Line) string {
	var order []string
	groups := map[string][]string{}
	for _, line := range lines {
		key := place(line.Topic, line.Section)
		text := "- " + line.Display()
		if line.Head {
			key = line.Topic
			text = "- the topic itself: " + line.Text + " (memory.read reads it whole)"
		}
		if _, seen := groups[key]; !seen {
			order = append(order, key)
		}
		groups[key] = append(groups[key], text)
	}
	var out strings.Builder
	for i, key := range order {
		if i > 0 {
			out.WriteString("\n")
		}
		out.WriteString("[" + key + "]\n" + strings.Join(groups[key], "\n") + "\n")
	}
	return strings.TrimRight(out.String(), "\n")
}

func (m *Memory) toolRead(raw json.RawMessage) (string, error) {
	var args struct {
		Topic string `json:"topic"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return "", err
	}
	name, err := m.findTopic(args.Topic)
	if err != nil {
		return "", err
	}
	t, err := m.loadTopic(name)
	if err != nil {
		return "", err
	}
	if t.count() == 0 {
		return fmt.Sprintf("Topic %s is empty.", name), nil
	}
	content := readable(t)
	if length, most := utf8.RuneCountInString(content), m.limits().Tools.ReadChars; length > most {
		return fmt.Sprintf("%s\n[cut here: the topic has %d characters and only the first %d are shown; use search to find specific entries]",
			string([]rune(content)[:most]), length, most), nil
	}
	return content, nil
}

// readable writes a whole topic for a model: title, what it covers, then
// the sections.
func readable(t *topic) string {
	head := "# " + t.displayTitle() + " (topic " + t.name + ")\n"
	if description := t.displayDescription(); description != "" {
		head += description + "\n"
	}
	body, _ := t.body("", 0)
	return head + "\n" + body + "\n"
}

// findTopic resolves the name the model gave to an existing topic. A
// chat's topic may be given by the chat's name or by its slug. Names
// that are not plain file names are refused before they get anywhere near
// the file system.
func (m *Memory) findTopic(name string) (string, error) {
	name = strings.TrimSuffix(strings.TrimSpace(name), topicExt)
	if name == "" || strings.HasPrefix(name, ".") || strings.ContainsAny(name, "/\\\x00") {
		return "", toolcall.Problemf("%q is not a topic name: use one from the index of topics", name)
	}
	root, err := m.openDir()
	if err != nil {
		return "", err
	}
	defer root.Close()
	topics, err := topicStamps(root)
	if err != nil {
		return "", err
	}
	for _, candidate := range []string{name, Slug(name), topicName(name)} {
		if _, exists := topics[candidate]; exists {
			return candidate, nil
		}
	}
	if len(topics) == 0 {
		return "", toolcall.Problemf("there is no topic %q: nothing has been remembered yet", name)
	}
	return "", toolcall.Problemf("there is no topic %q. Topics: %s", name, textutil.Clip(strings.Join(slices.Sorted(maps.Keys(topics)), ", "), m.limits().Tools.TopicsListedChars))
}

func (m *Memory) toolOrganise(ctx context.Context, raw json.RawMessage) (contract.Result, error) {
	var args struct {
		Topics []string `json:"topics"`
		Tidy   bool     `json:"tidy"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return toolcall.Result("", err)
	}
	if m.host == nil {
		return toolcall.Result("", toolcall.Problemf("organising needs the fast model, which this memory was opened without"))
	}
	var names []string
	m.mu.Lock()
	for _, name := range args.Topics {
		found, err := m.findTopic(name)
		if err != nil {
			m.mu.Unlock()
			return toolcall.Result("", err)
		}
		names = append(names, found)
	}
	m.mu.Unlock()
	m.organising.Lock()
	defer m.organising.Unlock()
	done, err := m.organise(ctx, names, args.Tidy, m.limits().Organise.Tidy, nil)
	m.noteUnfiled(guard.OriginFrom(ctx).TaskID, done.unasked...)
	if len(done.written) > 0 {
		m.noteUnfiled(guard.OriginFrom(ctx).TaskID, done.partial...)
	}
	if err != nil && len(done.written) == 0 {
		return toolcall.Result("", toolcall.Problemf("the topics could not be organised: %v", err))
	}
	text := done.summary()
	if err != nil {
		text += fmt.Sprintf(" Then it stopped: %v", err)
	}
	result := contract.TextResult(text)
	if len(done.documents) > 0 {
		result.Reverse = []contract.Call{toolcall.Call(Name, "restore", map[string]any{"documents": done.documents})}
	}
	return result, nil
}
