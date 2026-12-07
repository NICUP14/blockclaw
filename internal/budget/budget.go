// Package budget is the budget governor: it records what every model call
// cost and warns the owner as the month's spend crosses each threshold.
//
// Nothing is ever cut back automatically. The governor only measures and
// tells.
package budget

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"blockclaw/internal/config"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// Governor records spend in core.db and raises the budget warnings.
type Governor struct {
	core   *store.Core
	audit  *store.Audit
	config func() config.Budget
	warn   func(Warning)
	now    func() time.Time
	logger *slog.Logger
}

// Warning says the month's spend has crossed one threshold.
type Warning struct {
	Threshold int // percent of the monthly cap
	Spent     float64
	Cap       float64
}

func (w Warning) String() string {
	text := fmt.Sprintf("Budget: $%.2f of this month's $%.0f is spent, past the %d%% mark.", w.Spent, w.Cap, w.Threshold)
	if w.Threshold >= 100 {
		// The cap is a yardstick, not a brake: say so when it is reached.
		text += " Nothing is stopped: tasks keep running and spending until you change something."
	}
	return text
}

// Options configures a Governor.
type Options struct {
	Core *store.Core
	// Audit is optional; with it Report can break calls down by ability.
	Audit *store.Audit
	// Config returns the current budget settings. It is a function so a
	// changed config.yaml takes effect without rebuilding the governor.
	Config func() config.Budget
	// Warn is called once per threshold per month. It may be nil.
	Warn func(Warning)
	// Now is the clock; nil means time.Now.
	Now    func() time.Time
	Logger *slog.Logger
}

// New returns a governor.
func New(opts Options) *Governor {
	g := &Governor{core: opts.Core, audit: opts.Audit, config: opts.Config, warn: opts.Warn, now: opts.Now, logger: opts.Logger}
	if g.now == nil {
		g.now = time.Now
	}
	if g.logger == nil {
		g.logger = slog.Default()
	}
	return g
}

// Record books one model call against the task and chat carried by ctx,
// then checks the thresholds. purpose is one of store.Purpose*.
func (g *Governor) Record(ctx context.Context, purpose, role string, result provider.Result) {
	origin := guard.OriginFrom(ctx)
	err := g.core.AddUsage(store.Usage{
		Time:       g.now(),
		TaskID:     origin.TaskID,
		ChatID:     origin.ChatID,
		Purpose:    purpose,
		Role:       role,
		Model:      result.Model,
		Input:      result.Usage.Input,
		Output:     result.Usage.Output,
		CacheRead:  result.Usage.CacheRead,
		CacheWrite: result.Usage.CacheWrite,
		USD:        result.USD,
	})
	if err != nil {
		g.logger.Error("could not record model usage", "error", err)
		return
	}
	g.checkThresholds()
}

// monthBounds returns the first instant of the current month and of the next.
func (g *Governor) monthBounds() (from, to time.Time) {
	now := g.now()
	from = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	return from, from.AddDate(0, 1, 0)
}

// Month returns what was spent this month and the monthly cap.
func (g *Governor) Month() (spent, limit float64, err error) {
	from, to := g.monthBounds()
	spent, err = g.core.Spend(from, to)
	return spent, g.config().MonthlyUSD, err
}

// checkThresholds sends the warning for every threshold the month's spend
// has reached and that has not been announced yet this month.
func (g *Governor) checkThresholds() {
	spent, limit, err := g.Month()
	if err != nil || limit <= 0 {
		return
	}
	from, _ := g.monthBounds()
	month := from.Format("2006-01")

	thresholds := append([]int(nil), g.config().WarnAt...)
	sort.Ints(thresholds)
	for _, threshold := range thresholds {
		if spent < limit*float64(threshold)/100 {
			break
		}
		first, err := g.core.MarkBudgetWarning(month, threshold)
		if err != nil {
			g.logger.Error("could not record a budget warning", "error", err)
			return
		}
		if first && g.warn != nil {
			g.warn(Warning{Threshold: threshold, Spent: spent, Cap: limit})
		}
	}
}

// Report is the text behind /budget: this month's spend by chat, by role
// and by ability.
func (g *Governor) Report() (string, error) {
	from, to := g.monthBounds()
	spent, limit, err := g.Month()
	if err != nil {
		return "", err
	}

	var b strings.Builder
	fmt.Fprintf(&b, "**Budget for %s**: $%.2f of $%.0f (%.0f%%)\n", from.Format("January 2006"), spent, limit, percent(spent, limit))

	for _, section := range []struct{ title, dimension string }{
		{"By chat", store.ByChat},
		{"By role", store.ByRole},
	} {
		rows, err := g.core.SpendBy(section.dimension, from, to)
		if err != nil {
			return "", err
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n**%s**\n", section.title)
		for _, row := range rows {
			fmt.Fprintf(&b, "- %s: $%.2f in %d calls\n", row.Key, row.USD, row.Calls)
		}
	}

	if g.audit != nil {
		stats, err := g.audit.StatsByAbility(from, to)
		if err != nil {
			return "", err
		}
		if len(stats) > 0 {
			b.WriteString("\n**By ability**\n")
			for _, s := range stats {
				fmt.Fprintf(&b, "- %s: %d calls, about %s tokens of results", s.Ability, s.Calls, thousands(s.ResultTokens))
				if s.Blocked > 0 {
					fmt.Fprintf(&b, ", %d blocked", s.Blocked)
				}
				if s.CostUSD > 0 {
					fmt.Fprintf(&b, ", $%.2f of checks", s.CostUSD)
				}
				b.WriteString("\n")
			}
		}
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func percent(part, whole float64) float64 {
	if whole <= 0 {
		return 0
	}
	return 100 * part / whole
}

// thousands writes 1234567 as "1,234,567".
func thousands(n int64) string {
	digits := fmt.Sprint(n)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}
