// Package memory is the agent's long-term memory.
//
// Memory is a folder of topic documents, one markdown file per topic: a
// title, a line saying what the topic covers, and entries grouped under
// section headings (topic.go). Facts that belong together, such as what a
// company does, its people and its equipment, stand together in one topic.
// The files are the source of truth; memory.db is only a keyword index over
// them and is rebuilt from them whenever it is missing or out of date.
//
// Two topics are the owner's: profile (who they are) and preferences (how
// they want things done). Every task starts with "The owner", built from
// them (owner.go). A chat's topic, named after the chat, is
// loaded with the chat. Every task also starts with the index of all
// topics and with the topics that match its goal, whole
// (contract.Background, contract.Recaller).
//
// It is a module (module.go). The model reaches memory through its tools
// (tools.go). After a task that saved something, the fast model files what
// was saved into topics and sections (organise.go); it also files what is
// worth keeping from a task's turns before they are compacted, and a
// lasting preference the owner's feedback shows (keep.go), and what the
// owner's own messages in a task teach about them (owner.go). All of it is
// done when the kernel says something happened (events.go), never on a
// timer. /memory shows what was learned.
package memory

import (
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"blockclaw/internal/contract"
	"blockclaw/internal/settings"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// The topics Claw itself knows by name.
const (
	// ProfileTopic holds who the owner is: name, language, the people and
	// places that come up. It is shown to every task, so it is kept
	// short, and holds only the owner's own words.
	ProfileTopic = "profile"
	// PreferencesTopic holds how the owner likes things done, by section
	// (owner.go): the owner's own words, and what memory read off how they
	// behave, stamped so. Never anything someone else wrote.
	PreferencesTopic = "preferences"
	// UnsortedTopic holds what was saved without a topic, until the next
	// organise pass files it.
	UnsortedTopic = "unsorted"
	// legacyGlobal is the note of loose lines that earlier versions kept.
	// Its lines move to UnsortedTopic when memory opens, and the name is
	// still understood wherever a topic is named.
	legacyGlobal = "global"
)

const (
	// maxSlugChars keeps a topic's file name well under the file system's
	// limit whatever it is called.
	maxSlugChars = 80
	// fallbackSlug names the topic of a chat whose name has no letter or
	// digit to build a file name from.
	fallbackSlug = "unnamed"
)

// Memory is the open topics folder together with its keyword index.
type Memory struct {
	dir string
	db  *sql.DB
	// now is the clock that dates new entries.
	now func() time.Time
	// mu makes every operation see topics and index in step: a search
	// never runs between a topic being rewritten and the index catching up.
	mu sync.Mutex
	// host is the kernel, when the module runs in one: it is how the fast
	// model is asked to organise. Without it nothing is organised.
	host contract.Host
	// unfiled names the topics saved into since they were last organised,
	// with the task that saved into each last; writes counts the saves.
	// Both are guarded by mu; unfiled is also kept in the module's folder,
	// as is the work the events left for the thread (chores.go).
	unfiled map[string]waiting
	writes  uint64
	// wake tells Run that a chore is waiting.
	wake chan struct{}
	// organising lets one organise pass run at a time.
	organising sync.Mutex
	// config is the settings file; nil means the defaults.
	config *settings.File[Settings]
}

// Line is one remembered entry, as found by Search.
type Line struct {
	Topic   string
	Section string
	// Text is the entry, stamp included. For a match on a topic's title
	// or description (Head), it is that title and description.
	Text string
	Head bool
}

// Display writes the entry for a reader: the fact, then its kind, date and
// source in words.
func (l Line) Display() string { return describe(l.Text) }

// Open opens the memory kept in topicsDir, with its index at dbPath. Both
// are created when missing. Notes of earlier versions are taken over
// (migrate), and the index is brought up to date with the files.
func Open(topicsDir, dbPath string) (*Memory, error) {
	return openWith(topicsDir, dbPath, nil)
}

// openWith is Open with the settings file, read before the first sync.
func openWith(topicsDir, dbPath string, config *settings.File[Settings]) (*Memory, error) {
	db, err := store.Open(dbPath, migrations)
	if err != nil {
		return nil, err
	}
	m := &Memory{dir: topicsDir, db: db, now: time.Now, unfiled: map[string]waiting{}, wake: make(chan struct{}, 1), config: config}
	if err := m.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("taking over the notes in %s: %w", topicsDir, err)
	}
	if err := m.sync(); err != nil {
		db.Close()
		return nil, fmt.Errorf("indexing %s: %w", topicsDir, err)
	}
	return m, nil
}

// Close releases the index. The topics need no closing.
func (m *Memory) Close() error { return m.db.Close() }

// migrate takes over the global note of earlier versions: its lines, stamps
// and all, join the unsorted topic, and the note goes. The profile, the
// preferences and the notes of chats are topics already. Whatever is
// unsorted is filed by the next organise pass.
//
// Unsorted is written before the old note is removed, and a line it holds
// already is not added twice, so a crash in between loses nothing and
// doubles nothing.
func (m *Memory) migrate() error {
	root, err := m.openDir()
	if err != nil {
		return err
	}
	defer root.Close()
	old, err := m.readTopicIn(root, legacyGlobal)
	if err != nil {
		return err
	}
	unsorted, err := m.loadTopicIn(root, UnsortedTopic)
	if err != nil {
		return err
	}
	if old != "" {
		global := parseTopic(legacyGlobal, old)
		for _, s := range global.sections {
			for _, entry := range s.entries {
				if !unsorted.holds(entry) {
					unsorted.add(s.heading, entry)
				}
			}
		}
		if err := writeTopicIn(root, unsorted); err != nil {
			return err
		}
		if err := root.Remove(legacyGlobal + topicExt); err != nil {
			return err
		}
	}
	if unsorted.count() > 0 {
		m.markUnfiled(0, UnsortedTopic)
	}
	return nil
}

// Preferences returns the preferences as a task is shown them, or "".
func (m *Memory) Preferences() (string, error) { return m.topicBody(PreferencesTopic) }

// Profile returns the profile as a task is shown it, or "".
func (m *Memory) Profile() (string, error) { return m.topicBody(ProfileTopic) }

// topicBody is a whole topic for a task's context, without its title.
func (m *Memory) topicBody(name string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.loadTopic(name)
	if err != nil {
		return "", err
	}
	body, _ := t.body("", 0)
	return body, nil
}

// Search returns the remembered entries that best match the words of
// query, most relevant first, from every topic. Any text is a valid query;
// one without a single word finds nothing. A limit outside
// 1..maxSearchLimit selects the default or the maximum.
func (m *Memory) Search(query string, limit int) ([]Line, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.search(query, limit)
}

// Slug turns a name into a topic's name: lower case, without diacritics,
// every run of other characters replaced by one hyphen. "Café Rosé (floor
// 2)" becomes "cafe-rose-floor-2".
func Slug(name string) string {
	var slug strings.Builder
	pendingHyphen := false
	length := 0
	for _, r := range textutil.Fold(name) {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			pendingHyphen = true
			continue
		}
		// Hyphens are written only between two kept characters, which
		// trims both ends and collapses runs in one go.
		if pendingHyphen && length > 0 {
			slug.WriteByte('-')
			length++
		}
		pendingHyphen = false
		if length >= maxSlugChars {
			break
		}
		slug.WriteRune(r)
		length++
	}
	if length == 0 {
		return fallbackSlug
	}
	return strings.TrimRight(slug.String(), "-")
}
