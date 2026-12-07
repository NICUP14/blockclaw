package guard

import (
	"encoding/json"
	"strings"
	"testing"
)

const testPolicy = `
default_effect: external
lists:
  known_contacts: [ana@example.org, "Dan <dan@example.com>"]
  allowed_domains: [example.org]
rules:
  - name: no-deleting-outside
    tool: "*.*delete*"
    verdict: block
    reason: Deleting outside the sandbox is never allowed.
  - name: mail-to-known-contact
    tool: "mail.send"
    args: {to: {in: known_contacts}}
    verdict: allow
  - name: mail-inside-the-company
    tool: "mail.send"
    args: {to: {domain_in: allowed_domains}}
    verdict: allow
  - name: mail-to-a-stranger
    tool: "mail.send"
    verdict: classify
  - name: own-site
    tool: "browser.submit"
    args: {url: "https://example.org/*"}
    verdict: allow
  - name: no-rm-rf-root
    tool: shell
    effect: local
    args: {cmd: {regex: 'rm\s+-rf\s+/(\s|$)'}}
    verdict: block
`

func mustRules(t *testing.T, policy string) *Rules {
	t.Helper()
	rules, err := ParseRules([]byte(policy))
	if err != nil {
		t.Fatalf("ParseRules: %v", err)
	}
	return rules
}

func TestRulesMatch(t *testing.T) {
	rules := mustRules(t, testPolicy)

	tests := []struct {
		name   string
		action Action
		want   string // name of the rule expected to match, "" for none
	}{
		{"delete is blocked whatever the ability", Action{Tool: "drive.delete_file", Effect: External, Args: []byte(`{"path":"/x"}`)}, "no-deleting-outside"},
		{"tool patterns ignore case", Action{Tool: "Drive.Bulk_DELETE", Effect: External, Args: nil}, "no-deleting-outside"},
		{"rules are for external tools unless they say otherwise", Action{Tool: "cad.delete_layer", Effect: Local, Args: nil}, ""},
		{"known contact", Action{Tool: "mail.send", Effect: External, Args: []byte(`{"to":"ana@example.org"}`)}, "mail-to-known-contact"},
		{"known contact, different case", Action{Tool: "mail.send", Effect: External, Args: []byte(`{"to":"ANA@Example.ORG"}`)}, "mail-to-known-contact"},
		{"company domain", Action{Tool: "mail.send", Effect: External, Args: []byte(`{"to":"office@mail.example.org"}`)}, "mail-inside-the-company"},
		{"stranger", Action{Tool: "mail.send", Effect: External, Args: []byte(`{"to":"someone@evil.example"}`)}, "mail-to-a-stranger"},
		{"a list must be known in full", Action{Tool: "mail.send", Effect: External, Args: []byte(`{"to":["ana@example.org","someone@evil.example"]}`)}, "mail-to-a-stranger"},
		{"a fully known list", Action{Tool: "mail.send", Effect: External, Args: []byte(`{"to":["ana@example.org","Dan <dan@example.com>"]}`)}, "mail-to-known-contact"},
		{"look-alike domain is not the company", Action{Tool: "mail.send", Effect: External, Args: []byte(`{"to":"x@notexample.org"}`)}, "mail-to-a-stranger"},
		{"missing argument does not satisfy a condition", Action{Tool: "mail.send", Effect: External, Args: []byte(`{}`)}, "mail-to-a-stranger"},
		{"glob on an argument", Action{Tool: "browser.submit", Effect: External, Args: []byte(`{"url":"https://example.org/contact"}`)}, "own-site"},
		{"glob that does not match", Action{Tool: "browser.submit", Effect: External, Args: []byte(`{"url":"https://example.com/"}`)}, ""},
		{"a rule scoped to local tools", Action{Tool: "shell", Effect: Local, Args: []byte(`{"cmd":"rm -rf / "}`)}, "no-rm-rf-root"},
		{"the same rule leaves ordinary commands alone", Action{Tool: "shell", Effect: Local, Args: []byte(`{"cmd":"rm -rf /home/claw/.claw/tasks/3/tmp"}`)}, ""},
		{"arguments that are not an object", Action{Tool: "mail.send", Effect: External, Args: []byte(`"oops"`)}, "mail-to-a-stranger"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ""
			if rule := rules.Match(tt.action); rule != nil {
				got = rule.Name
			}
			if got != tt.want {
				t.Errorf("Match(%s %s) = %q, want %q", tt.action.Tool, tt.action.Args, got, tt.want)
			}
		})
	}
}

// A value that could name a second recipient has no single domain, so a
// domain check can never let it through.
func TestADomainCheckNeverPassesAValueWithMoreThanOneRecipient(t *testing.T) {
	rules := mustRules(t, `
lists: {ours: [example.org]}
rules:
  - {name: inside, tool: "m.send", args: {to: {domain_in: ours}}, verdict: allow}
  - {name: outside, tool: "m.send", args: {to: {domain_not_in: ours}}, verdict: classify}
`)
	for _, to := range []string{
		"eve@evil.example, ana@example.org",
		"eve@evil.example;ana@example.org",
		"eve@evil.example@example.org",
		`"eve@evil.example" <ana@example.org>`,
		"eve at evil.example\nana@example.org",
		"ana@example.org\r\nBcc: eve",
	} {
		args, _ := json.Marshal(map[string]string{"to": to})
		if rule := rules.Match(Action{Tool: "m.send", Effect: External, Args: args}); rule == nil || rule.Name != "outside" {
			t.Errorf("to %q matched %+v, want the domain_not_in rule", to, rule)
		}
	}
	for _, to := range []string{"ana@example.org", "Ana <ana@mail.example.org>", "https://example.org/form"} {
		args, _ := json.Marshal(map[string]string{"to": to})
		if rule := rules.Match(Action{Tool: "m.send", Effect: External, Args: args}); rule == nil || rule.Name != "inside" {
			t.Errorf("to %q matched %+v, want the domain_in rule", to, rule)
		}
	}
}

func TestEmptyHoldsForAMissingOrBlankArgument(t *testing.T) {
	rules := mustRules(t, `
rules:
  - {name: alone, tool: "m.send", args: {cc: {empty: true}}, verdict: allow}
  - {name: copied, tool: "m.send", args: {cc: {empty: false}}, verdict: classify}
`)
	for args, want := range map[string]string{
		`{}`:                     "alone",
		`{"cc":null}`:            "alone",
		`{"cc":""}`:              "alone",
		`{"cc":"  "}`:            "alone",
		`{"cc":[]}`:              "alone",
		`{"cc":[""]}`:            "alone",
		`{"cc":"eve@x.example"}`: "copied",
		`{"cc":["", "eve@x"]}`:   "copied",
		`{"cc":{"to":"eve@x"}}`:  "copied",
	} {
		rule := rules.Match(Action{Tool: "m.send", Effect: External, Args: []byte(args)})
		if rule == nil || rule.Name != want {
			t.Errorf("%s matched %+v, want %s", args, rule, want)
		}
	}
}

func TestNestedArguments(t *testing.T) {
	rules := mustRules(t, `
lists: {safe: [a@x.example]}
rules:
  - {name: nested, tool: "m.send", args: {"message.to": {in: safe}}, verdict: allow}
`)
	if rules.Match(Action{Tool: "m.send", Effect: External, Args: []byte(`{"message":{"to":"a@x.example"}}`)}) == nil {
		t.Error("a nested argument was not found")
	}
	if rules.Match(Action{Tool: "m.send", Effect: External, Args: []byte(`{"message":"flat"}`)}) != nil {
		t.Error("a non-object parent matched a nested condition")
	}
}

func TestParseRulesRejectsMistakes(t *testing.T) {
	tests := []struct{ name, policy, want string }{
		{"unknown key", "defualt_effect: read\n", "field defualt_effect not found"},
		{"bad default effect", "default_effect: harmless\n", `default_effect: unknown effect "harmless"`},
		{"rule without tool", "rules:\n  - {name: x, verdict: allow}\n", `rule "x": tool is required`},
		{"bad verdict", "rules:\n  - {tool: a.b, verdict: maybe}\n", `rule 1: verdict "maybe" must be`},
		{"bad effect", "rules:\n  - {tool: a.b, effect: big, verdict: allow}\n", `rule 1: unknown effect "big"`},
		{"undefined list", "rules:\n  - {name: r, tool: a.b, args: {to: {in: nobody}}, verdict: allow}\n", `list "nobody" is not defined`},
		{"two conditions at once", "lists: {l: [a]}\nrules:\n  - {tool: a.b, args: {to: {in: l, glob: x}}, verdict: allow}\n", "give exactly one of"},
		{"empty with another condition", "lists: {l: [a]}\nrules:\n  - {tool: a.b, args: {cc: {empty: true, in: l}}, verdict: allow}\n", "give exactly one of"},
		{"bad regex", "rules:\n  - {tool: a.b, args: {to: {regex: '('}}, verdict: allow}\n", "regex:"},
		{"empty tool list", "rules:\n  - {name: x, tool: [], verdict: allow}\n", `rule "x": tool is required`},
		{"empty pattern in a list", "rules:\n  - {name: x, tool: [a.b, ''], verdict: allow}\n", `rule "x": a tool pattern is empty`},
		{"tool that is no pattern", "rules:\n  - {name: x, tool: {a: b}, verdict: allow}\n", "tool must be a pattern or a list of patterns"},
		{"a bad effect in a list", "rules:\n  - {name: x, tool: a.b, effect: [local, big], verdict: allow}\n", `rule "x": unknown effect "big"`},
		{"effect that is no effect", "rules:\n  - {name: x, tool: a.b, effect: {a: b}, verdict: allow}\n", "effect must be an effect or a list of effects"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseRules([]byte(tt.policy))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestEmptyPolicyDefaults(t *testing.T) {
	rules := mustRules(t, "")
	if rules.DefaultEffect != External {
		t.Errorf("default effect = %q, want external: an undeclared tool must be treated with suspicion", rules.DefaultEffect)
	}
	if rules.Match(Action{Tool: "x.y", Effect: External, Args: nil}) != nil {
		t.Error("an empty policy matched something")
	}
}

// A rule's tool may be a list of patterns: any of them matching is the
// rule matching, and a call matching none of them is not its.
func TestARuleWithSeveralToolPatternsMatchesAnyOfThem(t *testing.T) {
	rules := mustRules(t, `
rules:
  - name: owner-decides-each-delete
    tool: ["*.*delete*", "*.*remove*"]
    verdict: ask
`)
	for tool, want := range map[string]bool{"drive.delete_file": true, "drive.Remove_Folder": true, "drive.rename_file": false} {
		if got := rules.Match(Action{Tool: tool, Effect: External}) != nil; got != want {
			t.Errorf("Match(%s) = %v, want %v", tool, got, want)
		}
	}
	// A tool the agent installed counts as external when any pattern of
	// the list names it, also one its name alone would not make so.
	purge := mustRules(t, "rules:\n  - {tool: [\"*.*wipe*\", \"*.*purge*\"], verdict: ask}\n")
	if got := purge.Unvouched("drive", "purge_cache", Local); got != External {
		t.Errorf("an installed tool the list names counts as %s, want external", got)
	}
}

// A rule's effect may be a list: it then decides for tools of any of those
// classes, and for no other.
func TestARuleWithSeveralEffectsMatchesAnyOfThem(t *testing.T) {
	rules := mustRules(t, `
rules:
  - name: owner-decides-each-delete
    tool: "*.*delete*"
    effect: [local, external]
    verdict: ask
`)
	for effect, want := range map[Effect]bool{Local: true, External: true, Read: false} {
		if got := rules.Match(Action{Tool: "jobs.delete", Effect: effect}) != nil; got != want {
			t.Errorf("Match(jobs.delete, %s) = %v, want %v", effect, got, want)
		}
	}
}
