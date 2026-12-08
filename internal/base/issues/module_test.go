package issues

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"blockclaw/internal/base/internal/hosttest"
	"blockclaw/internal/contract"
	"blockclaw/internal/settings"
)

func openModule(t *testing.T) *Log {
	t.Helper()
	opened, err := open(hosttest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	log := opened.(*Log)
	t.Cleanup(func() { log.Close() })
	return log
}

func command(t *testing.T, l *Log, name string, request contract.CommandRequest) (string, error) {
	t.Helper()
	for _, command := range l.Commands() {
		if command.Name == name {
			return command.Run(context.Background(), request)
		}
	}
	t.Fatalf("no command %s", name)
	return "", nil
}

func TestProblemsAndComplaintsBecomeIssues(t *testing.T) {
	l := openModule(t)
	if text, _ := command(t, l, "issues", contract.CommandRequest{}); text != "No open issues." {
		t.Errorf("/issues = %q", text)
	}
	l.Problem(contract.Problem{Kind: "tool-failure", Where: "cad", Summary: "export failed", Evidence: "exit 1"})

	task := contract.TaskInfo{ID: 7, Goal: "draw the plan"}
	if answer := l.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackDisliked, Task: task}); answer != "" {
		t.Errorf("a disliked result was answered with %q", answer)
	}
	text, _ := command(t, l, "issues", contract.CommandRequest{})
	if !strings.Contains(text, "tool-failure at cad (1×): export failed") || !strings.Contains(text, "user-flagged at task (1×): The owner disliked the result.") {
		t.Errorf("/issues = %q", text)
	}
	// A note another module hands on is a complaint too, answered by
	// nothing: that module answers the owner.
	if answer := l.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackNote, Task: task, Note: "the scale is off"}); answer != "" {
		t.Errorf("a note was answered with %q", answer)
	}
	// An Undo is no complaint, and feedback about no task files nothing.
	l.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackUndo, Task: task, Note: "Forgot 1 entry"})
	l.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackNote, Note: "x"})
	if open, _ := l.List(Filter{Status: StatusOpen}); len(open) != 3 {
		t.Errorf("%d issues are open, want 3: %+v", len(open), open)
	}
}

// The issue command files the owner's note against the task the kernel
// says it is about, counts the same complaint again on the same issue,
// and hands the note on to the other modules as the owner's feedback.
func TestTheIssueCommandFilesTheNoteAndHandsItOn(t *testing.T) {
	l := openModule(t)
	host := l.host.(*hosttest.Host)
	task := contract.TaskInfo{ID: 7, Goal: "draw the plan", Name: "'draw the plan' (#7)"}
	request := contract.CommandRequest{Argument: " the walls are wrong ", Chat: "Plans", Task: task}
	if text, err := command(t, l, "issue", request); err != nil || !strings.Contains(text, "Filed as issue #1, with 'draw the plan' (#7) as evidence") {
		t.Errorf("issue = %q, %v", text, err)
	}
	if text, _ := command(t, l, "issue", request); !strings.Contains(text, "now seen 2 times") {
		t.Errorf("issue again = %q", text)
	}
	want := contract.Feedback{Kind: contract.FeedbackNote, Task: task, Chat: "Plans", Note: "the walls are wrong"}
	if handed := host.HandedOn(); len(handed) != 2 || handed[0] != want {
		t.Errorf("handed on %+v, want %+v twice", handed, want)
	}

	// Without a note, or without a task, it says what to do and files
	// nothing.
	if text, _ := command(t, l, "issue", contract.CommandRequest{Task: task}); !strings.Contains(text, "Say what was wrong") {
		t.Errorf("issue without a note = %q", text)
	}
	if text, _ := command(t, l, "issue", contract.CommandRequest{Argument: "wrong"}); !strings.Contains(text, "no task") {
		t.Errorf("issue without a task = %q", text)
	}
	if open, _ := l.List(Filter{Status: StatusOpen}); len(open) != 1 || len(host.HandedOn()) != 2 {
		t.Errorf("open = %+v, handed on %d, want one issue and nothing more handed on", open, len(host.HandedOn()))
	}
}

func TestTheOwnerSetsAnIssuesStatusFromTheHost(t *testing.T) {
	l := openModule(t)
	l.Problem(contract.Problem{Kind: "tool-failure", Where: "cad", Summary: "export failed", Evidence: "exit 1"})
	// In order: each command changes the status the next one starts from.
	for _, step := range []struct{ name, status string }{
		{"issues.fix", "fixed"}, {"issues.ignore", "ignored"}, {"issues.reopen", "open"},
	} {
		if text, err := command(t, l, step.name, contract.CommandRequest{Argument: "1"}); err != nil || text != "Issue #1 is now "+step.status+"." {
			t.Errorf("%s = %q, %v", step.name, text, err)
		}
	}
	if _, err := command(t, l, "issues.fix", contract.CommandRequest{Argument: "one"}); err == nil {
		t.Error("a bad id was accepted")
	}
	exported, err := command(t, l, "issues.export", contract.CommandRequest{Args: map[string]string{}})
	if err != nil || !strings.Contains(exported, "export failed") {
		t.Errorf("issues.export = %q, %v", exported, err)
	}
	for _, c := range l.Commands() {
		if strings.HasPrefix(c.Name, "issues.") && c.Chat {
			t.Errorf("%s is reachable from chat", c.Name)
		}
		if !slices.Contains(Module.Commands, c.Name) {
			t.Errorf("%s is not declared in Module.Commands", c.Name)
		}
	}
}

func TestClawsNoticesArePostedInTheIssuesChat(t *testing.T) {
	l := openModule(t)
	host := l.host.(*hosttest.Host)
	if err := l.Notice(context.Background(), "**web** works again."); err != nil {
		t.Fatal(err)
	}
	posts := host.Posts()
	if len(posts) != 1 || posts[0].Chat != "Issues" || posts[0].Text != "**web** works again." || !posts[0].NeedsYou {
		t.Errorf("posts = %+v, want the notice in the Issues chat, as something the owner should hear", posts)
	}
}

func TestTheSettingsFileChangesTheLimitsWithoutARestart(t *testing.T) {
	host := hosttest.New(t)
	opened, err := open(host)
	if err != nil {
		t.Fatal(err)
	}
	l := opened.(*Log)
	t.Cleanup(func() { l.Close() })
	summary := func(where string) string {
		t.Helper()
		l.Problem(contract.Problem{Kind: "tool-failure", Where: where, Summary: "failed at " + where})
		issues, err := l.List(Filter{Status: StatusOpen})
		if err != nil {
			t.Fatal(err)
		}
		for _, issue := range issues {
			if issue.Where == where {
				return issue.Summary
			}
		}
		t.Fatalf("no issue at %s", where)
		return ""
	}
	if got := summary("one"); got != "failed at one" {
		t.Fatalf("summary = %q", got)
	}

	host.WriteSettings(t, "stored:\n  summary_chars: 6\n")
	if got := summary("two"); got != "faile…" {
		t.Errorf("summary = %q after stored.summary_chars: 6", got)
	}

	host.WriteSettings(t, "stored:\n  summary_chars: none\n")
	if got := summary("three"); got != "faile…" {
		t.Errorf("a bad file replaced the last good settings: summary %q", got)
	}
	if health := strings.Join(l.Health(context.Background()), "\n"); !strings.Contains(health, `stored.summary_chars: "none" is not a whole number`) {
		t.Errorf("health = %q", health)
	}
}

func TestTheShippedSettingsAreTheDefaults(t *testing.T) {
	data, err := os.ReadFile("../../../etc/issues/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Same(data, Defaults()); err != nil {
		t.Error(err)
	}
}
