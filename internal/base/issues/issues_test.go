package issues

import (
	"blockclaw/internal/contract"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"blockclaw/internal/guard"
)

func openLog(t *testing.T, redact func(string) string) *Log {
	t.Helper()
	log, err := Open(filepath.Join(t.TempDir(), "db", "issues.db"), redact)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { log.Close() })
	return log
}

// record files a report that must be accepted.
func record(t *testing.T, log *Log, r Report) (Issue, bool) {
	t.Helper()
	issue, isNew, err := log.Record(r)
	if err != nil {
		t.Fatalf("Record(%+v): %v", r, err)
	}
	return issue, isNew
}

func rowCount(t *testing.T, log *Log) int {
	t.Helper()
	var rows int
	if err := log.db.QueryRow("SELECT COUNT(*) FROM issues").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

var noon = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

func TestARepeatRaisesTheCountInsteadOfOpeningAnIssue(t *testing.T) {
	log := openLog(t, nil)

	first, isNew := record(t, log, Report{
		Kind: "timeout", Where: "browser", Summary: "page load timed out",
		Evidence: "timeout after 61.2s calling browser.open (task 4812)", TaskID: 4812, At: noon,
	})
	if !isNew || first.ID == 0 || first.Count != 1 || first.Status != StatusOpen || first.Regression {
		t.Fatalf("first report = %+v, new %v; want a new open issue with count 1", first, isNew)
	}
	if !first.FirstSeen.Equal(noon) || !first.LastSeen.Equal(noon) || !slices.Equal(first.TaskIDs, []int64{4812}) {
		t.Errorf("first report = %+v", first)
	}

	second, isNew := record(t, log, Report{
		Kind: "timeout", Where: "Browser", Summary: "the page did not load in time",
		Evidence: "timeout after 59.8s calling browser.open (task 4901)", SuggestedFix: "raise the page load timeout",
		TaskID: 4901, At: noon.Add(time.Hour),
	})
	if isNew || second.ID != first.ID || second.Count != 2 {
		t.Fatalf("repeat = %+v, new %v; want the same issue with count 2", second, isNew)
	}
	if rows := rowCount(t, log); rows != 1 {
		t.Errorf("the log has %d rows after a repeat, want 1", rows)
	}
	// The first summary names the issue; evidence follows the latest
	// occurrence; a fix is filled in when there was none.
	if second.Summary != "page load timed out" || !strings.Contains(second.Evidence, "59.8s") || second.SuggestedFix != "raise the page load timeout" {
		t.Errorf("repeat = %+v", second)
	}
	if !second.FirstSeen.Equal(noon) || !second.LastSeen.Equal(noon.Add(time.Hour)) || !slices.Equal(second.TaskIDs, []int64{4812, 4901}) {
		t.Errorf("repeat = %+v", second)
	}

	// A later fix does not replace the first one, and what Record returned
	// is what was stored.
	third, _ := record(t, log, Report{Kind: "timeout", Where: "browser", Evidence: "timeout after 3s calling browser.open (task 1)", SuggestedFix: "another idea"})
	if third.SuggestedFix != "raise the page load timeout" || third.Count != 3 {
		t.Errorf("third occurrence = %+v", third)
	}
	stored, err := log.Get(first.ID)
	if err != nil || stored.Count != 3 || stored.Summary != third.Summary || !slices.Equal(stored.TaskIDs, third.TaskIDs) {
		t.Errorf("Get = %+v, %v; want what Record returned: %+v", stored, err, third)
	}

	// Another tool, another kind or another place is another issue.
	for _, other := range []Report{
		{Kind: "timeout", Where: "browser", Evidence: "timeout after 61.2s calling browser.click (task 4812)"},
		{Kind: "tool-failure", Where: "browser", Evidence: "timeout after 61.2s calling browser.open (task 4812)"},
		{Kind: "timeout", Where: "mail", Evidence: "timeout after 61.2s calling browser.open (task 4812)"},
	} {
		if issue, isNew := record(t, log, other); !isNew || issue.ID == first.ID {
			t.Errorf("Record(%+v) was merged into issue %d, want a new issue", other, issue.ID)
		}
	}
}

func TestRecordValidatesAndFillsIn(t *testing.T) {
	log := openLog(t, nil)

	if _, _, err := log.Record(Report{Kind: "annoyance", Summary: "x"}); err == nil || !strings.Contains(err.Error(), "tool-failure, timeout") {
		t.Errorf("unknown kind: err = %v, want the list of kinds", err)
	}
	if _, _, err := log.Record(Report{Kind: "timeout"}); err == nil {
		t.Error("a report without summary or evidence was accepted")
	}

	// Without a summary the first line of the evidence names the issue, and
	// without a time it happened now.
	before := time.Now().Add(-time.Second)
	issue, _ := record(t, log, Report{Kind: "tool-failure", Evidence: "\n  \nexit status 1\nstack trace follows"})
	if issue.Summary != "exit status 1" || issue.LastSeen.Before(before) || issue.LastSeen.Location() != time.UTC {
		t.Errorf("issue = %+v", issue)
	}
	if issue.TaskIDs != nil || issue.Where != "" {
		t.Errorf("a report outside a task has tasks %v and where %q", issue.TaskIDs, issue.Where)
	}

	// Without evidence the summary identifies the problem.
	a, _ := record(t, log, Report{Kind: "skill-gap", Where: "estimate", Summary: "the skill does not say how to read F3 forms"})
	b, isNew := record(t, log, Report{Kind: "skill-gap", Where: "estimate", Summary: "The skill does not say how to read  F3 forms"})
	if isNew || a.ID != b.ID {
		t.Errorf("the same summary opened a second issue: %d and %d", a.ID, b.ID)
	}
}

func TestStoredTextIsBounded(t *testing.T) {
	log := openLog(t, nil)
	evidence := "line 1  \r\n\n\nline 2\nline 3\nline 4\nline 5\nline 6\nline 7\nline 8"
	issue, _ := record(t, log, Report{
		Kind: "tool-failure", Where: strings.Repeat("w", 500), Summary: "multi\nline   summary " + strings.Repeat("s", 500),
		Evidence: evidence, SuggestedFix: "  " + strings.Repeat("f", 5000),
	})
	if issue.Evidence != "line 1\nline 2\nline 3\nline 4\nline 5\nline 6 …" {
		t.Errorf("evidence = %q, want the first six non-blank lines", issue.Evidence)
	}
	if strings.Contains(issue.Summary, "\n") || !strings.HasPrefix(issue.Summary, "multi line summary sss") {
		t.Errorf("summary = %q, want one line", issue.Summary)
	}
	for name, field := range map[string]struct {
		text  string
		limit int
	}{
		"summary": {issue.Summary, Defaults().Stored.SummaryChars}, "where": {issue.Where, Defaults().Stored.WhereChars}, "suggested fix": {issue.SuggestedFix, Defaults().Stored.FixChars},
	} {
		if n := len([]rune(field.text)); n != field.limit || !strings.HasSuffix(field.text, "…") {
			t.Errorf("%s has %d characters, want it cut to %d with an ellipsis", name, n, field.limit)
		}
	}

	long, _ := record(t, log, Report{Kind: "tool-failure", Evidence: strings.Repeat("é", 5000)})
	if n := len([]rune(long.Evidence)); n != Defaults().Stored.EvidenceChars {
		t.Errorf("one long evidence line was kept at %d characters, want %d", n, Defaults().Stored.EvidenceChars)
	}
}

func TestAFixedIssueThatRepeatsReopensAsARegression(t *testing.T) {
	log := openLog(t, nil)
	report := Report{Kind: "tool-failure", Where: "cad", Evidence: "export_dxf: exit status 1"}
	issue, _ := record(t, log, report)

	if err := log.SetStatus(issue.ID, StatusFixed); err != nil {
		t.Fatal(err)
	}
	if fixed, _ := log.Get(issue.ID); fixed.Status != StatusFixed || fixed.Regression {
		t.Errorf("after SetStatus(fixed): %+v", fixed)
	}
	if open, _ := log.List(Filter{Status: StatusOpen}); len(open) != 0 {
		t.Errorf("a fixed issue is listed as open: %+v", open)
	}

	again, isNew := record(t, log, report)
	if isNew || again.ID != issue.ID || again.Status != StatusOpen || !again.Regression || again.Count != 2 {
		t.Errorf("repeat of a fixed issue = %+v, new %v; want it reopened as a regression", again, isNew)
	}
	if stored, _ := log.Get(issue.ID); stored.Status != StatusOpen || !stored.Regression {
		t.Errorf("stored after the regression: %+v", stored)
	}

	// Having come back once stays on record through the next fix.
	log.SetStatus(issue.ID, StatusFixed)
	if fixed, _ := log.Get(issue.ID); fixed.Status != StatusFixed || !fixed.Regression {
		t.Errorf("fixed a second time: %+v", fixed)
	}
}

func TestAnIgnoredIssueCountsSilently(t *testing.T) {
	log := openLog(t, nil)
	report := Report{Kind: "tool-failure", Where: "browser", Evidence: "403 from example.com"}
	issue, _ := record(t, log, report)
	other, _ := record(t, log, Report{Kind: "timeout", Where: "mail", Evidence: "imap timeout"})
	if err := log.SetStatus(issue.ID, StatusIgnored); err != nil {
		t.Fatal(err)
	}

	again, isNew := record(t, log, report)
	if isNew || again.Status != StatusIgnored || again.Count != 2 || again.Regression {
		t.Errorf("repeat of an ignored issue = %+v, new %v; want it to stay ignored with count 2", again, isNew)
	}

	// It is in no listing unless asked for by name.
	for name, filter := range map[string]Filter{"default": {}, "open": {Status: StatusOpen}, "recent": {Since: noon.AddDate(-1, 0, 0)}} {
		listed, err := log.List(filter)
		if err != nil || len(listed) != 1 || listed[0].ID != other.ID {
			t.Errorf("List(%s) = %+v, %v; want only the issue that is not ignored", name, listed, err)
		}
	}
	if ignored, _ := log.List(Filter{Status: StatusIgnored}); len(ignored) != 1 || ignored[0].ID != issue.ID || ignored[0].Count != 2 {
		t.Errorf("List(ignored) = %+v", ignored)
	}
	listing := call(t, log, 0, "list", `{}`)
	if strings.Contains(listing, "example.com") || !strings.Contains(listing, "imap timeout") {
		t.Errorf("the list tool shows %q, want it without the ignored issue", listing)
	}
	if listing := call(t, log, 0, "list", `{"status": "ignored"}`); !strings.Contains(listing, "403 from example.com") {
		t.Errorf(`list with status "ignored" shows %q`, listing)
	}
	// A time window, as the daily digest asks for "new today".
	if listing := call(t, log, 0, "list", `{"since_hours": 24}`); !strings.Contains(listing, "imap timeout") {
		t.Errorf("list of the last day shows %q", listing)
	}
}

func TestTaskIDsKeepTheLastTenWithoutDuplicates(t *testing.T) {
	log := openLog(t, nil)
	var issue Issue
	for _, taskID := range []int64{1, 2, 3, 0, 2, 4, 5, 6, 7, 8, 9, 10, 11, 12, 3} {
		issue, _ = record(t, log, Report{Kind: "timeout", Evidence: "imap timeout", TaskID: taskID})
	}
	if want := []int64{4, 5, 6, 7, 8, 9, 10, 11, 12, 3}; !slices.Equal(issue.TaskIDs, want) {
		t.Errorf("TaskIDs = %v, want %v: the ten most recent, a repeated task moved to the end", issue.TaskIDs, want)
	}
	if issue.Count != 15 {
		t.Errorf("Count = %d, want 15: an occurrence outside a task counts too", issue.Count)
	}
}

func TestRedactionIsAppliedToEverythingStored(t *testing.T) {
	redact := strings.NewReplacer("hunter22", "[secret:imap_password]").Replace
	log := openLog(t, redact)

	issue, _ := record(t, log, Report{
		Kind: "tool-failure", Where: "mail hunter22", Summary: "login with hunter22 failed",
		Evidence: "LOGIN ana hunter22\nNO authentication failed", SuggestedFix: "do not log hunter22",
	})
	stored, err := log.Get(issue.ID)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"summary": stored.Summary, "where": stored.Where, "evidence": stored.Evidence, "suggested fix": stored.SuggestedFix} {
		if strings.Contains(text, "hunter22") || !strings.Contains(text, "[secret:imap_password]") {
			t.Errorf("%s was stored as %q, want the secret redacted", name, text)
		}
	}

	// The secret must not survive in the database file in any column.
	var dump string
	log.db.QueryRow("SELECT group_concat(fingerprint || summary || evidence || suggested_fix || location) FROM issues").Scan(&dump)
	if strings.Contains(dump, "hunter22") {
		t.Error("the secret is in the database")
	}
	// A rotated secret does not turn a known problem into a new one.
	rotated := openLog(t, strings.NewReplacer("hunter22", "[secret:imap_password]", "s3cret-two", "[secret:imap_password]").Replace)
	a, _ := record(t, rotated, Report{Kind: "tool-failure", Evidence: "LOGIN ana hunter22 failed"})
	b, isNew := record(t, rotated, Report{Kind: "tool-failure", Evidence: "LOGIN ana s3cret-two failed"})
	if isNew || a.ID != b.ID {
		t.Error("the fingerprint depends on the secret's value")
	}
}

func TestListFiltersAndOrder(t *testing.T) {
	log := openLog(t, nil)
	old, _ := record(t, log, Report{Kind: "timeout", Evidence: "old problem", At: noon.Add(-48 * time.Hour)})
	mid, _ := record(t, log, Report{Kind: "timeout", Evidence: "middle problem", At: noon.Add(-24 * time.Hour)})
	recent, _ := record(t, log, Report{Kind: "timeout", Evidence: "recent problem", At: noon})
	log.SetStatus(mid.ID, StatusFixed)

	ids := func(f Filter) []int64 {
		t.Helper()
		issues, err := log.List(f)
		if err != nil {
			t.Fatalf("List(%+v): %v", f, err)
		}
		var ids []int64
		for _, issue := range issues {
			ids = append(ids, issue.ID)
		}
		return ids
	}
	if got := ids(Filter{}); !slices.Equal(got, []int64{recent.ID, mid.ID, old.ID}) {
		t.Errorf("List() = %v, want the most recently seen first", got)
	}
	// Activity moves an old issue to the top.
	record(t, log, Report{Kind: "timeout", Evidence: "old problem", At: noon.Add(time.Hour)})
	if got := ids(Filter{}); !slices.Equal(got, []int64{old.ID, recent.ID, mid.ID}) {
		t.Errorf("List() after a repeat = %v, want the repeated issue first", got)
	}
	if got := ids(Filter{Status: StatusFixed}); !slices.Equal(got, []int64{mid.ID}) {
		t.Errorf("List(fixed) = %v", got)
	}
	// Since is about when an issue was last seen: an old one that came
	// back counts, and so does one that came back after a fix.
	if got := ids(Filter{Since: noon.Add(-30 * time.Hour)}); !slices.Equal(got, []int64{old.ID, recent.ID, mid.ID}) {
		t.Errorf("List(since) = %v, want the issues seen in the window", got)
	}
	if got := ids(Filter{Since: noon.Add(30 * time.Minute)}); !slices.Equal(got, []int64{old.ID}) {
		t.Errorf("List(since) = %v, want only the issue seen again", got)
	}
	if got := ids(Filter{Limit: 1}); !slices.Equal(got, []int64{old.ID}) {
		t.Errorf("List(limit 1) = %v", got)
	}
	if _, err := log.List(Filter{Status: "closed"}); err == nil {
		t.Error("List accepted an unknown status")
	}
	record(t, log, Report{Kind: "timeout", Evidence: "middle problem", At: noon.Add(2 * time.Hour)})
	if got, err := log.List(Filter{Since: noon.Add(90 * time.Minute)}); err != nil || len(got) != 1 || got[0].ID != mid.ID || !got[0].Regression {
		t.Errorf("List(since) = %+v, %v; want the regression", got, err)
	}
}

func TestGetAndSetStatusOfUnknownIssues(t *testing.T) {
	log := openLog(t, nil)
	if _, err := log.Get(42); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get(42) err = %v, want ErrNotFound", err)
	}
	if err := log.SetStatus(42, StatusFixed); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetStatus(42) err = %v, want ErrNotFound", err)
	}
	issue, _ := record(t, log, Report{Kind: "timeout", Evidence: "x"})
	if err := log.SetStatus(issue.ID, "closed"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("SetStatus with an unknown status: err = %v", err)
	}
}

func TestConcurrentReportsOfOneProblemEndAsOneIssue(t *testing.T) {
	log := openLog(t, nil)
	const reporters, reportsEach = 8, 25

	var wg sync.WaitGroup
	for reporter := range reporters {
		wg.Go(func() {
			for i := range reportsEach {
				_, _, err := log.Record(Report{
					Kind: "timeout", Where: "browser", TaskID: int64(reporter + 1),
					Evidence: "timeout after " + time.Duration(i+reporter).String() + " calling browser.open",
				})
				if err != nil {
					t.Errorf("Record: %v", err)
				}
				// Readers and the owner's commands run alongside.
				if _, err := log.List(Filter{}); err != nil {
					t.Errorf("List: %v", err)
				}
			}
		})
	}
	wg.Wait()

	issues, err := log.List(Filter{})
	if err != nil || len(issues) != 1 {
		t.Fatalf("List = %d issues, %v; want exactly one", len(issues), err)
	}
	if issues[0].Count != reporters*reportsEach {
		t.Errorf("Count = %d, want %d: no report may be lost", issues[0].Count, reporters*reportsEach)
	}
	if len(issues[0].TaskIDs) != reporters {
		t.Errorf("TaskIDs = %v, want each of the %d tasks once", issues[0].TaskIDs, reporters)
	}
}

func TestExportMarkdown(t *testing.T) {
	log := openLog(t, nil)
	var empty bytes.Buffer
	if err := log.ExportMarkdown(&empty, Filter{}); err != nil || empty.String() != "# Issues\n\nNo issues.\n" {
		t.Errorf("export of an empty log = %q, %v", empty.String(), err)
	}

	timeout := Report{
		Kind: "timeout", Where: "browser", Summary: "page load timed out",
		Evidence: "timeout after 61.2s calling browser.open\n```\nnested fence\n```", SuggestedFix: "raise the page load timeout",
		TaskID: 4812, At: noon,
	}
	first, _ := record(t, log, timeout)
	log.SetStatus(first.ID, StatusFixed)
	timeout.TaskID, timeout.At = 4901, noon.Add(90*time.Minute)
	record(t, log, timeout)
	record(t, log, Report{Kind: "missing-ability", Summary: "no tool reads DWG files", At: noon.Add(-time.Hour)})
	ignored, _ := record(t, log, Report{Kind: "tool-failure", Summary: "captcha on a site nobody needs", At: noon})
	log.SetStatus(ignored.ID, StatusIgnored)

	var out bytes.Buffer
	if err := log.ExportMarkdown(&out, Filter{}); err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"# Issues",
		"",
		"2 issues, most recently seen first.",
		"",
		"## #1 page load timed out",
		"",
		"- Kind: timeout",
		"- Where: browser",
		"- Status: open (regression: it was fixed and happened again)",
		"- Count: 2",
		"- First seen: 2026-11-29 12:00 UTC",
		"- Last seen: 2026-11-29 13:30 UTC",
		"- Tasks: 4812, 4901",
		"",
		"Evidence (latest occurrence):",
		"",
		"````",
		"timeout after 61.2s calling browser.open",
		"```",
		"nested fence",
		"```",
		"````",
		"",
		"Suggested fix:",
		"",
		"raise the page load timeout",
		"",
		"## #2 no tool reads DWG files",
		"",
		"- Kind: missing-ability",
		"- Where: -",
		"- Status: open",
		"- Count: 1",
		"- First seen: 2026-11-29 11:00 UTC",
		"- Last seen: 2026-11-29 11:00 UTC",
		"- Tasks: -",
		"",
	}, "\n")
	if out.String() != want {
		t.Errorf("export =\n%s\nwant\n%s", out.String(), want)
	}

	out.Reset()
	if err := log.ExportMarkdown(&out, Filter{Status: StatusIgnored}); err != nil || !strings.Contains(out.String(), "1 issue, most") || !strings.Contains(out.String(), "captcha") {
		t.Errorf("export of ignored issues = %q, %v", out.String(), err)
	}
	if err := log.ExportMarkdown(failingWriter{}, Filter{}); err == nil {
		t.Error("a failing writer went unnoticed")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// call runs a tool as the given task and returns the text of its result,
// which must not be an error.
func call(t *testing.T, log *Log, taskID int64, tool, args string) string {
	t.Helper()
	result := callRaw(t, log, taskID, tool, args)
	if result.IsError {
		t.Fatalf("%s(%s) reported: %s", tool, args, result.Text())
	}
	return result.Text()
}

func callRaw(t *testing.T, log *Log, taskID int64, tool, args string) contract.Result {
	t.Helper()
	ctx := guard.WithOrigin(context.Background(), guard.Origin{TaskID: taskID})
	result, err := log.Call(ctx, tool, json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s(%s): %v", tool, args, err)
	}
	return result
}

func TestReportIssueTool(t *testing.T) {
	log := openLog(t, strings.NewReplacer("hunter22", "[secret]").Replace)
	report := `{"kind": "tool-failure", "summary": "DXF export fails on layers with diacritics", "where": "cad.export_dxf",
		"evidence": "export_dxf: exit status 1: invalid layer name (password hunter22)", "suggested_fix": "escape layer names"}`

	if got := call(t, log, 4812, "report_issue", report); got != "Filed as new issue #1 (DXF export fails on layers with diacritics)." {
		t.Errorf("first report replied %q", got)
	}
	if got := call(t, log, 4901, "report_issue", report); got != "Known issue #1 (DXF export fails on layers with diacritics): this is its 2nd occurrence." {
		t.Errorf("second report replied %q", got)
	}
	issue, err := log.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Kind != "tool-failure" || issue.Where != "cad.export_dxf" || issue.SuggestedFix != "escape layer names" || issue.Count != 2 {
		t.Errorf("stored issue = %+v", issue)
	}
	if !slices.Equal(issue.TaskIDs, []int64{4812, 4901}) {
		t.Errorf("TaskIDs = %v, want the tasks the reports came from", issue.TaskIDs)
	}
	if strings.Contains(issue.Evidence, "hunter22") {
		t.Errorf("evidence was stored unredacted: %q", issue.Evidence)
	}

	refusals := map[string]string{
		`{"kind": "annoyance", "summary": "x"}`:   "use one of tool-failure, timeout, missing-ability, skill-gap, false-block, cost-spike, user-flagged",
		`{"kind": "timeout", "summary": "  "}`:    "summary is empty",
		`{"kind": "timeout", "summary": 7}`:       "invalid arguments",
		`{"kind": "timeout", "summary": "x"`:      "invalid arguments",
		`{"summary": "no kind was given at all"}`: "unknown kind",
	}
	for args, want := range refusals {
		if result := callRaw(t, log, 1, "report_issue", args); !result.IsError || !strings.Contains(result.Text(), want) {
			t.Errorf("report_issue(%s) = %q (error %v), want an error mentioning %q", args, result.Text(), result.IsError, want)
		}
	}
	if rows := rowCount(t, log); rows != 1 {
		t.Errorf("refused reports left %d rows, want 1", rows)
	}
}

func TestListTool(t *testing.T) {
	log := openLog(t, nil)
	if got := call(t, log, 0, "list", ``); got != "No open issues." {
		t.Errorf("list of an empty log = %q", got)
	}

	flaky := Report{Kind: "timeout", Where: "browser", Summary: "page load timed out", Evidence: "timeout calling browser.open", At: noon}
	first, _ := record(t, log, flaky)
	log.SetStatus(first.ID, StatusFixed)
	flaky.At = noon.Add(time.Hour)
	record(t, log, flaky)
	record(t, log, Report{Kind: "missing-ability", Summary: "no tool reads DWG files", At: noon.Add(2 * time.Hour)})
	done, _ := record(t, log, Report{Kind: "skill-gap", Where: "estimate", Summary: "skill lacked the F3 layout", At: noon})
	log.SetStatus(done.ID, StatusFixed)

	want := "#2 missing-ability - ×1, last 2026-11-29 14:00 UTC: no tool reads DWG files\n" +
		"#1 timeout browser ×2, last 2026-11-29 13:00 UTC: page load timed out [regression]"
	if got := call(t, log, 0, "list", `{}`); got != want {
		t.Errorf("list =\n%s\nwant\n%s", got, want)
	}
	if got := call(t, log, 0, "list", `{"status": "fixed"}`); got != "#3 skill-gap estimate ×1, last 2026-11-29 12:00 UTC: skill lacked the F3 layout" {
		t.Errorf("list of fixed issues = %q", got)
	}
	if got := call(t, log, 0, "list", `{"limit": 1}`); strings.Count(got, "\n") != 0 || !strings.HasPrefix(got, "#2 ") {
		t.Errorf("list with limit 1 = %q", got)
	}
	if got := call(t, log, 0, "list", `{"status": "ignored"}`); got != "No ignored issues." {
		t.Errorf("list of ignored issues = %q", got)
	}
	if result := callRaw(t, log, 0, "list", `{"status": "closed"}`); !result.IsError {
		t.Errorf("list accepted an unknown status: %q", result.Text())
	}

	// The default limit keeps a long log out of the context.
	for i := range 30 {
		record(t, log, Report{Kind: "tool-failure", Where: "w", Evidence: strings.Repeat("distinct ", i+1)})
	}
	if got := call(t, log, 0, "list", `{}`); strings.Count(got, "\n")+1 != Defaults().List.Default {
		t.Errorf("list returned %d lines by default, want %d", strings.Count(got, "\n")+1, Defaults().List.Default)
	}
}

func TestTheAgentCannotChangeAnIssuesStatus(t *testing.T) {
	log := openLog(t, nil)
	var _ contract.Builtin = log
	if log.Name() != "issues" || log.Description() == "" {
		t.Errorf("Name() = %q, Description() = %q", log.Name(), log.Description())
	}
	issue, _ := record(t, log, Report{Kind: "timeout", Evidence: "x"})

	effects := map[string]guard.Effect{"report_issue": guard.Read, "list": guard.Read}
	tools := log.Tools()
	if len(tools) != len(effects) {
		t.Fatalf("Tools() lists %d tools, want exactly report_issue and list", len(tools))
	}
	for _, tool := range tools {
		if tool.Effect != effects[tool.Name] {
			t.Errorf("tool %s has effect %q, want %q", tool.Name, tool.Effect, effects[tool.Name])
		}
		checkSchema(t, tool)
	}
	for _, attempt := range []string{"set_status", "fix", "ignore", "close", "SetStatus", "delete"} {
		result := callRaw(t, log, 1, attempt, `{"id": 1, "status": "fixed"}`)
		if !result.IsError || !strings.Contains(result.Text(), "no tool") {
			t.Errorf("%s = %q (error %v), want it refused as an unknown tool", attempt, result.Text(), result.IsError)
		}
	}
	// Extra arguments smuggled into a real tool change nothing either.
	callRaw(t, log, 1, "report_issue", `{"kind": "timeout", "summary": "x", "evidence": "x", "status": "ignored"}`)
	if stored, _ := log.Get(issue.ID); stored.Status != StatusOpen {
		t.Errorf("the issue's status is %q after the attempts, want open", stored.Status)
	}
}

func TestReportSchemaListsExactlyTheKinds(t *testing.T) {
	var schema struct {
		Properties struct {
			Kind struct {
				Enum        []string `json:"enum"`
				Description string   `json:"description"`
			} `json:"kind"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(reportSchema), &schema); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(schema.Properties.Kind.Enum, Kinds) {
		t.Errorf("the schema allows kinds %v, Kinds is %v", schema.Properties.Kind.Enum, Kinds)
	}
	for _, kind := range Kinds {
		if !strings.Contains(schema.Properties.Kind.Description, kind) {
			t.Errorf("the description of kind does not explain %q", kind)
		}
	}
}

// checkSchema verifies what every tool schema in this repo promises: an
// object that rejects unknown properties and describes each one it has.
func checkSchema(t *testing.T, tool contract.Tool) {
	t.Helper()
	var schema struct {
		Type                 string   `json:"type"`
		AdditionalProperties *bool    `json:"additionalProperties"`
		Required             []string `json:"required"`
		Properties           map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatalf("schema of %s is not JSON: %v", tool.Name, err)
	}
	if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Errorf("schema of %s must be an object with additionalProperties false", tool.Name)
	}
	for name, property := range schema.Properties {
		if property.Description == "" {
			t.Errorf("%s.%s has no description", tool.Name, name)
		}
	}
	for _, name := range schema.Required {
		if _, ok := schema.Properties[name]; !ok {
			t.Errorf("%s requires %q, which is not a property", tool.Name, name)
		}
	}
	if tool.Description == "" {
		t.Errorf("tool %s has no description", tool.Name)
	}
}

// Earlier versions had a kind for a site that refused access. Such issues
// stay in the log and read as tool failures, and the kind is no longer
// accepted.
func TestAnIssueOfARetiredKindReadsAsAToolFailure(t *testing.T) {
	log := openLog(t, nil)
	issue, _ := record(t, log, Report{Kind: "tool-failure", Where: "browser", Summary: "captcha on every page", At: noon})
	if _, err := log.db.Exec("UPDATE issues SET kind = 'site-blocked' WHERE id = ?", issue.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := log.Get(issue.ID); err != nil || got.Kind != "tool-failure" {
		t.Errorf("Get = %+v, %v; want kind tool-failure", got, err)
	}
	if listed, err := log.List(Filter{}); err != nil || len(listed) != 1 || listed[0].Kind != "tool-failure" {
		t.Errorf("List = %+v, %v", listed, err)
	}
	if _, _, err := log.Record(Report{Kind: "site-blocked", Summary: "x"}); err == nil {
		t.Error("the retired kind was accepted")
	}
}

// missing-ability was called missing-capability before. Such issues read
// with the kind's new name.
func TestAnIssueOfTheOldMissingKindReadsAsAMissingAbility(t *testing.T) {
	log := openLog(t, nil)
	issue, _ := record(t, log, Report{Kind: "missing-ability", Summary: "no tool reads DWG files", At: noon})
	if _, err := log.db.Exec("UPDATE issues SET kind = 'missing-capability' WHERE id = ?", issue.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := log.Get(issue.ID); err != nil || got.Kind != "missing-ability" {
		t.Errorf("Get = %+v, %v; want kind missing-ability", got, err)
	}
}
