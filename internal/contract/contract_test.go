package contract

import (
	"strings"
	"testing"

	"blockclaw/internal/guard"
)

func TestABlockTheOwnerCannotLiftSaysTheyWillNotBeAsked(t *testing.T) {
	fixed := Refused("reminders.delete({})", guard.Verdict{By: "rule", Reason: "deleting is never allowed"})
	if fixed.Blocked != nil || !fixed.IsError {
		t.Fatalf("a rule's block is marked for the owner: %+v", fixed)
	}
	if text := fixed.Text(); !strings.Contains(text, "deleting is never allowed") || !strings.HasSuffix(text, ". The owner is not asked about this block.") {
		t.Errorf("text = %q", text)
	}

	askable := Refused("reminders.add({})", guard.Verdict{By: "classifier", Reason: "not asked for", Decider: guard.DeciderClassifier})
	if askable.Blocked == nil || askable.Blocked.Action != "reminders.add({})" || askable.Blocked.Reason != "not asked for" {
		t.Fatalf("an askable block is not marked: %+v", askable.Blocked)
	}
	if askable.Text() != "Blocked: reminders.add({}) was not allowed. not asked for" {
		t.Errorf("an askable block says more than what happened: %q", askable.Text())
	}
}
