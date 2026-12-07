package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Chat is a place Claw posts. The channel decides what one is: a
// Telegram forum topic, or a heading in a channel's single chat. Chats are
// kept in the table spaces, its old name.
type Chat struct {
	ID          int64
	Channel     string
	Ref         string // the adapter's opaque id for the chat
	Name        string
	Summary     string // rolling summary carried between tasks
	LastActive  time.Time
	CompactedAt time.Time
}

const chatColumns = "id, channel, ref, name, summary, last_active, compacted_at"

func scanChat(row interface{ Scan(...any) error }) (Chat, error) {
	var s Chat
	var lastActive, compactedAt int64
	err := row.Scan(&s.ID, &s.Channel, &s.Ref, &s.Name, &s.Summary, &lastActive, &compactedAt)
	s.LastActive, s.CompactedAt = fromUnix(lastActive), fromUnix(compactedAt)
	return s, notFound(err)
}

// EnsureChat returns the chat for a channel's ref, creating it on first
// sight. A later call with a different name renames it.
func (c *Core) EnsureChat(channel, ref, name string) (Chat, error) {
	_, err := c.db.Exec(`INSERT INTO spaces (channel, ref, name) VALUES (?, ?, ?)
		ON CONFLICT (channel, ref) DO UPDATE SET name = excluded.name WHERE excluded.name != ''`,
		channel, ref, name)
	if err != nil {
		return Chat{}, err
	}
	return scanChat(c.db.QueryRow("SELECT "+chatColumns+" FROM spaces WHERE channel = ? AND ref = ?", channel, ref))
}

// Chat returns one chat by id.
func (c *Core) Chat(id int64) (Chat, error) {
	return scanChat(c.db.QueryRow("SELECT "+chatColumns+" FROM spaces WHERE id = ?", id))
}

// ChatByName returns the chat with the given name on a channel.
func (c *Core) ChatByName(channel, name string) (Chat, error) {
	return scanChat(c.db.QueryRow("SELECT "+chatColumns+" FROM spaces WHERE channel = ? AND name = ? ORDER BY id LIMIT 1", channel, name))
}

// Chats lists every chat, oldest first.
func (c *Core) Chats() ([]Chat, error) {
	rows, err := c.db.Query("SELECT " + chatColumns + " FROM spaces ORDER BY id")
	if err != nil {
		return nil, err
	}
	return collect(rows, scanChat)
}

// TouchChat records that something happened in the chat at the given time.
func (c *Core) TouchChat(id int64, at time.Time) error {
	_, err := c.db.Exec("UPDATE spaces SET last_active = ? WHERE id = ?", toUnix(at), id)
	return err
}

// AppendChatSummary adds one line to the end of the rolling summary. The
// database does the appending, so two tasks finishing at once both keep
// their line.
func (c *Core) AppendChatSummary(id int64, line string) error {
	_, err := c.db.Exec(`UPDATE spaces SET summary = CASE WHEN summary = '' THEN ? ELSE summary || char(10) || ? END
		WHERE id = ?`, line, line, id)
	return err
}

// CompactChatSummary replaces the summary with a rewrite of it, unless it
// changed since it was read (a line was appended meanwhile): then it
// changes nothing and reports false.
func (c *Core) CompactChatSummary(id int64, old, rewritten string, at time.Time) (bool, error) {
	result, err := c.db.Exec("UPDATE spaces SET summary = ?, compacted_at = ? WHERE id = ? AND summary = ?",
		rewritten, toUnix(at), id, old)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

// collect drains rows through scan and closes them.
func collect[T any](rows *sql.Rows, scan func(interface{ Scan(...any) error }) (T, error)) ([]T, error) {
	defer rows.Close()
	var out []T
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ChatOfMessage returns the chat a message Claw posted is in, for a
// channel that names only the message an event is about: the chat of
// the replies offered under it, else that of the task it belongs to.
// ErrNotFound when Claw knows no such message.
func (c *Core) ChatOfMessage(channel, ref string) (Chat, error) {
	chat, err := scanChat(c.db.QueryRow(`SELECT `+prefixed("s.", chatColumns)+` FROM offers o JOIN spaces s ON s.id = o.space_id
		WHERE s.channel = ? AND o.ref = ? ORDER BY o.created DESC LIMIT 1`, channel, ref))
	if !errors.Is(err, ErrNotFound) {
		return chat, err
	}
	return scanChat(c.db.QueryRow(`SELECT `+prefixed("s.", chatColumns)+` FROM message_refs r JOIN tasks t ON t.id = r.task_id
		JOIN spaces s ON s.id = t.space_id WHERE r.channel = ? AND r.ref = ?`, channel, ref))
}

// prefixed puts a table's alias before each of a list of columns.
func prefixed(alias, columns string) string {
	names := strings.Split(columns, ", ")
	for i, name := range names {
		names[i] = alias + name
	}
	return strings.Join(names, ", ")
}
