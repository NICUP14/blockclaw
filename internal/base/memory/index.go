package memory

import (
	"database/sql"
	"slices"
	"sort"

	"blockclaw/internal/textutil"
)

// migrations is the schema of memory.db. It holds nothing that is not in
// the topic files: deleting it loses no memory. The second migration
// replaces the index of the notes of earlier versions; the topics are
// indexed again from their files when memory opens.
//
// remove_diacritics lets "resume" find "résumé": an owner may write the
// same word with and without diacritics.
var migrations = []string{`
CREATE TABLE notes (
	name  TEXT PRIMARY KEY,
	size  INTEGER NOT NULL,
	mtime INTEGER NOT NULL
);
CREATE VIRTUAL TABLE lines USING fts5(
	note UNINDEXED,
	text,
	tokenize = "unicode61 remove_diacritics 2"
);`, `
DROP TABLE lines;
DROP TABLE notes;
CREATE TABLE topics (
	name        TEXT PRIMARY KEY,
	size        INTEGER NOT NULL, -- of the file when it was indexed
	mtime       INTEGER NOT NULL, -- Unix nanoseconds
	title       TEXT NOT NULL,
	description TEXT NOT NULL,    -- as a task is shown it
	entries     INTEGER NOT NULL
);
-- One row per entry, and one (head = 1) for each topic's title and
-- description, so a topic is found by what it is about.
CREATE VIRTUAL TABLE entries USING fts5(
	topic UNINDEXED,
	section,
	text,
	head UNINDEXED,
	tokenize = "unicode61 remove_diacritics 2"
);`}

// sync brings the index in step with the topics folder: it re-reads every
// topic or archive (archive.go) whose size or modification time differs
// from what was indexed and drops the entries of those that are gone. Edits made outside this
// package, in an editor, are picked up this way.
//
// rewritten names the topics this package has just written. They are read
// again whatever their stamp says: two rewrites within one tick of the file
// system's clock can leave a file with the same size and time but other
// content.
func (m *Memory) sync(rewritten ...string) error {
	root, err := m.openDir()
	if err != nil {
		return err
	}
	defer root.Close()
	onDisk, err := allStamps(root)
	if err != nil {
		return err
	}
	indexed, err := m.indexedStamps()
	if err != nil {
		return err
	}

	// A topic is read after its stamp was taken. If it changes in between,
	// the stored stamp is the older one and the next sync reads it again.
	changed := map[string]*topic{}
	for name, current := range onDisk {
		if indexed[name] == current && !slices.Contains(rewritten, name) {
			continue
		}
		t, err := m.loadTopicIn(root, name)
		if err != nil && !isProblem(err) {
			return err
		}
		changed[name] = t // an oversized file is indexed as empty
	}
	var gone []string
	for name := range indexed {
		if _, exists := onDisk[name]; !exists {
			gone = append(gone, name)
		}
	}
	if len(changed) == 0 && len(gone) == 0 {
		return nil // the common case takes no write lock
	}
	return m.reindex(onDisk, changed, gone)
}

// reindex replaces the indexed entries of the changed topics and drops
// those of the topics that are gone, in one transaction.
func (m *Memory) reindex(stamps map[string]stamp, changed map[string]*topic, gone []string) error {
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, name := range gone {
		if err := forgetTopic(tx, name); err != nil {
			return err
		}
	}
	for name, t := range changed {
		if err := forgetTopic(tx, name); err != nil {
			return err
		}
		if err := indexTopic(tx, t, stamps[name]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (m *Memory) indexedStamps() (map[string]stamp, error) {
	rows, err := m.db.Query("SELECT name, size, mtime FROM topics")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stamps := map[string]stamp{}
	for rows.Next() {
		var name string
		var s stamp
		if err := rows.Scan(&name, &s.size, &s.mtime); err != nil {
			return nil, err
		}
		stamps[name] = s
	}
	return stamps, rows.Err()
}

func forgetTopic(tx *sql.Tx, name string) error {
	if _, err := tx.Exec("DELETE FROM entries WHERE topic = ?", name); err != nil {
		return err
	}
	_, err := tx.Exec("DELETE FROM topics WHERE name = ?", name)
	return err
}

// indexTopic indexes a topic's entries, and its title and description so
// that it is found by what it is about. An archive's entries are indexed
// to be searched, but an archive is no topic to be found or read.
func indexTopic(tx *sql.Tx, t *topic, current stamp) error {
	title, description := t.displayTitle(), t.displayDescription()
	if _, err := tx.Exec("INSERT INTO topics (name, size, mtime, title, description, entries) VALUES (?, ?, ?, ?, ?, ?)",
		t.name, current.size, current.mtime, title, description, t.count()); err != nil {
		return err
	}
	if !isArchive(t.name) {
		if _, err := tx.Exec("INSERT INTO entries (topic, section, text, head) VALUES (?, '', ?, 1)", t.name, title+" "+description); err != nil {
			return err
		}
	}
	for _, s := range t.sections {
		for _, entry := range s.entries {
			if _, err := tx.Exec("INSERT INTO entries (topic, section, text, head) VALUES (?, ?, ?, 0)", t.name, s.heading, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

// search is Search without the lock.
func (m *Memory) search(query string, limit int) ([]Line, error) {
	if err := m.sync(); err != nil {
		return nil, err
	}
	limits := m.limits().Search
	switch {
	case limit <= 0:
		limit = limits.Default
	case limit > limits.Most:
		limit = limits.Most
	}
	return m.ranked(query, limit)
}

// ranked returns up to limit entries matching query, the best first.
// Entries holding every word are the precise answer; entries holding some
// of the words stand in when there are none, which is what makes a whole
// sentence usable as a query.
func (m *Memory) ranked(query string, limit int) ([]Line, error) {
	every, some := textutil.MatchAll(query), textutil.MatchAny(query)
	if every == "" {
		return nil, nil
	}
	lines, _, err := m.matching(every, limit)
	if err != nil || some == every || len(lines) > 0 {
		return lines, err
	}
	lines, _, err = m.matching(some, limit)
	return lines, err
}

// matching runs one full-text query, the best rows first, with each row's
// score: higher is better.
func (m *Memory) matching(ftsQuery string, limit int) ([]Line, []float64, error) {
	rows, err := m.db.Query(
		"SELECT topic, section, text, head, bm25(entries) FROM entries WHERE entries MATCH ? ORDER BY bm25(entries), rowid LIMIT ?",
		ftsQuery, limit)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var lines []Line
	var scores []float64
	for rows.Next() {
		var line Line
		var score float64
		if err := rows.Scan(&line.Topic, &line.Section, &line.Text, &line.Head, &score); err != nil {
			return nil, nil, err
		}
		lines = append(lines, line)
		scores = append(scores, -score) // bm25 is lower for better matches
	}
	return lines, scores, rows.Err()
}

// rankTopics names the topics that match query, the most relevant first,
// leaving out those every task gets whole anyway, and the archives. Topics with an entry or
// a title holding every word come first. Then come those holding some of
// the words, but only the ones that match about as well as the best of
// them: a topic that shares a common word with the query is not worth a
// task's context.
func (m *Memory) rankTopics(query string) ([]string, error) {
	every, some := textutil.MatchAll(query), textutil.MatchAny(query)
	if every == "" {
		return nil, nil
	}
	var ranked []string
	limits := m.limits().Search
	for i, ftsQuery := range []string{every, some} {
		if i == 1 && some == every {
			break
		}
		lines, scores, err := m.matching(ftsQuery, limits.RankedRows)
		if err != nil {
			return nil, err
		}
		total := map[string]float64{}
		for j, line := range lines {
			if line.Topic == ProfileTopic || line.Topic == PreferencesTopic || isArchive(line.Topic) || slices.Contains(ranked, line.Topic) {
				continue
			}
			score := scores[j]
			if line.Head {
				score *= limits.TitleWeight // a topic about the words beats one that mentions them
			}
			total[line.Topic] += score
		}
		var names []string
		best := 0.0
		for name, score := range total {
			names = append(names, name)
			best = max(best, score)
		}
		sort.Slice(names, func(a, b int) bool {
			if total[names[a]] != total[names[b]] {
				return total[names[a]] > total[names[b]]
			}
			return names[a] < names[b]
		})
		for _, name := range names {
			if i == 1 && total[name] < best*limits.SomeWordsShare {
				break
			}
			ranked = append(ranked, name)
		}
	}
	return ranked, nil
}

// topicSummary is one line of the index of topics.
type topicSummary struct {
	Name        string `json:"topic"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Entries     int    `json:"entries"`
}

// summaries lists every topic in name order, from the index. The archives
// are not topics.
func (m *Memory) summaries() ([]topicSummary, error) {
	if err := m.sync(); err != nil {
		return nil, err
	}
	rows, err := m.db.Query("SELECT name, title, description, entries FROM topics WHERE name NOT LIKE ? ORDER BY name", archiveDir+"/%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []topicSummary
	for rows.Next() {
		var s topicSummary
		if err := rows.Scan(&s.Name, &s.Title, &s.Description, &s.Entries); err != nil {
			return nil, err
		}
		all = append(all, s)
	}
	return all, rows.Err()
}
