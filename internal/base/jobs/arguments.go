package jobs

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
)

// A job's notebook is its state, and every markdown link in it is an
// argument, never a link to follow: [last-check](2026-12-07T10:05:12+02:00)
// names last-check and holds its value. A value with spaces is written as
// CommonMark allows, [topic](<Road projects>). A string in a check's
// arguments written "$" and a name is filled in with that argument's
// value, or "" while the notebook has none, so a check reads what the
// job's runs last kept. The first link of a name counts.
var notebookLink = regexp.MustCompile(`\[([^\]\n]+)\]\((?:<([^>\n]*)>|([^)\s]*))\)`)

// notebookArguments reads the arguments a notebook holds.
func notebookArguments(notebook string) map[string]string {
	arguments := map[string]string{}
	for _, match := range notebookLink.FindAllStringSubmatch(notebook, -1) {
		name := strings.TrimSpace(match[1])
		if _, seen := arguments[name]; !seen {
			arguments[name] = match[2] + match[3]
		}
	}
	return arguments
}

// fillArguments fills in a check call's arguments from the notebook's: each
// string that is "$" and a name beginning with a letter ("$last-check",
// never "$5") becomes that argument's value.
func fillArguments(args json.RawMessage, arguments map[string]string) (json.RawMessage, error) {
	if len(args) == 0 {
		return args, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.UseNumber() // numbers pass through as written
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	return json.Marshal(fill(decoded, arguments))
}

func fill(value any, arguments map[string]string) any {
	switch v := value.(type) {
	case string:
		if name, ok := strings.CutPrefix(v, "$"); ok && name != "" && unicode.IsLetter([]rune(name)[0]) {
			return arguments[name]
		}
	case map[string]any:
		for key, item := range v {
			v[key] = fill(item, arguments)
		}
	case []any:
		for i, item := range v {
			v[i] = fill(item, arguments)
		}
	}
	return value
}
