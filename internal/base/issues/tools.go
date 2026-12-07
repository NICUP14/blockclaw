package issues

import (
	"blockclaw/internal/contract"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"blockclaw/internal/base/internal/toolcall"
	"blockclaw/internal/guard"
)

// The enum of kind must list exactly Kinds; a test holds the two together.
const reportSchema = `{
	"type": "object",
	"properties": {
		"kind": {
			"type": "string",
			"enum": ["tool-failure", "timeout", "missing-ability", "skill-gap", "false-block", "cost-spike", "user-flagged"],
			"description": "What kind of problem: tool-failure (a tool errored or returned garbage, or a site refused access), timeout, missing-ability (no tool for what was needed), skill-gap (a skill was missing, wrong or misleading), false-block (the guard blocked something the owner asked for), cost-spike (a step cost far more than it should), user-flagged (the owner was unhappy with a result)."
		},
		"summary": {
			"type": "string",
			"description": "One line saying what went wrong."
		},
		"where": {
			"type": "string",
			"description": "The ability, tool, skill or site involved, for example \"memory\" or \"reminders.add\"."
		},
		"evidence": {
			"type": "string",
			"description": "The exact error text or output that shows the problem."
		},
		"suggested_fix": {
			"type": "string",
			"description": "What would prevent this next time, in plain text: a missing tool, a skill to correct, a setting to change."
		}
	},
	"required": ["kind", "summary"],
	"additionalProperties": false
}`

const listSchema = `{
	"type": "object",
	"properties": {
		"status": {
			"type": "string",
			"enum": ["open", "fixed", "ignored"],
			"description": "Which issues to list. Default open."
		},
		"limit": {
			"type": "integer",
			"minimum": 1,
			"description": "Maximum number of issues to return; without it, a default number, and never more than a set most."
		},
		"since_hours": {
			"type": "number",
			"minimum": 0,
			"description": "Only issues seen in this many past hours, new or again, for example 24 for a daily digest."
		}
	},
	"additionalProperties": false
}`

// Name implements contract.Builtin.
func (l *Log) Name() string { return Name }

// Description implements contract.Builtin.
func (l *Log) Description() string {
	return "Issue log: report friction with the stack itself (a failing or missing tool, a misleading skill, a wrong block) so the owner can fix it, and list known issues."
}

// Tools implements contract.Builtin. There is no tool that changes an issue's
// status: closing and ignoring issues is the owner's decision.
func (l *Log) Tools() []contract.Tool {
	return []contract.Tool{
		{
			Name:        "report_issue",
			Description: "Report a problem with the tools, skills or policy you work with. The same problem reported again raises the count of the known issue instead of opening a new one. You cannot fix the stack yourself.",
			Schema:      json.RawMessage(reportSchema),
			// Read-class: it changes nothing but Claw's own issue log
			// and posts nothing, so a task limited to reading, a job's
			// run among them, can report what got in its way.
			Effect: guard.Read,
		},
		{
			Name:        "list",
			Description: "List known issues, most recently seen first, one per line: id, kind, where, how many times, last seen (UTC), summary.",
			Schema:      json.RawMessage(listSchema),
			Effect:      guard.Read,
		},
	}
}

// Call implements contract.Builtin.
func (l *Log) Call(ctx context.Context, tool string, args json.RawMessage) (contract.Result, error) {
	switch tool {
	case "report_issue":
		return toolcall.Result(l.toolReport(ctx, args))
	case "list":
		return toolcall.Result(l.toolList(args))
	}
	return contract.ErrorResult(fmt.Sprintf("issues has no tool %q: its tools are report_issue and list", tool)), nil
}

func (l *Log) toolReport(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		Kind         string `json:"kind"`
		Summary      string `json:"summary"`
		Where        string `json:"where"`
		Evidence     string `json:"evidence"`
		SuggestedFix string `json:"suggested_fix"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return "", err
	}
	if !slices.Contains(Kinds, args.Kind) {
		return "", toolcall.Problemf("unknown kind %q: use one of %s", args.Kind, strings.Join(Kinds, ", "))
	}
	if strings.TrimSpace(args.Summary) == "" {
		return "", toolcall.Problemf("summary is empty: say in one line what went wrong")
	}
	issue, isNew, err := l.Record(Report{
		Kind: args.Kind, Where: args.Where, Summary: args.Summary, Evidence: args.Evidence, SuggestedFix: args.SuggestedFix,
		TaskID: guard.OriginFrom(ctx).TaskID,
	})
	if err != nil {
		return "", err
	}
	if isNew {
		return fmt.Sprintf("Filed as new issue #%d (%s).", issue.ID, issue.Summary), nil
	}
	return fmt.Sprintf("Known issue #%d (%s): this is its %s occurrence.", issue.ID, issue.Summary, ordinal(issue.Count)), nil
}

func (l *Log) toolList(raw json.RawMessage) (string, error) {
	var args struct {
		Status     string   `json:"status"`
		Limit      int      `json:"limit"`
		SinceHours *float64 `json:"since_hours"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return "", err
	}
	switch args.Status {
	case "":
		// Not the Filter default of "open and fixed": the agent asks what
		// is wrong now.
		args.Status = StatusOpen
	case StatusOpen, StatusFixed, StatusIgnored:
	default:
		return "", toolcall.Problemf("unknown status %q: use open, fixed or ignored", args.Status)
	}
	limits := l.limits().List
	switch {
	case args.Limit <= 0:
		args.Limit = limits.Default
	case args.Limit > limits.Most:
		args.Limit = limits.Most
	}

	filter := Filter{Status: args.Status, Limit: args.Limit}
	if args.SinceHours != nil {
		filter.Since = time.Now().Add(-time.Duration(*args.SinceHours * float64(time.Hour)))
	}
	issues, err := l.List(filter)
	if err != nil {
		return "", err
	}
	if len(issues) == 0 {
		return fmt.Sprintf("No %s issues.", args.Status), nil
	}
	var out strings.Builder
	for _, issue := range issues {
		out.WriteString(listLine(issue) + "\n")
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

// listLine renders one issue for the list tool:
// "#12 timeout viewer ×14, last 2026-11-29 09:12: page load timed out".
func listLine(issue Issue) string {
	line := fmt.Sprintf("#%d %s %s ×%d, last %s: %s",
		issue.ID, issue.Kind, orDash(issue.Where), issue.Count, shortTime(issue.LastSeen), issue.Summary)
	if issue.Regression {
		line += " [regression]"
	}
	return line
}

// ordinal renders 2 as "2nd", 11 as "11th", 23 as "23rd".
func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("%d%s", n, suffix)
}

// shortTime renders a time for the one-line listing, in UTC as the export
// does, and says so.
func shortTime(t time.Time) string { return t.UTC().Format(timeLayout) }
