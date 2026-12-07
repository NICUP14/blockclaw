package store

import (
	"fmt"
	"time"
)

// Purposes a model call can have, for the budget breakdown.
const (
	PurposeTask       = "task"
	PurposeWorker     = "worker"
	PurposeClassifier = "classifier"
	PurposeSummary    = "summary"
	PurposeQuick      = "quick" // the fast model going over a message
	PurposeCheck      = "check" // the fast model checking a result
)

// Usage is the cost of one model call, taken from the provider's own
// usage fields.
type Usage struct {
	Time       time.Time
	TaskID     int64
	ChatID     int64
	Purpose    string
	Role       string
	Model      string
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
	USD        float64
}

// AddUsage records one model call.
func (c *Core) AddUsage(u Usage) error {
	if u.Time.IsZero() {
		u.Time = time.Now()
	}
	_, err := c.db.Exec(`INSERT INTO usage
		(ts, task_id, space_id, purpose, role, model, input, output, cache_read, cache_write, usd)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		toUnix(u.Time), u.TaskID, u.ChatID, u.Purpose, u.Role, u.Model,
		u.Input, u.Output, u.CacheRead, u.CacheWrite, u.USD)
	return err
}

// Spend returns the total cost in dollars of calls made in [from, to).
func (c *Core) Spend(from, to time.Time) (float64, error) {
	var total float64
	err := c.db.QueryRow("SELECT COALESCE(SUM(usd), 0) FROM usage WHERE ts >= ? AND ts < ?", toUnix(from), toUnix(to)).Scan(&total)
	return total, err
}

// SpendRow is one line of a budget breakdown.
type SpendRow struct {
	Key        string
	USD        float64
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
	Calls      int64
}

// Dimensions a budget breakdown can be grouped by.
const (
	ByChat    = "chat"
	ByRole    = "role"
	ByModel   = "model"
	ByPurpose = "purpose"
)

// SpendBy breaks the cost of calls made in [from, to) down by one dimension,
// most expensive first.
func (c *Core) SpendBy(dimension string, from, to time.Time) ([]SpendRow, error) {
	// The grouping expression is chosen from a fixed list, never from input.
	var key, join string
	switch dimension {
	case ByChat:
		key = "COALESCE(spaces.name, '(none)')"
		join = "LEFT JOIN spaces ON spaces.id = usage.space_id"
	case ByRole:
		key = "usage.role"
	case ByModel:
		key = "usage.model"
	case ByPurpose:
		key = "usage.purpose"
	default:
		return nil, fmt.Errorf("unknown spend dimension %q", dimension)
	}
	rows, err := c.db.Query(`SELECT `+key+`, SUM(usd), SUM(input), SUM(output), SUM(cache_read), SUM(cache_write), COUNT(*)
		FROM usage `+join+` WHERE ts >= ? AND ts < ? GROUP BY 1 ORDER BY 2 DESC, 1`, toUnix(from), toUnix(to))
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row interface{ Scan(...any) error }) (SpendRow, error) {
		var r SpendRow
		err := row.Scan(&r.Key, &r.USD, &r.Input, &r.Output, &r.CacheRead, &r.CacheWrite, &r.Calls)
		return r, err
	})
}

// MarkBudgetWarning records that the warning for a threshold was sent in the
// given month ("2026-11"). It reports true only the first time, which is
// what makes each warning fire once.
func (c *Core) MarkBudgetWarning(month string, threshold int) (first bool, err error) {
	result, err := c.db.Exec("INSERT OR IGNORE INTO budget_warnings (month, threshold) VALUES (?, ?)", month, threshold)
	if err != nil {
		return false, err
	}
	inserted, err := result.RowsAffected()
	return inserted == 1, err
}
