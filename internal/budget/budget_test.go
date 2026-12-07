package budget

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/config"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

type fixture struct {
	governor *Governor
	core     *store.Core
	audit    *store.Audit
	budget   config.Budget
	now      time.Time
	warnings []Warning
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	core, err := store.OpenCore(filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	audit, err := store.OpenAudit(filepath.Join(dir, "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { core.Close(); audit.Close() })

	f := &fixture{
		core:   core,
		audit:  audit,
		budget: config.Budget{MonthlyUSD: 200, WarnAt: []int{75, 90}},
		now:    time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC),
	}
	f.governor = New(Options{
		Core:   core,
		Audit:  audit,
		Config: func() config.Budget { return f.budget },
		Warn:   func(w Warning) { f.warnings = append(f.warnings, w) },
		Now:    func() time.Time { return f.now },
	})
	return f
}

func (f *fixture) spend(ctx context.Context, usd float64) {
	f.governor.Record(ctx, store.PurposeTask, "default", provider.Result{
		Response: provider.Response{Usage: provider.Usage{Input: 1000, Output: 100}},
		Model:    "anthropic/claude-sonnet-5-5",
		USD:      usd,
	})
}

func TestWarningsFireOncePerThreshold(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	f.spend(ctx, 149)
	if len(f.warnings) != 0 {
		t.Fatalf("warned at $149 of $200: %v", f.warnings)
	}
	f.spend(ctx, 2) // $151: past 75%
	if len(f.warnings) != 1 || f.warnings[0].Threshold != 75 {
		t.Fatalf("warnings at $151 = %v, want the 75%% one", f.warnings)
	}
	f.spend(ctx, 10) // $161: still between the thresholds
	if len(f.warnings) != 1 {
		t.Fatalf("the 75%% warning was repeated: %v", f.warnings)
	}
	f.spend(ctx, 25) // $186: past 90%
	if len(f.warnings) != 2 || f.warnings[1].Threshold != 90 || f.warnings[1].Spent != 186 {
		t.Fatalf("warnings at $186 = %v", f.warnings)
	}
	if text := f.warnings[1].String(); !strings.Contains(text, "$186.00") || !strings.Contains(text, "90%") {
		t.Errorf("warning text = %q", text)
	}
}

func TestOneLargeCallCrossesBothThresholds(t *testing.T) {
	f := newFixture(t)
	f.spend(context.Background(), 195)
	if len(f.warnings) != 2 || f.warnings[0].Threshold != 75 || f.warnings[1].Threshold != 90 {
		t.Errorf("warnings = %v, want 75%% then 90%%", f.warnings)
	}
}

func TestChangingThresholdsChangesWhenWarningsFire(t *testing.T) {
	f := newFixture(t)
	f.budget.WarnAt = []int{90, 50} // unsorted on purpose
	f.spend(context.Background(), 101)
	if len(f.warnings) != 1 || f.warnings[0].Threshold != 50 {
		t.Errorf("warnings = %v, want the new 50%% threshold to fire", f.warnings)
	}

	// Lowering the cap makes the remaining threshold fire on the next call.
	f.budget.MonthlyUSD = 110
	f.spend(context.Background(), 0.01)
	if len(f.warnings) != 2 || f.warnings[1].Threshold != 90 {
		t.Errorf("warnings after lowering the cap = %v", f.warnings)
	}
}

func TestAWarningAtTheCapSaysNothingIsStopped(t *testing.T) {
	at := Warning{Threshold: 100, Spent: 201, Cap: 200}.String()
	if !strings.Contains(at, "100%") || !strings.Contains(at, "Nothing is stopped") {
		t.Errorf("warning at the cap = %q", at)
	}
	if before := (Warning{Threshold: 90, Spent: 181, Cap: 200}).String(); strings.Contains(before, "Nothing is stopped") {
		t.Errorf("warning before the cap = %q", before)
	}
}

func TestANewMonthStartsFromZero(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.spend(ctx, 160)

	f.now = time.Date(2026, 12, 1, 0, 0, 1, 0, time.UTC)
	spent, limit, err := f.governor.Month()
	if err != nil || spent != 0 || limit != 200 {
		t.Errorf("December starts at $%v of $%v, %v", spent, limit, err)
	}
	f.spend(ctx, 160)
	if len(f.warnings) != 2 || f.warnings[1].Threshold != 75 {
		t.Errorf("warnings = %v, want the 75%% warning again in the new month", f.warnings)
	}
}

func TestRecordBooksTheCallAgainstItsTaskAndChat(t *testing.T) {
	f := newFixture(t)
	villa, _ := f.core.EnsureChat("telegram", "1", "villa")
	inbox, _ := f.core.EnsureChat("telegram", "2", "inbox")

	f.spend(guard.WithOrigin(context.Background(), guard.Origin{TaskID: 1, ChatID: villa.ID}), 3)
	f.spend(guard.WithOrigin(context.Background(), guard.Origin{TaskID: 2, ChatID: inbox.ID}), 1)
	f.governor.Record(context.Background(), store.PurposeClassifier, "fast", provider.Result{Model: "anthropic/claude-haiku-5-5", USD: 0.25})

	f.audit.Append(store.Call{Time: f.now, Tool: "browser.open", Effect: "read", Verdict: store.VerdictAllow, DecidedBy: store.DecidedByClass, OK: true, ResultTokens: 12500})
	f.audit.Append(store.Call{Time: f.now, Tool: "browser.submit", Effect: "external", Verdict: store.VerdictBlock, DecidedBy: store.DecidedByClassifier, CostUSD: 0.02})

	report, err := f.governor.Report()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"**Budget for November 2026**: $4.25 of $200 (2%)",
		"- villa: $3.00 in 1 calls",
		"- inbox: $1.00 in 1 calls",
		"- (none): $0.25 in 1 calls",
		"- default: $4.00 in 2 calls",
		"- fast: $0.25 in 1 calls",
		"- browser: 2 calls, about 12,500 tokens of results, 1 blocked, $0.02 of checks",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
}

func TestThousands(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567"} {
		if got := thousands(n); got != want {
			t.Errorf("thousands(%d) = %q, want %q", n, got, want)
		}
	}
}
