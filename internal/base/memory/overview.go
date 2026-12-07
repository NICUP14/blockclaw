package memory

import (
	"blockclaw/internal/base/internal/toolcall"
	"fmt"
	"strings"
	"time"
)

// overview is the answer to /memory. It shows the profile, the topics with
// what each covers, how many entries the tidy archived, and the newest
// entries with their sources, so the owner can see what was learned
// without asking.
func (m *Memory) overview(now time.Time) string {
	limits := m.limits().Overview
	m.mu.Lock()
	defer m.mu.Unlock()
	root, err := m.openDir()
	if err != nil {
		return "Memory could not be read: " + err.Error()
	}
	topics, err := m.allTopicsIn(root)
	if err != nil {
		root.Close()
		return "Memory could not be read: " + err.Error()
	}
	archives, err := m.allArchivesIn(root)
	root.Close()
	if err != nil {
		return "Memory could not be read: " + err.Error()
	}

	var text strings.Builder
	total, archived := 0, 0
	for _, t := range topics {
		total += t.count()
	}
	for _, t := range archives {
		archived += t.count()
	}
	if total+archived == 0 {
		return "Nothing is remembered yet."
	}
	fmt.Fprintf(&text, "**Memory**\n%s in %s\n", toolcall.Plural(total, "entry"), toolcall.Plural(len(topics), "topic"))
	if archived > 0 {
		fmt.Fprintf(&text, "%s archived as stale by the tidy, kept but no longer shown to tasks; say so if one is still needed.\n", toolcall.Plural(archived, "entry"))
	}

	for _, t := range topics {
		if t.name == ProfileTopic && t.count() > 0 {
			text.WriteString("\n**Profile**\n")
			body, _ := t.body("", 0)
			text.WriteString(body + "\n")
		}
	}
	text.WriteString("\n**Topics**\n")
	for i, t := range topics {
		if i == limits.Topics {
			fmt.Fprintf(&text, "and %d more.\n", len(topics)-limits.Topics)
			break
		}
		line := fmt.Sprintf("- %s (%s, %d)", t.displayTitle(), t.name, t.count())
		if description := t.displayDescription(); description != "" {
			line += ": " + description
		}
		text.WriteString(line + "\n")
	}
	recent, err := m.stampedSince(now.AddDate(0, 0, -limits.RecentDays))
	if err == nil && len(recent) > 0 {
		text.WriteString("\n**Learned lately**\n")
		for i, line := range recent {
			if i == limits.Recent {
				fmt.Fprintf(&text, "and %d more.\n", len(recent)-limits.Recent)
				break
			}
			fmt.Fprintf(&text, "- [%s] %s\n", place(line.topic, line.section), describeForOwner(line.fact))
		}
	}
	text.WriteString("\nSay \"forget …\" to remove an entry.")
	return text.String()
}
