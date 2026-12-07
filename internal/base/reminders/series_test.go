package reminders

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"blockclaw/internal/settings"
	"blockclaw/internal/store"
)

// pending lists the reminders not yet said, as list lines.
func (f *fixture) pending(t *testing.T) []string {
	t.Helper()
	items, err := f.r.query("state = ?", statePending)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, item := range items {
		lines = append(lines, f.r.describe(item))
	}
	return lines
}

// sayAll says everything due now.
func (f *fixture) sayAll(t *testing.T) {
	t.Helper()
	for _, item := range f.due(t) {
		if err := f.r.announced(item.id, f.now); err != nil {
			t.Fatal(err)
		}
	}
}

// A repeating reminder said, snoozed and said again, or marked done and
// reopened, is still one series: its next occurrence is set once.
func TestASnoozedOrReopenedRepeatingReminderStaysOneSeries(t *testing.T) {
	f := newFixture(t)
	f.call(t, "add", `{"text":"Water the plants","why":"the owner asked","at":"2026-12-01 09:00","repeat":"daily"}`)
	f.now = time.Date(2026, 12, 1, 9, 0, 0, 0, zone)
	f.sayAll(t)
	f.call(t, "snooze", `{"id":1,"minutes":60}`)
	f.now = f.now.Add(time.Hour)
	f.sayAll(t)
	f.call(t, "done", `{"id":1}`)
	f.call(t, "reopen", `{"id":1}`)
	f.sayAll(t)
	if got := f.pending(t); !slices.Equal(got, []string{"#2 Wed 2 Dec 09:00: Water the plants — the owner asked (daily)"}) {
		t.Errorf("pending = %q, want one next occurrence", got)
	}
}

// A series is counted from its first time: on the 31st it falls on the
// last day of a shorter month and is back on the 31st after it.
func TestARepeatingReminderKeepsItsDay(t *testing.T) {
	f := newFixture(t)
	for _, tt := range []struct {
		repeat string
		anchor time.Time
		want   []string
	}{
		{"monthly", time.Date(2027, 1, 31, 9, 0, 0, 0, zone), []string{"28 Feb 2027", "31 Mar 2027", "30 Apr 2027", "31 May 2027"}},
		{"yearly", time.Date(2028, 2, 29, 9, 0, 0, 0, zone), []string{"28 Feb 2029", "28 Feb 2030", "28 Feb 2031", "29 Feb 2032"}},
		{"weekly", time.Date(2027, 3, 26, 9, 0, 0, 0, zone), []string{"2 Apr 2027", "9 Apr 2027", "16 Apr 2027", "23 Apr 2027"}},
	} {
		var got []string
		after := tt.anchor
		for range tt.want {
			after = f.r.nextOccurrence(tt.anchor, tt.repeat, after)
			got = append(got, after.Format("2 Jan 2006"))
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s from %s = %q, want %q", tt.repeat, tt.anchor.Format("2 Jan 2006"), got, tt.want)
		}
	}
}

// Snoozing an occurrence does not move the series.
func TestASnoozeDoesNotMoveTheSeries(t *testing.T) {
	f := newFixture(t)
	f.call(t, "add", `{"text":"Pay the rent","why":"the owner asked","at":"2027-01-31 09:00","repeat":"monthly"}`)
	f.call(t, "snooze", `{"id":1,"until":"2027-02-02 09:00"}`)
	f.now = time.Date(2027, 2, 2, 9, 0, 0, 0, zone)
	f.sayAll(t)
	if got := f.pending(t); !slices.Equal(got, []string{"#2 Sun 28 Feb 09:00: Pay the rent — the owner asked (monthly)"}) {
		t.Errorf("pending = %q", got)
	}
}

// Reminders set before series were counted from their anchor take the
// first time of their series, and one already continued is not continued
// again.
func TestOlderRemindersJoinTheirSeries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reminders.db")
	db, err := store.Open(path, migrations[:1])
	if err != nil {
		t.Fatal(err)
	}
	insert := "INSERT INTO reminders (text, at, repeat, space, state, created) VALUES (?, ?, 'monthly', 'villa', ?, 0)"
	first := time.Date(2027, 1, 31, 9, 0, 0, 0, zone)
	drifted := time.Date(2027, 3, 3, 9, 0, 0, 0, zone)
	for _, row := range []struct {
		at    time.Time
		state string
	}{{first, stateDone}, {drifted, stateSent}, {time.Date(2027, 4, 3, 9, 0, 0, 0, zone), statePending}} {
		if _, err := db.Exec(insert, "Pay the rent", row.at.Unix(), row.state); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	f := &fixture{now: time.Date(2027, 4, 3, 9, 0, 0, 0, zone)}
	r, err := Open(path, Options{Now: func() time.Time { return f.now }, Location: zone})
	if err != nil {
		t.Fatal(err)
	}
	r.config = settings.Open("", Defaults(), nil)
	t.Cleanup(func() { r.Close() })
	f.r = r
	items, err := r.query("1 = 1")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if !item.Anchor.Equal(first) || item.Followed != (item.ID < 3) {
			t.Errorf("#%d: anchor %s, followed %v", item.ID, item.Anchor, item.Followed)
		}
	}
	// The pending one, said, sets the next on the series' own day.
	f.sayAll(t)
	if got := f.pending(t); !slices.Equal(got, []string{"#4 Fri 30 Apr 09:00: Pay the rent (monthly)"}) {
		t.Errorf("pending = %q", got)
	}
}
