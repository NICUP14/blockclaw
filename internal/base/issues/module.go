package issues

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"blockclaw/internal/contract"
	"blockclaw/internal/settings"
	"blockclaw/internal/textutil"
)

// Name is the module's name in the catalog and in config.yaml.
const Name = "issues"

// Module plugs the issue log into the kernel. Besides the agent's tools it
// collects the problems the system notices (contract.ProblemSink) and the
// owner's complaints about results: a result they disliked
// (contract.FeedbackListener), and the issue command in chat, whose note
// it hands on to the other modules as the owner's feedback. It posts what
// Claw tells the owner about itself in a chat of its own
// (contract.NoticeSink), and answers its commands in chat and as `claw
// issues …` on the host (contract.Commander).
var Module = contract.Module{Name: Name, Open: open,
	Commands: []string{"issue", "issues", "issues.export", "issues.fix", "issues.ignore", "issues.reopen"}, Guide: guide}

// Chat is the named chat the module posts Claw's notices in.
const Chat = "Issues"

// open opens the log in the module's folder, scrubbing secrets from
// everything it stores.
func open(host contract.Host) (contract.Builtin, error) {
	log, err := Open(filepath.Join(host.Dir(), "issues.db"), host.Redact)
	if err != nil {
		return nil, err
	}
	log.host = host
	log.config = settings.Open(filepath.Join(host.EtcDir(), settings.FileName), Defaults(), host.Logger())
	return log, nil
}

// Problem implements contract.ProblemSink.
func (l *Log) Problem(problem contract.Problem) {
	_, _, err := l.Record(Report{
		Kind: problem.Kind, Where: problem.Where, Summary: problem.Summary, Evidence: problem.Evidence, TaskID: problem.TaskID,
	})
	if err != nil && l.host != nil {
		l.host.Logger().Error("could not file an issue", "error", err)
	}
}

// Notice implements contract.NoticeSink: Claw's notices about itself,
// such as an ability that keeps failing or works again, are posted in the
// Issues chat, where the owner looks for what is wrong.
func (l *Log) Notice(ctx context.Context, text string) error {
	if l.host == nil {
		return errors.New("the issue log is not open")
	}
	return l.host.Post(ctx, contract.Message{Chat: Chat, Text: text, NeedsYou: true})
}

// Feedback implements contract.FeedbackListener: a complaint about a task,
// a result the owner disliked or a note another module hands on, is filed
// as a user-flagged issue with the task as evidence. An Undo is no
// complaint.
func (l *Log) Feedback(_ context.Context, feedback contract.Feedback) string {
	note := feedback.Note
	switch {
	case feedback.Task.ID == 0:
		return ""
	case feedback.Kind == contract.FeedbackDisliked:
		note = "The owner disliked the result."
	case feedback.Kind != contract.FeedbackNote || strings.TrimSpace(note) == "":
		return ""
	}
	if _, err := l.flag(feedback.Task, note); err != nil {
		if l.host != nil {
			l.host.Logger().Error("could not file a flagged issue", "task", feedback.Task.ID, "error", err)
		}
		return "The issue could not be filed: " + err.Error()
	}
	return ""
}

// issueCommand answers the issue command in chat: the owner's note on what
// was wrong with a result, about the task it is about (the one whose
// message they replied to, else the chat's latest). It is filed with the
// task as evidence, and handed on to the other modules as the owner's
// feedback, such as for a memory to learn from.
func (l *Log) issueCommand(ctx context.Context, request contract.CommandRequest) (string, error) {
	note := strings.TrimSpace(request.Argument)
	if note == "" {
		return "Say what was wrong: reply to a result with this command and a note after it.", nil
	}
	if request.Task.ID == 0 {
		return "There is no task in this chat to attach the issue to.", nil
	}
	issue, err := l.flag(request.Task, note)
	if err != nil {
		if l.host != nil {
			l.host.Logger().Error("could not file a flagged issue", "task", request.Task.ID, "error", err)
		}
		return "", fmt.Errorf("the issue could not be filed: %w", err)
	}
	answer := fmt.Sprintf("Filed as issue #%d, with %s as evidence.", issue.ID, textutil.Or(request.Task.Name, fmt.Sprintf("#%d", request.Task.ID)))
	if issue.Count > 1 {
		answer = fmt.Sprintf("Noted on issue #%d, now seen %d times.", issue.ID, issue.Count)
	}
	if l.host != nil {
		lines := l.host.Feedback(ctx, contract.Feedback{Kind: contract.FeedbackNote, Task: request.Task, Chat: request.Chat, Note: note})
		answer = strings.Join(append([]string{answer}, lines...), "\n")
	}
	return answer, nil
}

// flag files a complaint. The evidence holds only what does not change,
// the complaint and the request, so that the same complaint about the same
// kind of request is recognised as one issue whenever it is made. The task
// itself is attached by id.
func (l *Log) flag(task contract.TaskInfo, note string) (Issue, error) {
	limits := l.limits()
	issue, _, err := l.Record(Report{
		Kind:     "user-flagged",
		Where:    "task",
		Summary:  textutil.FirstLine(note, limits.Stored.SummaryChars),
		Evidence: fmt.Sprintf("%s\nasked: %s", textutil.FirstLine(note, limits.Complaint.NoteChars), textutil.FirstLine(task.Goal, limits.Complaint.GoalChars)),
		TaskID:   task.ID,
	})
	return issue, err
}

// Commands implements contract.Commander. On the host they are written
// `claw issues`, `claw issues export [--status open|fixed|ignored]`
// and `claw issues fix|ignore|reopen <id>`.
func (l *Log) Commands() []contract.Command {
	return []contract.Command{
		{Name: "issue", Chat: true, Help: "report what was wrong with a result: reply to it with this command and a note", Run: l.issueCommand},
		{Name: "issues", Chat: true, Help: "the open issues", Run: l.openIssues},
		{Name: "issues.export", Help: "write the issues as markdown; --status open, fixed or ignored filters them (default: open and fixed)", Run: l.export},
		{Name: "issues.fix", Help: "mark an issue fixed: its number", Run: l.setStatus(StatusFixed)},
		{Name: "issues.ignore", Help: "mark an issue ignored: its number", Run: l.setStatus(StatusIgnored)},
		{Name: "issues.reopen", Help: "open an issue again: its number", Run: l.setStatus(StatusOpen)},
	}
}

// openIssues lists what is open.
func (l *Log) openIssues(context.Context, contract.CommandRequest) (string, error) {
	limits := l.limits().Chat
	open, err := l.List(Filter{Status: StatusOpen, Limit: limits.Shown})
	if err != nil {
		return "", err
	}
	if len(open) == 0 {
		return "No open issues.", nil
	}
	var text strings.Builder
	text.WriteString("**Open issues**\n")
	for _, issue := range open {
		fmt.Fprintf(&text, "- #%d %s at %s (%d×): %s\n", issue.ID, issue.Kind, textutil.Or(issue.Where, "?"), issue.Count, textutil.FirstLine(issue.Summary, limits.SummaryChars))
	}
	text.WriteString("`claw issues export` on the host writes them all as markdown.")
	return text.String(), nil
}

func (l *Log) export(_ context.Context, request contract.CommandRequest) (string, error) {
	var out bytes.Buffer
	if err := l.ExportMarkdown(&out, Filter{Status: request.Args["status"]}); err != nil {
		return "", err
	}
	return out.String(), nil
}

// setStatus is a command that gives the issue its argument numbers a
// status.
func (l *Log) setStatus(status string) func(context.Context, contract.CommandRequest) (string, error) {
	return func(_ context.Context, request contract.CommandRequest) (string, error) {
		given := strings.TrimPrefix(strings.TrimSpace(request.Argument), "#")
		number, err := strconv.ParseInt(given, 10, 64)
		if err != nil {
			return "", fmt.Errorf("give the issue's number, such as 12; %q is not one", request.Argument)
		}
		if err := l.SetStatus(number, status); err != nil {
			return "", err
		}
		return fmt.Sprintf("Issue #%d is now %s.", number, status), nil
	}
}
