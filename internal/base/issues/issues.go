// Package issues is the issue log: a deduplicated record of the problems
// the agent and the kernel run into, so that the stack can be improved from
// evidence rather than from memory.
//
// The kernel files what it detects itself (timeouts, crashes, blocked
// sites) through the module's ProblemSink; the agent files friction it notices through the
// report_issue tool. A problem seen before raises the count of its issue
// instead of opening a new one (see Fingerprint), so a flaky tool is one
// issue with a high count.
//
// Only the owner decides what happens to an issue. SetStatus is reached
// from the host's command line (module.go); there is deliberately no tool
// for it, so the agent cannot close or silence what it reported.
package issues

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/settings"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// The states an issue can be in.
const (
	// StatusOpen is a problem that still needs attention.
	StatusOpen = "open"
	// StatusFixed is a problem the owner considers solved. If it happens
	// again it reopens, marked as a regression.
	StatusFixed = "fixed"
	// StatusIgnored is a problem the owner does not want to hear about.
	// It keeps counting silently and appears in no default listing.
	StatusIgnored = "ignored"
)

// Kinds lists the kinds of problem an issue can be.
var Kinds = []string{
	"tool-failure", "timeout", "missing-ability",
	"skill-gap", "false-block", "cost-spike", "user-flagged",
}

// retiredKinds are kinds earlier versions stored, read as the kind that
// covers them now. A site that refused access is a tool that failed;
// missing-capability is the old name of missing-ability.
var retiredKinds = map[string]string{"site-blocked": "tool-failure", "missing-capability": "missing-ability"}

// ErrNotFound is returned when no issue has the given id.
var ErrNotFound = errors.New("issue not found")

// Issue is one known problem.
type Issue struct {
	ID int64
	// Kind is one of Kinds.
	Kind string
	// Where is the ability, box or kernel module it happened in.
	Where string
	// Summary is one line saying what went wrong, from the first report.
	Summary string
	// Evidence is the error text of the latest occurrence, with secrets
	// redacted, trimmed to a few lines.
	Evidence string
	// SuggestedFix is the reporter's proposal, in plain text.
	SuggestedFix string
	// Status is StatusOpen, StatusFixed or StatusIgnored.
	Status string
	// Regression is set once the issue was marked fixed and happened
	// again. It stays set: an issue that came back before deserves a
	// closer look the next time it is called fixed.
	Regression bool
	// Count is how many times the problem was seen.
	Count int
	// TaskIDs are the most recent tasks it was seen in, oldest first, at
	// most stored.tasks (ten) and without duplicates.
	TaskIDs []int64
	// FirstSeen and LastSeen are in UTC, to the second.
	FirstSeen, LastSeen time.Time
}

// Report is one occurrence of a problem, as handed to Record.
type Report struct {
	// Kind must be one of Kinds.
	Kind string
	// Where is the ability, box or kernel module; it may be empty.
	Where string
	// Summary says what went wrong. When empty, the first line of the
	// evidence is used.
	Summary string
	// Evidence is the raw error text. It decides, with Kind and Where,
	// whether this is a repeat of a known issue.
	Evidence     string
	SuggestedFix string
	// TaskID is the task it happened in, 0 outside any task.
	TaskID int64
	// At is when it happened; the zero value means now.
	At time.Time
}

// Filter selects issues for List and ExportMarkdown.
type Filter struct {
	// Status selects issues in one state. Empty selects open and fixed
	// issues; ignored ones are returned only when asked for by name.
	Status string
	// Since, when set, selects issues seen at or after that time, new or
	// again, a regression included: "what happened since the last digest".
	Since time.Time
	// Limit is the most issues to return; 0 means all.
	Limit int
}

// migrations is the schema of issues.db. Unlike the other base features'
// files this one is not an index: there is nothing to rebuild it from.
var migrations = []string{`
CREATE TABLE issues (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	fingerprint   TEXT NOT NULL UNIQUE,
	kind          TEXT NOT NULL,
	location      TEXT NOT NULL,              -- Issue.Where; WHERE is a keyword
	summary       TEXT NOT NULL,
	evidence      TEXT NOT NULL,
	suggested_fix TEXT NOT NULL,
	status        TEXT NOT NULL,
	regression    INTEGER NOT NULL DEFAULT 0,
	count         INTEGER NOT NULL,
	task_ids      TEXT NOT NULL,              -- JSON array, oldest first
	first_seen    INTEGER NOT NULL,           -- Unix seconds
	last_seen     INTEGER NOT NULL
);
CREATE INDEX issues_by_activity ON issues (last_seen);`}

const issueColumns = "id, kind, location, summary, evidence, suggested_fix, status, regression, count, task_ids, first_seen, last_seen"

// Log is the open issue log.
type Log struct {
	db     *sql.DB
	redact func(string) string
	// host is set when the kernel opens the log as a module, and config
	// with it; without, the defaults apply.
	host   contract.Host
	config *settings.File[Settings]
	// mu serialises Record: finding the known issue and updating it must
	// not interleave with another report of the same problem.
	mu sync.Mutex
}

// Open opens the issue log at dbPath, creating it when missing.
//
// redact removes secret values from text; every piece of text is passed
// through it before it is stored. nil stores text as given.
func Open(dbPath string, redact func(string) string) (*Log, error) {
	db, err := store.Open(dbPath, migrations)
	if err != nil {
		return nil, err
	}
	if redact == nil {
		redact = func(text string) string { return text }
	}
	return &Log{db: db, redact: redact}, nil
}

// Close releases the database.
func (l *Log) Close() error { return l.db.Close() }

// Record files a problem. A repeat of a known problem raises its count
// instead of opening a new issue; isNew says which happened. A repeat of a
// fixed issue reopens it as a regression. A repeat of an ignored issue only
// counts.
func (l *Log) Record(r Report) (issue Issue, isNew bool, err error) {
	r, err = l.clean(r)
	if err != nil {
		return Issue{}, false, err
	}
	fingerprint := Fingerprint(r.Kind, r.Where, fingerprintText(r))
	tasks := l.limits().Stored.Tasks

	l.mu.Lock()
	defer l.mu.Unlock()
	tx, err := l.db.Begin()
	if err != nil {
		return Issue{}, false, err
	}
	defer tx.Rollback()

	known, err := scanIssue(tx.QueryRow("SELECT "+issueColumns+" FROM issues WHERE fingerprint = ?", fingerprint))
	switch {
	case errors.Is(err, ErrNotFound):
		issue, err = insertIssue(tx, fingerprint, firstOccurrence(r))
		isNew = true
	case err == nil:
		issue = repeat(known, r, tasks)
		err = updateIssue(tx, issue)
	}
	if err != nil {
		return Issue{}, false, err
	}
	return issue, isNew, tx.Commit()
}

// clean validates a report and brings its text into the form it is stored
// in: redacted, trimmed and bounded.
func (l *Log) clean(r Report) (Report, error) {
	if !slices.Contains(Kinds, r.Kind) {
		return Report{}, fmt.Errorf("unknown issue kind %q: use one of %s", r.Kind, strings.Join(Kinds, ", "))
	}
	limits := l.limits().Stored
	r.Where = textutil.Clip(textutil.Flatten(l.redact(r.Where)), limits.WhereChars)
	r.Evidence = trimEvidence(l.redact(r.Evidence), limits.EvidenceLines, limits.EvidenceChars)
	r.Summary = textutil.Flatten(l.redact(r.Summary))
	if r.Summary == "" {
		r.Summary, _, _ = strings.Cut(r.Evidence, "\n")
	}
	if r.Summary == "" {
		return Report{}, errors.New("an issue needs a summary or evidence")
	}
	r.Summary = textutil.Clip(r.Summary, limits.SummaryChars)
	r.SuggestedFix = textutil.Clip(strings.TrimSpace(l.redact(r.SuggestedFix)), limits.FixChars)
	if r.At.IsZero() {
		r.At = time.Now()
	}
	r.At = r.At.UTC().Truncate(time.Second)
	return r, nil
}

// trimEvidence keeps the first few non-blank lines of an error text. The
// message is at the top; the rest of a stack trace or a dumped page adds
// length without helping to recognise the problem.
func trimEvidence(evidence string, lines, chars int) string {
	var kept []string
	for line := range strings.SplitSeq(evidence, "\n") {
		line = strings.TrimRight(line, " \t\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(kept) == lines {
			kept[len(kept)-1] += " …"
			break
		}
		kept = append(kept, line)
	}
	return textutil.Clip(strings.Join(kept, "\n"), chars)
}

// fingerprintText picks the text that identifies a problem: the error when
// there is one, since it is produced by a machine and repeats exactly; the
// summary otherwise.
func fingerprintText(r Report) string {
	if r.Evidence != "" {
		return r.Evidence
	}
	return r.Summary
}

// firstOccurrence is the issue a report opens.
func firstOccurrence(r Report) Issue {
	issue := Issue{
		Kind: r.Kind, Where: r.Where, Summary: r.Summary, Evidence: r.Evidence, SuggestedFix: r.SuggestedFix,
		Status: StatusOpen, Count: 1, FirstSeen: r.At, LastSeen: r.At,
	}
	if r.TaskID != 0 {
		issue.TaskIDs = []int64{r.TaskID}
	}
	return issue
}

// repeat returns a known issue updated with one more occurrence.
func repeat(known Issue, r Report, tasks int) Issue {
	known.Count++
	// The first summary names the issue for good; the evidence follows the
	// latest occurrence, which is the one worth debugging.
	if r.Evidence != "" {
		known.Evidence = r.Evidence
	}
	if known.SuggestedFix == "" {
		known.SuggestedFix = r.SuggestedFix
	}
	if known.Status == StatusFixed {
		known.Status, known.Regression = StatusOpen, true
	}
	known.TaskIDs = withTask(known.TaskIDs, r.TaskID, tasks)
	// Reports can arrive out of order, for example after a restart.
	if r.At.After(known.LastSeen) {
		known.LastSeen = r.At
	}
	if r.At.Before(known.FirstSeen) {
		known.FirstSeen = r.At
	}
	return known
}

// withTask appends a task to the list of recent tasks, moving it to the end
// if it is already there and keeping the most recent few.
func withTask(taskIDs []int64, taskID int64, most int) []int64 {
	if taskID == 0 {
		return taskIDs
	}
	recent := slices.DeleteFunc(slices.Clone(taskIDs), func(id int64) bool { return id == taskID })
	recent = append(recent, taskID)
	if len(recent) > most {
		recent = recent[len(recent)-most:]
	}
	return recent
}

func insertIssue(tx *sql.Tx, fingerprint string, issue Issue) (Issue, error) {
	result, err := tx.Exec(`
		INSERT INTO issues (fingerprint, kind, location, summary, evidence, suggested_fix, status, regression, count, task_ids, first_seen, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		fingerprint, issue.Kind, issue.Where, issue.Summary, issue.Evidence, issue.SuggestedFix,
		issue.Status, issue.Regression, issue.Count, encodeTaskIDs(issue.TaskIDs), issue.FirstSeen.Unix(), issue.LastSeen.Unix())
	if err != nil {
		return Issue{}, err
	}
	issue.ID, err = result.LastInsertId()
	return issue, err
}

func updateIssue(tx *sql.Tx, issue Issue) error {
	_, err := tx.Exec(`
		UPDATE issues
		SET evidence = ?, suggested_fix = ?, status = ?, regression = ?, count = ?, task_ids = ?, first_seen = ?, last_seen = ?
		WHERE id = ?`,
		issue.Evidence, issue.SuggestedFix, issue.Status, issue.Regression, issue.Count,
		encodeTaskIDs(issue.TaskIDs), issue.FirstSeen.Unix(), issue.LastSeen.Unix(), issue.ID)
	return err
}

func encodeTaskIDs(taskIDs []int64) string {
	if len(taskIDs) == 0 {
		return "[]"
	}
	encoded, _ := json.Marshal(taskIDs) // a slice of integers always encodes
	return string(encoded)
}

// scanner is what *sql.Row and *sql.Rows have in common.
type scanner interface{ Scan(dest ...any) error }

func scanIssue(row scanner) (Issue, error) {
	var issue Issue
	var taskIDs string
	var firstSeen, lastSeen int64
	err := row.Scan(&issue.ID, &issue.Kind, &issue.Where, &issue.Summary, &issue.Evidence, &issue.SuggestedFix,
		&issue.Status, &issue.Regression, &issue.Count, &taskIDs, &firstSeen, &lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return Issue{}, ErrNotFound
	}
	if err != nil {
		return Issue{}, err
	}
	if err := json.Unmarshal([]byte(taskIDs), &issue.TaskIDs); err != nil {
		return Issue{}, fmt.Errorf("issue %d: task ids: %w", issue.ID, err)
	}
	if len(issue.TaskIDs) == 0 {
		issue.TaskIDs = nil // the same as in an issue Record has just opened
	}
	if kind, retired := retiredKinds[issue.Kind]; retired {
		issue.Kind = kind
	}
	issue.FirstSeen, issue.LastSeen = time.Unix(firstSeen, 0).UTC(), time.Unix(lastSeen, 0).UTC()
	return issue, nil
}

// List returns the issues a filter selects, the most recently seen first.
func (l *Log) List(f Filter) ([]Issue, error) {
	query := "SELECT " + issueColumns + " FROM issues WHERE "
	var params []any
	switch f.Status {
	case "":
		query += "status != '" + StatusIgnored + "'"
	case StatusOpen, StatusFixed, StatusIgnored:
		query += "status = ?"
		params = append(params, f.Status)
	default:
		return nil, fmt.Errorf("unknown issue status %q: use open, fixed or ignored", f.Status)
	}
	if !f.Since.IsZero() {
		query += " AND last_seen >= ?"
		params = append(params, f.Since.Unix())
	}
	query += " ORDER BY last_seen DESC, id DESC"
	if f.Limit > 0 {
		query += " LIMIT ?"
		params = append(params, f.Limit)
	}

	rows, err := l.db.Query(query, params...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var issues []Issue
	for rows.Next() {
		issue, err := scanIssue(rows)
		if err != nil {
			return nil, err
		}
		issues = append(issues, issue)
	}
	return issues, rows.Err()
}

// Get returns one issue, or ErrNotFound.
func (l *Log) Get(id int64) (Issue, error) {
	return scanIssue(l.db.QueryRow("SELECT "+issueColumns+" FROM issues WHERE id = ?", id))
}

// SetStatus moves an issue to StatusOpen, StatusFixed or StatusIgnored. It
// is the owner's decision and is not reachable from any tool.
func (l *Log) SetStatus(id int64, status string) error {
	switch status {
	case StatusOpen, StatusFixed, StatusIgnored:
	default:
		return fmt.Errorf("unknown issue status %q: use open, fixed or ignored", status)
	}
	// Record reads an issue and writes it back; a status set in between
	// would be lost without the lock.
	l.mu.Lock()
	defer l.mu.Unlock()
	result, err := l.db.Exec("UPDATE issues SET status = ? WHERE id = ?", status, id)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		return ErrNotFound
	}
	return nil
}
