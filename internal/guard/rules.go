package guard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// What a rule decides.
const (
	RuleAllow    = "allow"    // let it through without asking the classifier
	RuleAsk      = "ask"      // the owner decides each call: asked at once, never the classifier
	RuleBlock    = "block"    // refuse outright
	RuleClassify = "classify" // ask the classifier
)

// Rules is rules.yaml: the policy that settles most actions instantly and
// for free, before any model is asked.
type Rules struct {
	// DefaultEffect is the effect of a tool whose manifest declares none.
	DefaultEffect Effect `yaml:"default_effect"`
	// Lists are named sets of strings that rules refer to, such as known
	// contacts or allowed domains.
	Lists map[string][]string `yaml:"lists"`
	// Rules are tried in order; the first that matches decides.
	Rules []Rule `yaml:"rules"`
	// RedactFields names fields whose values are credentials in transit,
	// such as a site's session cookie in a request's headers. Their values
	// are replaced in every tool result before the model sees it, whatever
	// the tool (see redact.go).
	RedactFields []string `yaml:"redact_fields"`

	redactor *fieldRedactor
}

// Rule is one line of policy.
type Rule struct {
	Name string `yaml:"name"`
	// Tool is a pattern over the full tool name, such as "memory.*" or
	// "*.*delete*", or a list of them, any of which may match. A star
	// matches any run of characters.
	Tool Patterns `yaml:"tool"`
	// Effect limits the rule to tools of one effect class, or of any of a
	// list of them. Rules apply to external tools unless they say
	// otherwise; a rule for read or local tools decides for them just as
	// one for external tools does.
	Effect Effects `yaml:"effect"`
	// Args are conditions on the call's arguments; all must hold.
	Args map[string]Matcher `yaml:"args"`
	// Verdict is RuleAllow, RuleAsk, RuleBlock or RuleClassify.
	Verdict string `yaml:"verdict"`
	// Reason is shown to the agent when the rule blocks, and to the owner
	// when it asks them.
	Reason string `yaml:"reason"`

	tool []*regexp.Regexp
}

// Patterns are one pattern or several; rules.yaml writes one as a plain
// string and several as a list.
type Patterns []string

// UnmarshalYAML reads one pattern or a list of them.
func (p *Patterns) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		*p = Patterns{node.Value}
		return nil
	}
	var list []string
	if err := node.Decode(&list); err != nil {
		return errors.New("tool must be a pattern or a list of patterns")
	}
	*p = list
	return nil
}

// Effects are one effect class or several; rules.yaml writes one as a
// plain string and several as a list.
type Effects []Effect

// UnmarshalYAML reads one effect or a list of them.
func (e *Effects) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		*e = Effects{Effect(node.Value)}
		return nil
	}
	var list []Effect
	if err := node.Decode(&list); err != nil {
		return errors.New("effect must be an effect or a list of effects")
	}
	*e = list
	return nil
}

// Has reports whether the rule applies to tools of this effect class.
func (e Effects) Has(effect Effect) bool { return slices.Contains(e, effect) }

// matchesTool reports whether any of the rule's tool patterns matches
// the full tool name.
func (rule *Rule) matchesTool(name string) bool {
	for _, pattern := range rule.tool {
		if pattern.MatchString(name) {
			return true
		}
	}
	return false
}

// Matcher is a condition on one argument. Exactly one field is set. In
// rules.yaml a bare string is shorthand for Glob.
type Matcher struct {
	Glob        string `yaml:"glob"`          // the value matches the pattern
	Regex       string `yaml:"regex"`         // the value matches the expression
	In          string `yaml:"in"`            // the value is in the named list
	NotIn       string `yaml:"not_in"`        // the value is not in the named list
	DomainIn    string `yaml:"domain_in"`     // its e-mail or URL domain is in the list
	DomainNotIn string `yaml:"domain_not_in"` // its e-mail or URL domain is not in the list
	// Empty holds when the argument is (true) or is not (false) missing,
	// null, blank or an empty list. An allow rule uses it to say that an
	// argument it does not check must not be there: a copy to someone
	// else beside a known recipient, say.
	Empty *bool `yaml:"empty"`

	pattern *regexp.Regexp
}

// UnmarshalYAML accepts either a plain string (a glob) or a mapping.
func (m *Matcher) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		m.Glob = node.Value
		return nil
	}
	type plain Matcher
	return node.Decode((*plain)(m))
}

// LoadRules reads and validates rules.yaml.
func LoadRules(path string) (*Rules, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	rules, err := ParseRules(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rules, nil
}

// ParseRules decodes and validates the policy. Unknown keys are errors: a
// misspelt key in a security policy must not be silently ignored.
func ParseRules(data []byte) (*Rules, error) {
	rules := &Rules{DefaultEffect: External}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(rules); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s", strings.TrimPrefix(err.Error(), "yaml: "))
	}
	if err := rules.compile(); err != nil {
		return nil, err
	}
	return rules, nil
}

func (r *Rules) compile() error {
	if _, err := ParseEffect(string(r.DefaultEffect)); err != nil {
		return fmt.Errorf("default_effect: %w", err)
	}
	redactor, err := newFieldRedactor(r.RedactFields)
	if err != nil {
		return fmt.Errorf("redact_fields: %w", err)
	}
	r.redactor = redactor
	for i := range r.Rules {
		rule := &r.Rules[i]
		label := fmt.Sprintf("rule %d", i+1)
		if rule.Name != "" {
			label = fmt.Sprintf("rule %q", rule.Name)
		}
		if len(rule.Tool) == 0 {
			return fmt.Errorf("%s: tool is required", label)
		}
		rule.tool = nil
		for _, pattern := range rule.Tool {
			if strings.TrimSpace(pattern) == "" {
				return fmt.Errorf("%s: a tool pattern is empty", label)
			}
			rule.tool = append(rule.tool, globPattern(pattern))
		}
		if len(rule.Effect) == 0 {
			rule.Effect = Effects{External}
		}
		for _, effect := range rule.Effect {
			if _, err := ParseEffect(string(effect)); err != nil {
				return fmt.Errorf("%s: %w", label, err)
			}
		}
		switch rule.Verdict {
		case RuleAllow, RuleAsk, RuleBlock, RuleClassify:
		default:
			return fmt.Errorf("%s: verdict %q must be allow, ask, block or classify", label, rule.Verdict)
		}
		for name, matcher := range rule.Args {
			if err := matcher.compile(r.Lists); err != nil {
				return fmt.Errorf("%s: argument %q: %w", label, name, err)
			}
			rule.Args[name] = matcher
		}
	}
	return nil
}

func (m *Matcher) compile(lists map[string][]string) error {
	set := 0
	for _, value := range []string{m.Glob, m.Regex, m.In, m.NotIn, m.DomainIn, m.DomainNotIn} {
		if value != "" {
			set++
		}
	}
	if m.Empty != nil {
		set++
	}
	if set != 1 {
		return fmt.Errorf("give exactly one of glob, regex, in, not_in, domain_in, domain_not_in, empty")
	}
	if m.Empty != nil {
		return nil
	}
	switch {
	case m.Glob != "":
		m.pattern = globPattern(m.Glob)
	case m.Regex != "":
		pattern, err := regexp.Compile(m.Regex)
		if err != nil {
			return fmt.Errorf("regex: %w", err)
		}
		m.pattern = pattern
	default:
		list := m.In + m.NotIn + m.DomainIn + m.DomainNotIn
		if _, ok := lists[list]; !ok {
			return fmt.Errorf("list %q is not defined under lists", list)
		}
	}
	return nil
}

// globPattern compiles a pattern in which a star matches any run of
// characters and everything else is literal. Matching ignores case.
func globPattern(glob string) *regexp.Regexp {
	parts := strings.Split(glob, "*")
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}
	return regexp.MustCompile("(?is)^" + strings.Join(parts, ".*") + "$")
}

// Match returns the first rule that applies to the action, or nil.
func (r *Rules) Match(action Action) *Rule {
	var args map[string]any
	if len(action.Args) > 0 {
		// Arguments that are not an object simply match no argument rule.
		_ = json.Unmarshal(action.Args, &args)
	}
	for i := range r.Rules {
		rule := &r.Rules[i]
		if !rule.Effect.Has(action.Effect) || !rule.matchesTool(action.Tool) {
			continue
		}
		if rule.argsMatch(args, r.Lists) {
			return rule
		}
	}
	return nil
}

func (rule *Rule) argsMatch(args map[string]any, lists map[string][]string) bool {
	for name, matcher := range rule.Args {
		values, present := argumentValues(args, name)
		if matcher.Empty != nil {
			empty := !present || all(values, func(v string) bool { return strings.TrimSpace(v) == "" })
			if empty != *matcher.Empty {
				return false
			}
			continue
		}
		if !present || !matcher.matches(values, lists) {
			return false
		}
	}
	return true
}

// argumentValues finds an argument by name ("to", or "message.to" for a
// nested one) and returns it as a list of strings: a list argument gives
// one entry per element.
func argumentValues(args map[string]any, name string) ([]string, bool) {
	var current any = args
	for _, key := range strings.Split(name, ".") {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = object[key]
		if !ok {
			return nil, false
		}
	}
	switch value := current.(type) {
	case nil:
		return nil, false
	case []any:
		values := make([]string, 0, len(value))
		for _, item := range value {
			values = append(values, scalarText(item))
		}
		return values, len(values) > 0
	default:
		return []string{scalarText(value)}, true
	}
}

func scalarText(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

// matches applies the condition to an argument's values.
//
// For a list argument the positive conditions (glob, regex, in, domain_in)
// hold only when every element satisfies them, and the negative ones
// (not_in, domain_not_in) hold as soon as one element is outside the list.
// So "to is in known_contacts" cannot be satisfied by adding one known
// contact next to a stranger.
func (m *Matcher) matches(values []string, lists map[string][]string) bool {
	switch {
	case m.pattern != nil:
		return all(values, m.pattern.MatchString)
	case m.In != "":
		return all(values, func(v string) bool { return inList(lists[m.In], v) })
	case m.NotIn != "":
		return !all(values, func(v string) bool { return inList(lists[m.NotIn], v) })
	case m.DomainIn != "":
		return all(values, func(v string) bool { return domainInList(lists[m.DomainIn], v) })
	case m.DomainNotIn != "":
		return !all(values, func(v string) bool { return domainInList(lists[m.DomainNotIn], v) })
	}
	return false
}

func all(values []string, holds func(string) bool) bool {
	for _, value := range values {
		if !holds(value) {
			return false
		}
	}
	return true
}

func inList(list []string, value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	for _, entry := range list {
		if strings.ToLower(strings.TrimSpace(entry)) == value {
			return true
		}
	}
	return false
}

// domainInList reports whether the value's domain, or a parent of it, is in
// the list: "www.example.com" is covered by "example.com".
func domainInList(list []string, value string) bool {
	domain := domainOf(value)
	if domain == "" {
		return false
	}
	for _, entry := range list {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if domain == entry || strings.HasSuffix(domain, "."+entry) {
			return true
		}
	}
	return false
}

// domainOf extracts the domain of an e-mail address ("Ana <ana@x.example>") or of
// a URL. It returns "" when there is none, and so when the value could
// name more than one recipient: a second @, a comma or a semicolon
// ("ana@x.example, eve@y.example") or a line break, which an e-mail header would
// read as a further recipient that the domain check never looked at.
func domainOf(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if strings.Contains(value, "://") {
		if parsed, err := url.Parse(value); err == nil && parsed.Scheme != "" {
			return parsed.Hostname()
		}
		return ""
	}
	if strings.Count(value, "@") != 1 || strings.ContainsAny(value, ",;") || strings.ContainsFunc(value, unicode.IsControl) {
		return ""
	}
	at := strings.LastIndex(value, "@")
	return strings.TrimRight(strings.TrimSpace(value[at+1:]), ">")
}
