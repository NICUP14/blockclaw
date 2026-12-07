package store

import (
	"database/sql"
	"strings"
	"time"
)

// Audit is audit.db: every tool call with its verdict and cost.
// The file is append-only; the database itself refuses updates and deletes.
type Audit struct{ db *sql.DB }

var auditMigrations = []string{`
CREATE TABLE calls (
    id            INTEGER PRIMARY KEY,
    ts            INTEGER NOT NULL,
    task_id       INTEGER NOT NULL DEFAULT 0,
    worker_id     INTEGER NOT NULL DEFAULT 0,  -- 0 for the lead task
    tool          TEXT    NOT NULL,            -- "shell" or "capability.tool"
    effect        TEXT    NOT NULL,            -- read | local | external | secret
    verdict       TEXT    NOT NULL,            -- allow | block
    decided_by    TEXT    NOT NULL,            -- class | rule | classifier | mode | lead | target
    reason        TEXT    NOT NULL DEFAULT '',
    args          TEXT    NOT NULL DEFAULT '', -- redacted and trimmed
    ok            INTEGER NOT NULL DEFAULT 0,
    error         TEXT    NOT NULL DEFAULT '',
    duration_ms   INTEGER NOT NULL DEFAULT 0,
    result_tokens INTEGER NOT NULL DEFAULT 0,
    cost_usd      REAL    NOT NULL DEFAULT 0   -- cost of judging the call
);
CREATE INDEX calls_by_time ON calls(ts);
CREATE INDEX calls_by_task ON calls(task_id);

CREATE TRIGGER calls_no_update BEFORE UPDATE ON calls
BEGIN SELECT RAISE(ABORT, 'the audit log is append-only'); END;

CREATE TRIGGER calls_no_delete BEFORE DELETE ON calls
BEGIN SELECT RAISE(ABORT, 'the audit log is append-only'); END;
`}

// Verdicts and who reached them.
const (
	VerdictAllow = "allow"
	VerdictBlock = "block"

	DecidedByClass      = "class"      // the effect class alone settled it
	DecidedByRule       = "rule"       // a pattern in rules.yaml
	DecidedByClassifier = "classifier" // the separate model call
	DecidedByMode       = "mode"       // a read-only job
	DecidedByLead       = "lead"       // a secret, which only the lead task may use
	DecidedByOwner      = "owner"      // the owner's answer, which alone decides some actions
	// A secret's own targets settle its fills too; those rows carry
	// secrets.ByTarget, "target".

	// EffectSecret marks a row that records a secret being filled in, or
	// refused, rather than a tool call. Its tool is "secret:<name>".
	EffectSecret = "secret"
)

// Call is one audited tool call.
type Call struct {
	ID           int64
	Time         time.Time
	TaskID       int64
	WorkerID     int64
	Tool         string
	Effect       string
	Verdict      string
	DecidedBy    string
	Reason       string
	Args         string
	OK           bool
	Error        string
	Duration     time.Duration
	ResultTokens int
	CostUSD      float64
}

// OpenAudit opens (and if needed creates) audit.db at path.
func OpenAudit(path string) (*Audit, error) {
	db, err := Open(path, auditMigrations)
	if err != nil {
		return nil, err
	}
	return &Audit{db: db}, nil
}

// Close releases the database.
func (a *Audit) Close() error { return a.db.Close() }

// Append adds one call to the log.
func (a *Audit) Append(c Call) error {
	if c.Time.IsZero() {
		c.Time = time.Now()
	}
	_, err := a.db.Exec(`INSERT INTO calls
		(ts, task_id, worker_id, tool, effect, verdict, decided_by, reason, args, ok, error,
		 duration_ms, result_tokens, cost_usd)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		toUnix(c.Time), c.TaskID, c.WorkerID, c.Tool, c.Effect, c.Verdict, c.DecidedBy, c.Reason,
		c.Args, boolToInt(c.OK), c.Error, c.Duration.Milliseconds(), c.ResultTokens, c.CostUSD)
	return err
}

// CallFilter narrows a query of the log. Zero fields do not filter.
type CallFilter struct {
	Since   time.Time
	Until   time.Time
	TaskID  int64
	Verdict string
	Tool    string // exact name, or a prefix ending in "*" such as "memory.*"
	Limit   int
}

// Calls returns matching calls, newest first.
func (a *Audit) Calls(f CallFilter) ([]Call, error) {
	where, args := f.where()
	query := `SELECT id, ts, task_id, worker_id, tool, effect, verdict, decided_by, reason, args,
		ok, error, duration_ms, result_tokens, cost_usd FROM calls` + where + " ORDER BY id DESC"
	if f.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, f.Limit)
	}
	rows, err := a.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row interface{ Scan(...any) error }) (Call, error) {
		var c Call
		var ts, durationMS int64
		var ok int
		err := row.Scan(&c.ID, &ts, &c.TaskID, &c.WorkerID, &c.Tool, &c.Effect, &c.Verdict, &c.DecidedBy,
			&c.Reason, &c.Args, &ok, &c.Error, &durationMS, &c.ResultTokens, &c.CostUSD)
		c.Time, c.OK, c.Duration = fromUnix(ts), ok != 0, time.Duration(durationMS)*time.Millisecond
		return c, err
	})
}

func (f CallFilter) where() (string, []any) {
	var clauses []string
	var args []any
	add := func(clause string, arg any) {
		clauses = append(clauses, clause)
		args = append(args, arg)
	}
	if !f.Since.IsZero() {
		add("ts >= ?", toUnix(f.Since))
	}
	if !f.Until.IsZero() {
		add("ts < ?", toUnix(f.Until))
	}
	if f.TaskID != 0 {
		add("task_id = ?", f.TaskID)
	}
	if f.Verdict != "" {
		add("verdict = ?", f.Verdict)
	}
	if prefix, isPrefix := strings.CutSuffix(f.Tool, "*"); isPrefix {
		add("substr(tool, 1, ?) = ?", len(prefix))
		args = append(args, prefix)
	} else if f.Tool != "" {
		add("tool = ?", f.Tool)
	}
	if len(clauses) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// ToolCount is how many matching calls were made to one tool.
type ToolCount struct {
	Tool  string
	Calls int64
}

// ToolCounts counts the matching calls by tool, in the order each tool was
// first called. Rows that record a secret's use are not tool calls and are
// left out. f.Limit is ignored: every tool is counted.
func (a *Audit) ToolCounts(f CallFilter) ([]ToolCount, error) {
	where, args := f.where()
	if where == "" {
		where = " WHERE effect != ?"
	} else {
		where += " AND effect != ?"
	}
	args = append(args, EffectSecret)
	rows, err := a.db.Query(`SELECT tool, COUNT(*) FROM calls`+where+` GROUP BY tool ORDER BY MIN(id)`, args...)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row interface{ Scan(...any) error }) (ToolCount, error) {
		var c ToolCount
		err := row.Scan(&c.Tool, &c.Calls)
		return c, err
	})
}

// ToolStats summarises the calls made to one ability.
type ToolStats struct {
	Ability      string // the part of the tool name before the first dot
	Calls        int64
	Blocked      int64
	Failed       int64
	ResultTokens int64
	CostUSD      float64
}

// StatsByAbility summarises calls made in [from, to), busiest first.
func (a *Audit) StatsByAbility(from, to time.Time) ([]ToolStats, error) {
	rows, err := a.db.Query(`
		SELECT CASE WHEN instr(tool, '.') > 0 THEN substr(tool, 1, instr(tool, '.') - 1) ELSE tool END,
		       COUNT(*),
		       SUM(verdict = 'block'),
		       SUM(verdict = 'allow' AND ok = 0),
		       SUM(result_tokens),
		       SUM(cost_usd)
		FROM calls WHERE ts >= ? AND ts < ? AND effect != 'secret' GROUP BY 1 ORDER BY 2 DESC, 1`, toUnix(from), toUnix(to))
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row interface{ Scan(...any) error }) (ToolStats, error) {
		var s ToolStats
		err := row.Scan(&s.Ability, &s.Calls, &s.Blocked, &s.Failed, &s.ResultTokens, &s.CostUSD)
		return s, err
	})
}

// OpenAuditReadOnly opens an existing audit.db without the right to
// change it.
func OpenAuditReadOnly(path string) (*Audit, error) {
	db, err := OpenReadOnly(path)
	if err != nil {
		return nil, err
	}
	return &Audit{db: db}, nil
}
