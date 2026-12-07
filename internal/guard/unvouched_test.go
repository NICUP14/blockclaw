package guard

import "testing"

func TestAToolNobodyVouchedForNeverOnlyLooks(t *testing.T) {
	rules := mustRules(t, testPolicy+`  - name: page-scripts
    tool: "*.*evaluate*"
    verdict: classify
`)
	for _, c := range []struct {
		ability, tool string
		declared      Effect
		want          Effect
	}{
		{"joinery", "read_file", Read, Local},
		{"joinery", "save_note", Local, Local},
		{"joinery", "send_report", Read, External},   // a word that sends
		{"joinery", "pay_invoice", Local, External},  // a word that pays
		{"joinery", "Post_Update", Read, External},   // in any case
		{"pages", "evaluate_script", Read, External}, // a classify rule for external tools
		{"joinery", "anything", External, External},
		{"shell-tools", "list", Read, Local}, // a rule for local tools does not count
	} {
		if got := rules.Unvouched(c.ability, c.tool, c.declared); got != c.want {
			t.Errorf("Unvouched(%s.%s, %s) = %s, want %s", c.ability, c.tool, c.declared, got, c.want)
		}
	}
}
