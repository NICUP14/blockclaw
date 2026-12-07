package guard

import "testing"

// A tool nobody vouched for never counts as only looking, and counts as
// external when a rule for external tools that asks, blocks or classifies
// names it. Its name alone counts for nothing: rules.yaml says which names
// are risky.
func TestAToolNobodyVouchedForNeverOnlyLooks(t *testing.T) {
	rules := mustRules(t, testPolicy+`  - name: page-scripts
    tool: "*.*evaluate*"
    verdict: classify
  - name: risky-by-name
    tool: ["*.*post*", "*.*pay*"]
    verdict: classify
`)
	for _, c := range []struct {
		ability, tool string
		declared      Effect
		want          Effect
	}{
		{"joinery", "read_file", Read, Local},
		{"joinery", "save_note", Local, Local},
		{"joinery", "send_report", Read, Local},      // no rule names it
		{"joinery", "pay_invoice", Local, External},  // a classify rule for external tools
		{"joinery", "Post_Update", Read, External},   // in any case
		{"pages", "evaluate_script", Read, External}, // a classify rule for external tools
		{"drive", "delete_file", Read, External},     // a block rule
		{"mail", "send", Read, External},             // a classify rule beside allow rules
		{"browser", "submit", Read, Local},           // an allow rule does not count
		{"joinery", "anything", External, External},
		{"shell-tools", "list", Read, Local}, // a rule for local tools does not count
	} {
		if got := rules.Unvouched(c.ability, c.tool, c.declared); got != c.want {
			t.Errorf("Unvouched(%s.%s, %s) = %s, want %s", c.ability, c.tool, c.declared, got, c.want)
		}
	}
}
