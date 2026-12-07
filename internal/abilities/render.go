package abilities

import (
	"fmt"
	"strings"
)

// A tool is written for a model in one form, and only here:
//
//	reminders.add: Set a reminder for a given time
//	  args: {"properties":{"text":{"type":"string"}},…}

// Detail writes the tool with its whole description and argument schema.
func (h Hit) Detail() string {
	return fmt.Sprintf("%s: %s\n  args: %s", h.FullName(), strings.TrimSpace(h.Description), CompactSchema(h.Schema))
}

// DescribeTools writes tools in their detailed form, one after another.
func DescribeTools(tools []Hit) string {
	var b strings.Builder
	for _, tool := range tools {
		b.WriteString("- " + tool.Detail() + "\n")
	}
	return b.String()
}
