package issues

// Flows between the agent, which reports through its tools, and the owner,
// who reads and decides through the module's commands, with the module
// opened as the kernel opens it (hosttest).

import (
	"strings"
	"testing"

	"blockclaw/internal/base/internal/hosttest"
	"blockclaw/internal/contract"
)

// What the agent reports reaches the owner's /issues; the owner's fix
// takes it off the list, and the same problem met again by a later task
// brings it back, marked as a regression for the agent and in the export.
func TestAnIssueTheOwnerFixedComesBackWhenATaskMeetsItAgain(t *testing.T) {
	l := openModule(t)
	report := `{"kind": "tool-failure", "where": "reminders.add", "summary": "a time past midnight was refused",
		"evidence": "reminders.add: invalid time \"24:30\"", "suggested_fix": "accept times past midnight"}`

	if got := call(t, l, 4, "report_issue", report); got != "Filed as new issue #1 (a time past midnight was refused)." {
		t.Errorf("the first report = %q", got)
	}
	open, _ := command(t, l, "issues", contract.CommandRequest{})
	if !strings.Contains(open, "- #1 tool-failure at reminders.add (1×): a time past midnight was refused") {
		t.Errorf("/issues = %q", open)
	}

	if text, err := command(t, l, "issues.fix", contract.CommandRequest{Argument: "#1"}); err != nil || text != "Issue #1 is now fixed." {
		t.Errorf("issues fix #1 = %q, %v", text, err)
	}
	if open, _ := command(t, l, "issues", contract.CommandRequest{}); open != "No open issues." {
		t.Errorf("/issues after the fix = %q", open)
	}

	if got := call(t, l, 9, "report_issue", report); got != "Known issue #1 (a time past midnight was refused): this is its 2nd occurrence." {
		t.Errorf("the report after the fix = %q", got)
	}
	if open, _ := command(t, l, "issues", contract.CommandRequest{}); !strings.Contains(open, "- #1 tool-failure at reminders.add (2×)") {
		t.Errorf("/issues after it came back = %q", open)
	}
	if listed := call(t, l, 9, "list", `{}`); !strings.HasSuffix(listed, "a time past midnight was refused [regression]") {
		t.Errorf("the agent's list = %q", listed)
	}
	exported, err := command(t, l, "issues.export", contract.CommandRequest{Args: map[string]string{}})
	if err != nil || !strings.Contains(exported, "- Status: open (regression: it was fixed and happened again)") || !strings.Contains(exported, "- Tasks: 4, 9") {
		t.Errorf("issues export = %q, %v", exported, err)
	}
}

// An issue the owner ignored keeps counting what the agent reports, out of
// /issues and the agent's default list; asked for by name, it is there.
func TestAnIssueTheOwnerIgnoredKeepsCountingOutOfSight(t *testing.T) {
	l := openModule(t)
	report := `{"kind": "timeout", "where": "web", "summary": "the supplier's site is slow", "evidence": "timeout after 60s"}`
	call(t, l, 4, "report_issue", report)
	if text, err := command(t, l, "issues.ignore", contract.CommandRequest{Argument: "1"}); err != nil || text != "Issue #1 is now ignored." {
		t.Errorf("issues ignore 1 = %q, %v", text, err)
	}
	if got := call(t, l, 5, "report_issue", report); !strings.HasPrefix(got, "Known issue #1") {
		t.Errorf("the report after ignoring = %q", got)
	}
	if open, _ := command(t, l, "issues", contract.CommandRequest{}); open != "No open issues." {
		t.Errorf("/issues = %q, want the ignored issue left out", open)
	}
	if listed := call(t, l, 5, "list", `{}`); listed != "No open issues." {
		t.Errorf("the agent's default list = %q", listed)
	}
	if listed := call(t, l, 5, "list", `{"status": "ignored"}`); !strings.Contains(listed, "#1 timeout web ×2") {
		t.Errorf("the agent's list of ignored issues = %q", listed)
	}
	if text, err := command(t, l, "issues.reopen", contract.CommandRequest{Argument: "1"}); err != nil || text != "Issue #1 is now open." {
		t.Errorf("issues reopen 1 = %q, %v", text, err)
	}
	if open, _ := command(t, l, "issues", contract.CommandRequest{}); !strings.Contains(open, "#1 timeout at web (2×)") {
		t.Errorf("/issues after reopening = %q", open)
	}
}

// The owner's note on a result is stored with the request it was about,
// as the evidence a fix starts from, and handed on as their feedback.
func TestTheOwnersNoteIsStoredWithTheRequestItWasAbout(t *testing.T) {
	host := hosttest.New(t)
	opened, err := open(host)
	if err != nil {
		t.Fatal(err)
	}
	l := opened.(*Log)
	t.Cleanup(func() { l.Close() })
	task := contract.TaskInfo{ID: 12, Goal: "price the kitchen offer", Name: "'price the kitchen offer' (#12)"}
	answer, err := command(t, l, "issue", contract.CommandRequest{Argument: "the VAT is missing", Chat: "Kitchen", Task: task})
	if err != nil || answer != "Filed as issue #1, with 'price the kitchen offer' (#12) as evidence." {
		t.Errorf("/issue = %q, %v", answer, err)
	}
	if handed := host.HandedOn(); len(handed) != 1 || handed[0].Kind != contract.FeedbackNote || handed[0].Note != "the VAT is missing" || handed[0].Task.ID != 12 {
		t.Errorf("handed on %+v", handed)
	}
	issue, err := l.Get(1)
	if err != nil || issue.Kind != "user-flagged" || issue.Where != "task" || issue.Summary != "the VAT is missing" ||
		issue.Evidence != "the VAT is missing\nasked: price the kitchen offer" || len(issue.TaskIDs) != 1 || issue.TaskIDs[0] != 12 {
		t.Errorf("the filed issue = %+v, %v", issue, err)
	}
}
