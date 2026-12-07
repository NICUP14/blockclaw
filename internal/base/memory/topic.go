package memory

import (
	"errors"
	"io/fs"
	"os"
	"slices"
	"sort"
	"strings"

	"blockclaw/internal/base/internal/atomicfile"
	"blockclaw/internal/base/internal/toolcall"
	"blockclaw/internal/textutil"
)

// A topic is one markdown document: a title, a line that says what the
// topic covers, and entries grouped under section headings.
//
//	# Northwind Ltd
//	The owner's employer: its people, equipment and the tools they use.
//
//	## Equipment
//	- The edge bander is an X200 <!-- fact; 2026-11-30; task 12 -->
//
//	## People
//	- Ana is the site engineer <!-- person; 2026-11-30; you -->
//
// Every entry keeps its stamp (stamp.go). Entries before the first section
// heading belong to an unnamed section, which is how the notes of earlier
// versions, plain lists of lines, read as topics without any change.

const (
	topicExt = ".md"
	// Topics live in the workspace, where the instances the agent works in
	// must be able to read them.
	topicDirPerm  = 0o755
	topicFilePerm = 0o644
	// maxHeadingChars bounds a section's heading as a topic file is read,
	// so the index shown to every task stays small whoever wrote it. It is
	// part of the file's format, as a topic's name is, and so not a
	// setting: the bounds on a title and a description, which only the
	// organise pass writes, are.
	maxHeadingChars = 80
)

type topic struct {
	name  string
	title string
	// description is the line under the title, stamp included when it has
	// one: a description memory wrote from a task's turns says so.
	description string
	// sections in order; one with an empty heading holds the entries that
	// stand before any heading, and is written first.
	sections []*section
}

type section struct {
	heading string
	// entries are the facts, stamps included, without bullet markers.
	entries []string
}

// parseTopic reads a topic document. A first-level heading at the top is
// the title, and a plain line right under it the description; every other
// heading starts a section, and every other line with words is an entry.
// Blank lines and rules are layout and are not kept.
func parseTopic(name, content string) *topic {
	t := &topic{name: name}
	inHead := true // after the title, before any section or entry
	for line := range strings.SplitSeq(content, "\n") {
		text := strings.TrimSpace(line)
		if isHeading(text) {
			heading := cleanHeading(text)
			if strings.HasPrefix(text, "# ") && t.title == "" && inHead && len(t.sections) == 0 {
				t.title = heading
				continue
			}
			inHead = false
			if heading != "" {
				t.sectionFor(heading, true)
			}
			continue
		}
		fact, ok := factOf(line)
		if !ok {
			continue
		}
		if inHead && t.title != "" && t.description == "" && !bulleted(text) && isDescription(fact) {
			t.description = fact
			continue
		}
		inHead = false
		current := t.lastSection()
		current.entries = append(current.entries, fact)
	}
	return t
}

// isDescription tells a plain line under the title that describes the
// topic from an entry that was written without a bullet: an entry has a
// stamp of another kind.
func isDescription(line string) bool {
	_, stamp, stamped := splitStamp(line)
	return !stamped || stamp.Kind == kindTopic
}

func bulleted(text string) bool {
	for _, bullet := range []string{"- ", "* ", "+ "} {
		if strings.HasPrefix(text, bullet) {
			return true
		}
	}
	return false
}

// lastSection is where an entry read now belongs: the last section, or a
// new unnamed one.
func (t *topic) lastSection() *section {
	if len(t.sections) == 0 {
		t.sections = append(t.sections, &section{})
	}
	return t.sections[len(t.sections)-1]
}

// sectionFor finds a section by its heading, ignoring case, and creates it
// at the end when create is set. An empty heading is the unnamed section,
// created first.
func (t *topic) sectionFor(heading string, create bool) *section {
	for _, s := range t.sections {
		if strings.EqualFold(s.heading, heading) {
			return s
		}
	}
	if !create {
		return nil
	}
	s := &section{heading: heading}
	if heading == "" {
		t.sections = append([]*section{s}, t.sections...)
	} else {
		t.sections = append(t.sections, s)
	}
	return s
}

// add files an entry under a section.
func (t *topic) add(heading, entry string) {
	s := t.sectionFor(heading, true)
	s.entries = append(s.entries, entry)
}

// remove takes one entry out, wherever it stands, and reports the section
// it was in. An entry that is not there exactly is left alone.
func (t *topic) remove(entry string) (heading string, ok bool) {
	for _, s := range t.sections {
		for i, e := range s.entries {
			if e == entry {
				s.entries = append(s.entries[:i], s.entries[i+1:]...)
				return s.heading, true
			}
		}
	}
	return "", false
}

// holds reports whether the topic has this exact entry.
func (t *topic) holds(entry string) bool {
	for _, s := range t.sections {
		for _, e := range s.entries {
			if e == entry {
				return true
			}
		}
	}
	return false
}

// holdsFact reports whether an entry says fact, stamped or not.
func (t *topic) holdsFact(fact string) bool {
	for _, s := range t.sections {
		for _, e := range s.entries {
			if plain, _, _ := splitStamp(e); plain == fact {
				return true
			}
		}
	}
	return false
}

func (t *topic) count() int {
	count := 0
	for _, s := range t.sections {
		count += len(s.entries)
	}
	return count
}

// displayTitle is the title, or one made from the name.
func (t *topic) displayTitle() string {
	if t.title != "" {
		return t.title
	}
	switch t.name {
	case ProfileTopic:
		return "The owner"
	case PreferencesTopic:
		return "The owner's preferences"
	case UnsortedTopic:
		return "Unsorted"
	}
	// An archive is called as its topic is.
	words := strings.ReplaceAll(strings.TrimPrefix(t.name, archiveDir+"/"), "-", " ")
	return strings.ToUpper(words[:1]) + words[1:]
}

// defaultDescription says what a topic of Claw's own covers until a
// description is written.
func (t *topic) displayDescription() string {
	if plain, _, _ := splitStamp(t.description); plain != "" {
		return forContext(t.description)
	}
	switch t.name {
	case ProfileTopic:
		return "Who the owner is."
	case PreferencesTopic:
		return "How the owner wants things done."
	case UnsortedTopic:
		return "Entries saved without a topic, waiting to be filed."
	}
	return ""
}

// ordered returns the sections in the order they are written: the unnamed
// one first, empty ones left out.
func (t *topic) ordered() []*section {
	var sections []*section
	for _, s := range t.sections {
		if s.heading == "" && len(s.entries) > 0 {
			sections = append(sections, s)
		}
	}
	for _, s := range t.sections {
		if s.heading != "" && len(s.entries) > 0 {
			sections = append(sections, s)
		}
	}
	return sections
}

// render writes the topic as its file holds it.
func (t *topic) render() string {
	var out strings.Builder
	out.WriteString("# " + t.displayTitle() + "\n")
	if t.description != "" {
		out.WriteString(t.description + "\n")
	}
	for _, s := range t.ordered() {
		out.WriteString("\n")
		if s.heading != "" {
			out.WriteString("## " + s.heading + "\n")
		}
		for _, entry := range s.entries {
			out.WriteString("- " + entry + "\n")
		}
	}
	return out.String()
}

// body writes the sections and entries for a model's context, each line
// after indent: the facts without their stamps, except that one read in an
// e-mail, page or file says so. Past maxChars the rest is left out, and
// cut says how many entries were.
func (t *topic) body(indent string, maxChars int) (text string, cut int) {
	var out strings.Builder
	for _, s := range t.ordered() {
		heading := ""
		if s.heading != "" {
			heading = indent + "## " + s.heading + "\n"
		}
		for _, entry := range s.entries {
			line := indent + "- " + forContext(entry) + "\n"
			if maxChars > 0 && out.Len()+len(heading)+len(line) > maxChars {
				cut++
				continue
			}
			out.WriteString(heading + line)
			heading = ""
		}
	}
	return strings.TrimRight(out.String(), "\n"), cut
}

// cleanHeading turns a heading or a title as written into its text: one
// line without markers, comments or stamps, and not too long.
func cleanHeading(text string) string {
	text = strings.TrimLeft(strings.TrimSpace(text), "#")
	text = textutil.Flatten(anyComment.ReplaceAllString(text, " "))
	return textutil.Clip(text, maxHeadingChars)
}

// --- files ---------------------------------------------------------------

// openDir opens the memory folder, creating it when it does not exist.
//
// Every file access goes through the returned root. A root refuses to
// follow a link out of it, so a planted "preferences.md -> /run/..." cannot
// pull a host file into a prompt.
func (m *Memory) openDir() (*os.Root, error) {
	if err := os.MkdirAll(m.dir, topicDirPerm); err != nil {
		return nil, err
	}
	return os.OpenRoot(m.dir)
}

// readTopic returns the content of a topic's file, or "" when there is none.
func (m *Memory) readTopic(name string) (string, error) {
	root, err := m.openDir()
	if err != nil {
		return "", err
	}
	defer root.Close()
	return m.readTopicIn(root, name)
}

// loadTopic reads and parses a topic; a missing one is empty.
func (m *Memory) loadTopic(name string) (*topic, error) {
	content, err := m.readTopic(name)
	return parseTopic(name, content), err
}

// readTopicIn reads a topic's file. One larger than topics.most_kb is not
// a topic: refusing it keeps a stray file from being loaded into memory,
// and from there into a prompt.
func (m *Memory) readTopicIn(root *os.Root, name string) (string, error) {
	info, err := root.Lstat(name + topicExt)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", err
	case !info.Mode().IsRegular():
		return "", nil // a link or a directory is not a topic
	case info.Size() > m.limits().topicBytes():
		return "", toolcall.Problemf("topic %s is too large to be a memory topic (%d bytes): trim it by hand", name, info.Size())
	}
	data, err := root.ReadFile(name + topicExt)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	// The index stores text; a stray byte must not make SQLite choke.
	return strings.ToValidUTF8(string(data), "�"), nil
}

func (m *Memory) loadTopicIn(root *os.Root, name string) (*topic, error) {
	content, err := m.readTopicIn(root, name)
	return parseTopic(name, content), err
}

// writeTopicIn replaces a topic's file, or an archive's (archive.go). One
// left without entries is removed: there is nothing in it to keep.
func writeTopicIn(root *os.Root, t *topic) error {
	if t.count() == 0 {
		if err := root.Remove(t.name + topicExt); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := makeFolderFor(root, t.name); err != nil {
		return err
	}
	return atomicfile.Write(root, t.name+topicExt, []byte(t.render()), topicFilePerm)
}

// makeFolderFor creates the folder an archive's file goes in.
func makeFolderFor(root *os.Root, name string) error {
	if !isArchive(name) {
		return nil
	}
	if err := root.Mkdir(archiveDir, topicDirPerm); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// stamp is what tells an edited file from an unchanged one without reading
// it: size and modification time in nanoseconds.
type stamp struct{ size, mtime int64 }

// topicStamps lists the topics on disk: regular, visible .md files directly
// in the folder.
func topicStamps(root *os.Root) (map[string]stamp, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	topics := map[string]stamp{}
	for _, entry := range entries {
		name, isTopic := strings.CutSuffix(entry.Name(), topicExt)
		if !isTopic || name == "" || strings.HasPrefix(name, ".") || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted since the folder was listed
		}
		if err != nil {
			return nil, err
		}
		topics[name] = stamp{size: info.Size(), mtime: info.ModTime().UnixNano()}
	}
	return topics, nil
}

func sortedNames(topics map[string]stamp) []string {
	names := make([]string, 0, len(topics))
	for name := range topics {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// allTopics reads every topic, in name order. A file too large to be a
// topic is skipped.
func (m *Memory) allTopicsIn(root *os.Root) ([]*topic, error) {
	stamps, err := topicStamps(root)
	if err != nil {
		return nil, err
	}
	var topics []*topic
	for _, name := range sortedNames(stamps) {
		t, err := m.loadTopicIn(root, name)
		if err != nil {
			if isProblem(err) {
				continue
			}
			return nil, err
		}
		topics = append(topics, t)
	}
	return topics, nil
}

// factOf returns the text a line holds, without its bullet marker. Blank
// lines, headings and rules hold none.
func factOf(line string) (fact string, ok bool) {
	text := strings.TrimSpace(line)
	if isHeading(text) {
		return "", false
	}
	for _, bullet := range []string{"- ", "* ", "+ "} {
		if rest, found := strings.CutPrefix(text, bullet); found {
			text = strings.TrimSpace(rest)
			break
		}
	}
	if !textutil.HasWords(text) {
		return "", false
	}
	return text, true
}

func isHeading(text string) bool {
	rest := strings.TrimLeft(text, "#")
	hashes := len(text) - len(rest)
	return hashes >= 1 && hashes <= 6 && (rest == "" || rest[0] == ' ' || rest[0] == '\t')
}

// located is an entry together with where it stands.
type located struct {
	topic   string
	section string
	fact    string
}

// entriesContaining finds, in every topic, and with withArchives in every
// archive too, the entries that contain all the given words. The words
// must already be folded (see textutil.Fold).
func (m *Memory) entriesContaining(words []string, withArchives bool) ([]located, error) {
	root, err := m.openDir()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	topics, err := m.allTopicsIn(root)
	if err != nil {
		return nil, err
	}
	if withArchives {
		archives, err := m.allArchivesIn(root)
		if err != nil {
			return nil, err
		}
		topics = append(topics, archives...)
	}
	var found []located
	for _, t := range topics {
		for _, s := range t.sections {
			for _, entry := range s.entries {
				if containsAll(textutil.Fold(entry), words) {
					found = append(found, located{topic: t.name, section: s.heading, fact: entry})
				}
			}
		}
	}
	return found, nil
}

func containsAll(text string, words []string) bool {
	for _, word := range words {
		if !strings.Contains(text, word) {
			return false
		}
	}
	return true
}

func isProblem(err error) bool {
	var problem toolcall.Problem
	return errors.As(err, &problem)
}

// deleteEntries removes the given entries from their topics. An entry is
// deleted only while it is still there exactly, so a topic edited by hand
// in between loses nothing it should keep.
func (m *Memory) deleteEntries(doomed []located) error {
	root, err := m.openDir()
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range topicsOf(doomed) {
		t, err := m.loadTopicIn(root, name)
		if err != nil {
			return err
		}
		for _, d := range doomed {
			if d.topic == name {
				t.remove(d.fact)
			}
		}
		if err := writeTopicIn(root, t); err != nil {
			return err
		}
	}
	return nil
}

// addEntry files an entry under a topic's section and reports whether it
// did: a topic that already holds the fact, stamped or not, is left alone.
func (m *Memory) addEntry(name, heading, fact, entry string) (added bool, err error) {
	root, err := m.openDir()
	if err != nil {
		return false, err
	}
	defer root.Close()
	t, err := m.loadTopicIn(root, name)
	if err != nil {
		return false, err
	}
	if t.holdsFact(fact) {
		return false, nil
	}
	t.add(heading, entry)
	return true, writeTopicIn(root, t)
}

// whereIs returns the topic that holds fact, stamped or not, or "".
func (m *Memory) whereIs(fact string) (string, error) {
	root, err := m.openDir()
	if err != nil {
		return "", err
	}
	defer root.Close()
	topics, err := m.allTopicsIn(root)
	if err != nil {
		return "", err
	}
	for _, t := range topics {
		if t.holdsFact(fact) {
			return t.name, nil
		}
	}
	return "", nil
}

func topicsOf(found []located) []string {
	var names []string
	for _, f := range found {
		if !slices.Contains(names, f.topic) {
			names = append(names, f.topic)
		}
	}
	return names
}
