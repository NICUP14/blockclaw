// Package guard decides whether an action the agent wants to take may happen.
//
// One rule holds for every task: an action that can change something or
// send something out is checked against the owner's own words. Plain reads
// go unchecked. Rules settle what they can for free; the rest goes to a
// separate classifier that sees only what the owner said and the proposed
// action. There are no approval buttons: when the classifier blocks, the
// task asks the owner in words (see the loop).
package guard

import "fmt"

// Effect is what a tool can do to the world. Every tool declares one in its
// manifest; a tool that declares none is treated as External.
type Effect string

const (
	// Read looks and changes nothing: search, page reading, file reads.
	Read Effect = "read"
	// Local changes only the workspace or a box instance: files,
	// shell commands, a memory note, installs in a box.
	Local Effect = "local"
	// External reaches the outside world: submitting a form, messaging
	// someone, spending money, deleting outside the box.
	External Effect = "external"
)

// ParseEffect checks a value read from a manifest or from rules.yaml.
func ParseEffect(value string) (Effect, error) {
	switch effect := Effect(value); effect {
	case Read, Local, External:
		return effect, nil
	}
	return "", fmt.Errorf("unknown effect %q: use read, local or external", value)
}

// Unvouched is the effect of a tool whose class nobody vouched for: one of
// an ability the agent installed, whose classes it declared or proposed
// itself. It never counts as only looking: at least Local. It counts as
// External when an ask, block or classify rule for external tools matches
// its full name (ability.tool), so those rules reach it: rules.yaml alone
// says which names are risky.
func (r *Rules) Unvouched(ability, tool string, declared Effect) Effect {
	if declared == External {
		return External
	}
	full := ability + "." + tool
	for i := range r.Rules {
		rule := &r.Rules[i]
		if rule.Effect.Has(External) && rule.Verdict != RuleAllow && rule.matchesTool(full) {
			return External
		}
	}
	return Local
}
