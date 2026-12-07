package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// placeholder matches ${secret:name}, ${secret:name.user} and
// ${secret:name.password}. What is inside is checked by Check, so that a
// mistyped name is refused with a reason rather than ignored.
var placeholder = regexp.MustCompile(`\$\{secret:([^}]*)\}`)

// Ref is what one placeholder stands for: a secret, and for a login the
// part of it.
type Ref struct {
	Name string
	// Part is PartUser or PartPassword for a login, empty otherwise.
	Part string
}

// String writes the ref as it appears inside a placeholder.
func (r Ref) String() string {
	if r.Part == "" {
		return r.Name
	}
	return r.Name + "." + r.Part
}

func parseRef(inside string) Ref {
	name, part, _ := strings.Cut(inside, ".")
	return Ref{Name: name, Part: part}
}

// HasPlaceholder reports whether text refers to a secret.
func HasPlaceholder(text string) bool { return placeholder.MatchString(text) }

// Placeholders lists the secret names text refers to, a login's once for
// each part.
func Placeholders(text string) []string {
	var names []string
	for _, ref := range Refs(text) {
		names = append(names, ref.Name)
	}
	return names
}

// Refs lists the placeholders in text, in order.
func Refs(text string) []Ref {
	var refs []Ref
	for _, match := range placeholder.FindAllStringSubmatch(text, -1) {
		refs = append(refs, parseRef(match[1]))
	}
	return refs
}

// Use is one fill, or one refusal to fill, as the audit log keeps it. It
// never holds a value.
type Use struct {
	Ref  Ref
	Kind Kind
	To   Destination
	// Allowed reports whether the value was filled in.
	Allowed bool
	// By says what settled it: "target" for the secret's own rules, or
	// the check that refused it, such as "lead" or "classifier".
	By     string
	Reason string
}

// ByTarget says a secret's own targets settled a fill, besides the
// guard's own deciders.
const ByTarget = "target"

// Check says whether ref may be filled in at d: the secret exists, is
// switched on, the placeholder fits its kind, and d is in its targets.
// The error is written for the owner, with the command that changes it.
func (s *Store) Check(ref Ref, d Destination) error {
	secret, ok := s.secrets[ref.Name]
	switch {
	case !ok:
		return fmt.Errorf("there is no secret named %q; the owner sets one with: sudo claw secret set %s --target %s", ref.Name, ref.Name, d)
	case secret.Disabled:
		return fmt.Errorf("%s is switched off; the owner switches it on with: sudo claw secret enable %s", ref.Name, ref.Name)
	case secret.Kind == KindLogin && ref.Part != PartUser && ref.Part != PartPassword:
		return fmt.Errorf("%s is a login: write ${secret:%s.user} or ${secret:%s.password}", ref.Name, ref.Name, ref.Name)
	case secret.Kind != KindLogin && ref.Part != "":
		return fmt.Errorf("%s is not a login: write ${secret:%s}", ref.Name, ref.Name)
	case !secret.Allows(d):
		return fmt.Errorf("%s may go only to %s, not to %s; the owner changes that with: sudo claw secret target %s <target>...",
			ref.Name, secret.TargetList(), d, ref.Name)
	}
	return nil
}

// Kind returns the kind of the secret a ref names, or "" if there is none.
func (s *Store) Kind(ref Ref) Kind { return s.secrets[ref.Name].Kind }

// fill returns text with every placeholder replaced, after checking each
// against d. On the first refusal nothing is filled.
func (s *Store) fill(text string, d Destination) (string, []Ref, error) {
	var refs []Ref
	var problem error
	filled := placeholder.ReplaceAllStringFunc(text, func(match string) string {
		ref := parseRef(placeholder.FindStringSubmatch(match)[1])
		refs = append(refs, ref)
		if err := s.Check(ref, d); err != nil {
			if problem == nil {
				problem = err
			}
			return ""
		}
		return s.secrets[ref.Name].part(ref.Part)
	})
	if problem != nil {
		return "", refs, problem
	}
	return filled, refs, nil
}

// Value returns a secret's value for what Claw hands over or uses
// itself, such as a chat channel's token, and records the fill. No agent
// is involved, so the secret's targets are the only check.
func (s *Store) Value(ctx context.Context, name string, d Destination) (string, error) {
	ref := Ref{Name: name}
	err := s.Check(ref, d)
	s.recordAll(ctx, []Ref{ref}, d, err)
	if err != nil {
		return "", err
	}
	return s.secrets[name].Value, nil
}

// Expand replaces every placeholder in a value Claw hands over at a
// service's start, such as a protected server's environment, and records
// each fill. Like Value it checks the secrets' targets only.
func (s *Store) Expand(ctx context.Context, text string, d Destination) (string, error) {
	filled, refs, err := s.fill(text, d)
	s.recordAll(ctx, refs, d, err)
	return filled, err
}

func (s *Store) recordAll(ctx context.Context, refs []Ref, d Destination, err error) {
	for _, ref := range refs {
		use := Use{Ref: ref, Kind: s.Kind(ref), To: d, Allowed: err == nil, By: ByTarget}
		if err != nil {
			use.Reason = err.Error()
		}
		s.Record(ctx, use)
	}
}

// ErrPlaceholderInKey is returned when a placeholder is written into the
// name of an argument rather than its value.
var ErrPlaceholderInKey = errors.New("a secret's placeholder may only be an argument's value, never its name")

// RefsJSON lists the placeholders in every string of a JSON document.
func RefsJSON(raw json.RawMessage) ([]Ref, error) {
	if !bytes.Contains(raw, []byte("${secret:")) {
		return nil, nil
	}
	var refs []Ref
	_, err := walkJSON(raw, func(text string) (string, error) {
		refs = append(refs, Refs(text)...)
		return text, nil
	})
	return refs, err
}

// FillJSON replaces the placeholders in every string of a tool call's
// arguments, after checking each against d. It does not record: the
// caller does, once the rest of its checks are settled.
func (s *Store) FillJSON(raw json.RawMessage, d Destination) (json.RawMessage, error) {
	return walkJSON(raw, func(text string) (string, error) {
		filled, _, err := s.fill(text, d)
		return filled, err
	})
}

// walkJSON rewrites every string value of a JSON document.
func walkJSON(raw json.RawMessage, rewrite func(string) (string, error)) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var document any
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("the arguments are not JSON: %w", err)
	}
	var walk func(value any) (any, error)
	walk = func(value any) (any, error) {
		switch typed := value.(type) {
		case string:
			return rewrite(typed)
		case []any:
			for i, item := range typed {
				changed, err := walk(item)
				if err != nil {
					return nil, err
				}
				typed[i] = changed
			}
		case map[string]any:
			for key, item := range typed {
				if HasPlaceholder(key) {
					return nil, ErrPlaceholderInKey
				}
				changed, err := walk(item)
				if err != nil {
					return nil, err
				}
				typed[key] = changed
			}
		}
		return value, nil
	}
	document, err := walk(document)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(document); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimRight(out.Bytes(), "\n")), nil
}

// StandaloneRefs lists the placeholders in a message to the owner that
// stand on their own (see FillForChat): the only ones that are filled in.
func StandaloneRefs(text string) []Ref {
	var refs []Ref
	for _, match := range placeholder.FindAllStringSubmatchIndex(text, -1) {
		if standsAlone(text, match[0], match[1]) {
			refs = append(refs, parseRef(text[match[2]:match[3]]))
		}
	}
	return refs
}

// FillForChat replaces placeholders in a message to the owner with the
// secrets' values, at the moment it is handed to the chat channel. The
// agent writes the placeholder and never sees the value.
//
// Only the secrets named in approved are filled: the loop approves them
// for a message once the checks of the message's use are passed. Each
// must still have the owner's chat among its targets and be switched on;
// every other placeholder is left exactly as written.
//
// Only a placeholder that stands on its own is filled: between spaces or
// line ends, at most followed by the punctuation that ends a sentence.
// Written inside a link's target, a longer address or a word, as in
// [click](${secret:link}) or https://example.net/?d=${secret:link}, it
// would hand the value to whatever that link points to, so it stays as
// written.
func (s *Store) FillForChat(text string, approved []string) string {
	if len(approved) == 0 {
		return text
	}
	allowed := map[string]bool{}
	for _, name := range approved {
		allowed[name] = true
	}
	matches := placeholder.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return text
	}
	owner := Destination{Kind: TargetOwner}
	var out strings.Builder
	last := 0
	for _, match := range matches {
		start, end := match[0], match[1]
		ref := parseRef(text[match[2]:match[3]])
		if !allowed[ref.Name] || !standsAlone(text, start, end) || s.Check(ref, owner) != nil {
			continue
		}
		out.WriteString(text[last:start])
		out.WriteString(s.secrets[ref.Name].part(ref.Part))
		last = end
	}
	out.WriteString(text[last:])
	return out.String()
}

// standsAlone reports whether text[start:end] is a token of its own: a
// space or the start before it, and after it a space or the end, with at
// most sentence punctuation in between.
func standsAlone(text string, start, end int) bool {
	if before, _ := utf8.DecodeLastRuneInString(text[:start]); start > 0 && !unicode.IsSpace(before) {
		return false
	}
	rest := strings.TrimLeft(text[end:], ".,;:!?")
	after, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || unicode.IsSpace(after)
}
