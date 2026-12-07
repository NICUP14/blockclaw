package issues

import (
	"fmt"
	"io"
	"strings"
)

// timeLayout is how issue times are shown, always in UTC.
const timeLayout = "2006-01-02 15:04 UTC"

// ExportMarkdown writes the issues a filter selects as a markdown document
// for a person or a coding agent to work from: one section per issue with
// every field, the most recently seen first.
func (l *Log) ExportMarkdown(w io.Writer, f Filter) error {
	issues, err := l.List(f)
	if err != nil {
		return err
	}
	var doc strings.Builder
	doc.WriteString("# Issues\n\n")
	if len(issues) == 0 {
		doc.WriteString("No issues.\n")
	} else {
		fmt.Fprintf(&doc, "%s, most recently seen first.\n", plural(len(issues), "issue"))
	}
	for _, issue := range issues {
		writeIssue(&doc, issue)
	}
	_, err = io.WriteString(w, doc.String())
	return err
}

func writeIssue(doc *strings.Builder, issue Issue) {
	fmt.Fprintf(doc, "\n## #%d %s\n\n", issue.ID, issue.Summary)
	fmt.Fprintf(doc, "- Kind: %s\n", issue.Kind)
	fmt.Fprintf(doc, "- Where: %s\n", orDash(issue.Where))
	fmt.Fprintf(doc, "- Status: %s\n", statusLabel(issue))
	fmt.Fprintf(doc, "- Count: %d\n", issue.Count)
	fmt.Fprintf(doc, "- First seen: %s\n", issue.FirstSeen.Format(timeLayout))
	fmt.Fprintf(doc, "- Last seen: %s\n", issue.LastSeen.Format(timeLayout))
	fmt.Fprintf(doc, "- Tasks: %s\n", orDash(joinIDs(issue.TaskIDs)))
	if issue.Evidence != "" {
		fence := fenceFor(issue.Evidence)
		fmt.Fprintf(doc, "\nEvidence (latest occurrence):\n\n%s\n%s\n%s\n", fence, issue.Evidence, fence)
	}
	if issue.SuggestedFix != "" {
		fmt.Fprintf(doc, "\nSuggested fix:\n\n%s\n", issue.SuggestedFix)
	}
}

// statusLabel is the status, with a note when the issue came back after
// being fixed.
func statusLabel(issue Issue) string {
	if issue.Regression {
		return issue.Status + " (regression: it was fixed and happened again)"
	}
	return issue.Status
}

// fenceFor returns a code fence longer than any run of backticks in the
// text, so that evidence quoting markdown cannot close its own block.
func fenceFor(text string) string {
	longest, run := 0, 0
	for _, r := range text {
		if r != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	return strings.Repeat("`", max(3, longest+1))
}

func joinIDs(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprint(id)
	}
	return strings.Join(parts, ", ")
}

func orDash(text string) string {
	if text == "" {
		return "-"
	}
	return text
}

func plural(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", count, noun)
}
