package secrets

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
)

// TargetKind says what sort of place a secret may go to.
type TargetKind string

const (
	// TargetGateway is the model gateway: Claw hands it the secret when
	// it starts, and Claw itself uses it to reach its models.
	TargetGateway TargetKind = "gateway"
	// TargetChannel is a chat channel's own token, by the channel's name in
	// config.yaml: Claw uses it to connect.
	TargetChannel TargetKind = "channel"
	// TargetStart is a protected ability's start, by the ability's
	// name: the secret goes into its environment or headers.
	TargetStart TargetKind = "start"
	// TargetOwner is the owner's chat: a message to the owner may carry the
	// secret, such as a link the owner opens.
	TargetOwner TargetKind = "owner"
	// TargetTool is a tool call's arguments: the tool, by name or pattern.
	// The target may add, in the owner's words, where the tool must be
	// acting (at:); the classifier judges that, never Claw.
	TargetTool TargetKind = "tool"
)

// Target is one place a secret may go. A secret has one or more; it is
// filled in nowhere else.
//
// Written out, a target is one of:
//
//	gateway
//	owner
//	channel:<name>
//	start:<ability>
//	tool:<ability.tool or pattern>
//	tool:<ability.tool or pattern> at:<place>
//
// Claw checks the kind and the name itself: it knows them without
// asking anyone. The place after at: is free text the owner writes, such
// as at:bank.example. Claw never matches it against anything: it is
// stored, listed, and shown to the classifier, which allows a use only
// when the tool's recent calls show it acting at that place.
type Target struct {
	Kind TargetKind
	// Name is the channel, the ability, or the tool pattern.
	Name string
	// At is the place a tool target names, in the owner's words; empty
	// means it names none.
	At string
}

// maxAt bounds the place a tool target names.
const maxAt = 200

// plainName is the shape of a channel or ability name.
var plainName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

// ParseTarget reads a target as written above.
func ParseTarget(text string) (Target, error) {
	text = strings.TrimSpace(text)
	kind, rest, _ := strings.Cut(text, ":")
	switch TargetKind(kind) {
	case TargetGateway, TargetOwner:
		if rest != "" || strings.Contains(text, ":") {
			return Target{}, fmt.Errorf("target %q takes nothing after it", kind)
		}
		return Target{Kind: TargetKind(kind)}, nil
	case TargetChannel, TargetStart:
		if !plainName.MatchString(rest) {
			return Target{}, fmt.Errorf("target %q needs a name after %s:, such as %s:example", text, kind, kind)
		}
		return Target{Kind: TargetKind(kind), Name: rest}, nil
	case TargetTool:
		tool, after, _ := strings.Cut(strings.TrimSpace(rest), " ")
		if _, err := path.Match(tool, ""); err != nil || !strings.Contains(tool, ".") {
			return Target{}, fmt.Errorf("target %q: %q is not a tool name or pattern written as ability.tool", text, tool)
		}
		target := Target{Kind: TargetTool, Name: tool}
		if after = strings.TrimSpace(after); after != "" {
			at, ok := strings.CutPrefix(after, "at:")
			at = strings.TrimSpace(at)
			if !ok || at == "" || len(at) > maxAt || strings.ContainsAny(at, "\r\n") {
				return Target{}, fmt.Errorf("target %q: after the tool comes at:<place>, one short line such as at:example.com", text)
			}
			target.At = at
		}
		return target, nil
	}
	return Target{}, fmt.Errorf("unknown target %q: use gateway, owner, channel:<name>, start:<ability> or tool:<ability.tool> [at:<place>]", text)
}

// String writes the target as ParseTarget reads it.
func (t Target) String() string {
	switch t.Kind {
	case TargetGateway, TargetOwner:
		return string(t.Kind)
	case TargetTool:
		if t.At != "" {
			return "tool:" + t.Name + " at:" + t.At
		}
		return "tool:" + t.Name
	}
	return string(t.Kind) + ":" + t.Name
}

// MarshalText stores a target in its written form.
func (t Target) MarshalText() ([]byte, error) { return []byte(t.String()), nil }

// UnmarshalText reads a stored target.
func (t *Target) UnmarshalText(text []byte) error {
	parsed, err := ParseTarget(string(text))
	if err != nil {
		return err
	}
	*t = parsed
	return nil
}

// Destination is where a secret is about to be filled in: one concrete
// place, as opposed to a target, which may be a pattern.
type Destination struct {
	Kind TargetKind
	// Name is the channel, the ability, or the full tool name.
	Name string
}

// String writes the destination the way targets are written, so the two
// can be compared by eye.
func (d Destination) String() string {
	switch d.Kind {
	case TargetGateway, TargetOwner:
		return string(d.Kind)
	}
	return string(d.Kind) + ":" + d.Name
}

// Allows reports whether the target covers the destination: the same
// kind, and the same name or a tool that fits the pattern. A target's
// place (At) is not looked at here; the classifier judges it.
func (t Target) Allows(d Destination) bool {
	if t.Kind != d.Kind {
		return false
	}
	switch t.Kind {
	case TargetGateway, TargetOwner:
		return true
	case TargetChannel, TargetStart:
		return t.Name == d.Name
	case TargetTool:
		matched, _ := path.Match(t.Name, d.Name)
		return matched
	}
	return false
}

// ParseTargets reads several targets; it needs at least one.
func ParseTargets(texts []string) ([]Target, error) {
	if len(texts) == 0 {
		return nil, errors.New("give at least one target: where the secret may go")
	}
	var targets []Target
	for _, text := range texts {
		target, err := ParseTarget(text)
		if err != nil {
			return nil, err
		}
		targets = addTarget(targets, target)
	}
	return targets, nil
}

// addTarget appends a target unless it is already there.
func addTarget(targets []Target, target Target) []Target {
	for _, existing := range targets {
		if existing == target {
			return targets
		}
	}
	return append(targets, target)
}
