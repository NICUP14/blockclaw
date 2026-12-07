// Package reminders is the module that keeps the owner's reminders and says
// them when due.
//
// The model reaches it through tools. Its own thread (module.go) says each
// reminder when it falls due, through the host; the coming ones are shown
// to every task (contract.Contextual), and /reminders lists them
// (contract.Commander). Every change it makes says how to undo it
// (contract.Result.Reverse). It keeps its reminders in a database of its
// own, in its folder.
//
// Times are the host's local time, so a reminder for "09:00" rings at
// nine on the machine's clock, whatever time zone that is.
package reminders

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/settings"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// States of a reminder.
const (
	statePending   = "pending"   // not yet said
	stateSent      = "sent"      // said, not yet marked done
	stateDone      = "done"      // the owner marked it done
	stateCancelled = "cancelled" // no longer wanted
)

// Repeats a reminder can have: the n-th occurrence of a series from its
// first one, its anchor. Each is counted from the anchor, never from the
// occurrence before, so a series on the 31st is on the last day of a
// shorter month and back on the 31st after it.
var repeats = map[string]func(anchor time.Time, n int) time.Time{
	"daily":   func(t time.Time, n int) time.Time { return t.AddDate(0, 0, n) },
	"weekly":  func(t time.Time, n int) time.Time { return t.AddDate(0, 0, 7*n) },
	"monthly": func(t time.Time, n int) time.Time { return addMonths(t, n) },
	"yearly":  func(t time.Time, n int) time.Time { return addMonths(t, 12*n) },
}

// addMonths moves a time by months to the same day, or to the month's last
// day when it is shorter: 31 January and one month is 28 or 29 February,
// 29 February and a year is 28 February.
func addMonths(t time.Time, months int) time.Time {
	first := time.Date(t.Year(), t.Month()+time.Month(months), 1, t.Hour(), t.Minute(), t.Second(), 0, t.Location())
	last := first.AddDate(0, 1, -1).Day()
	return time.Date(first.Year(), first.Month(), min(t.Day(), last), t.Hour(), t.Minute(), t.Second(), 0, t.Location())
}

var migrations = []string{`
CREATE TABLE reminders (
    id      INTEGER PRIMARY KEY,
    text    TEXT    NOT NULL,
    at      INTEGER NOT NULL,            -- Unix seconds
    repeat  TEXT    NOT NULL DEFAULT '', -- daily | weekly | monthly | yearly
    space   TEXT    NOT NULL DEFAULT '', -- the thread to say it in
    state   TEXT    NOT NULL,            -- pending | sent | done | cancelled
    sent_at INTEGER NOT NULL DEFAULT 0,
    nudged  INTEGER NOT NULL DEFAULT 0,
    created INTEGER NOT NULL
);
CREATE INDEX reminders_by_time ON reminders(state, at);
`, `
-- A repeating reminder's next occurrence is counted from the first one of
-- its series (anchor), and set once (followed), however often the one
-- before is snoozed or reopened. Rows from before take the first time of
-- their series, and count as followed when a later row continues it.
ALTER TABLE reminders ADD COLUMN anchor   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE reminders ADD COLUMN followed INTEGER NOT NULL DEFAULT 0;
UPDATE reminders SET anchor = at;
UPDATE reminders SET anchor = (SELECT first.at FROM reminders first
    WHERE first.text = reminders.text AND first.repeat = reminders.repeat AND first.space = reminders.space
    ORDER BY first.id LIMIT 1)
  WHERE repeat != '';
UPDATE reminders SET followed = 1 WHERE repeat != '' AND EXISTS (SELECT 1 FROM reminders later
    WHERE later.text = reminders.text AND later.repeat = reminders.repeat AND later.space = reminders.space
      AND later.id > reminders.id);
`, `
-- Why the owner needs the reminder, said with it. Rows from before have none.
ALTER TABLE reminders ADD COLUMN why TEXT NOT NULL DEFAULT '';
`}

// Reminders is the open reminder store.
type Reminders struct {
	db  *sql.DB
	mu  sync.Mutex
	now func() time.Time
	loc *time.Location
	// host is how the module says reminders; it is set when the kernel
	// opens the module, and config with it. Without, the defaults apply.
	host   contract.Host
	config *settings.File[Settings]
}

// Options configures Open. The zero value means the real clock and the
// host's time zone.
type Options struct {
	Now      func() time.Time
	Location *time.Location
}

// Open opens (and if needed creates) the store at dbPath.
func Open(dbPath string, opts Options) (*Reminders, error) {
	db, err := store.Open(dbPath, migrations)
	if err != nil {
		return nil, err
	}
	r := &Reminders{db: db, now: opts.Now, loc: opts.Location}
	if r.now == nil {
		r.now = time.Now
	}
	if r.loc == nil {
		r.loc = time.Local
	}
	return r, nil
}

// Close releases the database.
func (r *Reminders) Close() error { return r.db.Close() }

// reminder is one row.
type reminder struct {
	ID   int64
	Text string
	// Why is what the reminder is for, said with it; "" in rows from
	// before it was asked for.
	Why    string
	At     time.Time
	Repeat string
	Chat   string
	State  string
	SentAt time.Time
	Nudged bool
	// Anchor is the first time of a repeating reminder's series; Followed
	// is set once its next occurrence was set.
	Anchor   time.Time
	Followed bool
}

const columns = "id, text, why, at, repeat, space, state, sent_at, nudged, anchor, followed"

func scan(row interface{ Scan(...any) error }) (reminder, error) {
	var item reminder
	var at, sentAt, nudged, anchor, followed int64
	err := row.Scan(&item.ID, &item.Text, &item.Why, &at, &item.Repeat, &item.Chat, &item.State, &sentAt, &nudged, &anchor, &followed)
	item.At, item.Nudged = time.Unix(at, 0), nudged != 0
	item.Anchor, item.Followed = time.Unix(anchor, 0), followed != 0
	if anchor == 0 {
		item.Anchor = item.At
	}
	if sentAt != 0 {
		item.SentAt = time.Unix(sentAt, 0)
	}
	return item, err
}

func (r *Reminders) query(where string, args ...any) ([]reminder, error) {
	rows, err := r.db.Query("SELECT "+columns+" FROM reminders WHERE "+where+" ORDER BY at, id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []reminder
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		found = append(found, item)
	}
	return found, rows.Err()
}

var errNoSuchReminder = errors.New("no such reminder")

func (r *Reminders) get(id int64) (reminder, error) {
	item, err := scan(r.db.QueryRow("SELECT "+columns+" FROM reminders WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return reminder{}, errNoSuchReminder
	}
	return item, err
}

// open lists the reminders that still matter: those not yet said up to
// until, and those said but not marked done.
func (r *Reminders) open(until time.Time) ([]reminder, error) {
	return r.query("(state = ? AND at <= ?) OR state = ?", statePending, until.Unix(), stateSent)
}

// --- when -------------------------------------------------------------------

// timeLayouts are the forms a time may be given in. Without a zone they
// are read in the host's zone.
var timeLayouts = []string{"2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02T15:04:05"}

// parseTime reads a time as the model writes it. A date alone means the
// morning of that day.
func (r *Reminders) parseTime(text string) (time.Time, error) {
	text = strings.TrimSpace(text)
	if parsed, err := time.Parse(time.RFC3339, text); err == nil {
		return parsed.In(r.loc), nil
	}
	for _, layout := range timeLayouts {
		if parsed, err := time.ParseInLocation(layout, text, r.loc); err == nil {
			return parsed, nil
		}
	}
	if day, err := time.ParseInLocation("2006-01-02", text, r.loc); err == nil {
		return day.Add(time.Duration(r.limits().MorningHour) * time.Hour), nil
	}
	return time.Time{}, fmt.Errorf("%q is not a time: write it as 2026-12-04 09:00 (local time) or 2026-12-04", text)
}

// format writes a time the way the owner reads it: "Fri 4 Dec 09:00", with
// the year only when it is not this year.
func (r *Reminders) format(t time.Time) string {
	t = t.In(r.loc)
	if t.Year() != r.now().In(r.loc).Year() {
		return t.Format("Mon 2 Jan 2006 15:04")
	}
	return t.Format("Mon 2 Jan 15:04")
}

// machineTime writes a time in the form the tools accept, for reverse
// calls.
func (r *Reminders) machineTime(t time.Time) string { return t.In(r.loc).Format("2006-01-02 15:04") }

// nextOccurrence is the first occurrence of a series after the given time.
func (r *Reminders) nextOccurrence(anchor time.Time, repeat string, after time.Time) time.Time {
	occurrence := repeats[repeat]
	anchor = anchor.In(r.loc)
	for n := 1; ; n++ {
		if next := occurrence(anchor, n); next.After(after) {
			return next
		}
	}
}

// describe writes one reminder as a list line.
func (r *Reminders) describe(item reminder) string {
	line := fmt.Sprintf("#%d %s: %s", item.ID, r.format(item.At), item.Text)
	if item.Why != "" {
		line += " — " + item.Why
	}
	if item.Repeat != "" {
		line += " (" + item.Repeat + ")"
	}
	if item.State == stateSent {
		line += " — said, not marked done"
	}
	return line
}

// sameText compares two reminder texts without regard to case, accents or
// spacing, so the same reminder is not set twice in different words.
func sameText(a, b string) bool {
	return textutil.Fold(textutil.Flatten(a)) == textutil.Fold(textutil.Flatten(b))
}
