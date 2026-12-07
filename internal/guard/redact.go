package guard

import (
	"fmt"
	"regexp"
	"strings"
)

// Field redaction keeps credentials that pass through a tool out of the
// model's context. A network log, a verbose download or a debugging tool
// can show a site's session cookie or an Authorization header; once the
// model has read one, a hijacked task could carry it anywhere. The fields
// are named in rules.yaml (redact_fields), not here: whatever tool returns
// them, their values are replaced in the forms tools print them in:
//
//	Cookie: value            name: value, name=value, name<TAB>value
//	"cookie": "value"        quoted in JSON, 'single' quotes, or \"escaped\" JSON inside JSON
//	{"name": "cookie", "value": "…"}   a pair, as an HTTP archive (HAR) writes headers
//	'set-cookie': ['a', 'b']           a list of values

// redactedValue stands in for a removed value.
const redactedValue = "[redacted]"

// fieldRedactor replaces the values of the named fields.
type fieldRedactor struct {
	// quoted match a quoted value. Group 1 is kept before it, group 2 is
	// the value, group 3 is kept after it.
	quoted []*regexp.Regexp
	// line matches a field whose value is not quoted, up to the end of the
	// line or the end of a [list]. Group 1 is kept, group 2 is the value.
	line *regexp.Regexp
}

// validFieldName is what a field name may look like.
var validFieldName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// quoteStyle is one way of quoting a value: the quote and what may stand
// between two of them.
type quoteStyle struct{ quote, body string }

var quoteStyles = []quoteStyle{
	{`"`, `(?:[^"\\]|\\.)*`},
	{`'`, `(?:[^'\\]|\\.)*`},
	{`\"`, `(?:[^"\\]|\\[^"])*`}, // JSON written into a JSON string
}

const (
	// fieldStart is what may come before a field's name, so that a longer
	// word that merely contains it ("cookie_banner") is left alone.
	fieldStart = `(?:^|[^A-Za-z0-9_-])`
	// keyQuote is an optional quote around a field's name.
	keyQuote = `(?:\\?["'])?`
	// separator stands between a field's name and its value.
	separator = `[ \t]*(?:[:=]|\t)[ \t]*`
)

func newFieldRedactor(names []string) (*fieldRedactor, error) {
	if len(names) == 0 {
		return nil, nil
	}
	quoted := make([]string, len(names))
	for i, name := range names {
		if !validFieldName.MatchString(name) {
			return nil, fmt.Errorf("%q is not a field name", name)
		}
		quoted[i] = regexp.QuoteMeta(name)
	}
	field := `(?:` + strings.Join(quoted, "|") + `)`

	redactor := &fieldRedactor{}
	for _, style := range quoteStyles {
		q, body := regexp.QuoteMeta(style.quote), style.body
		value := `)(` + body + `)(` + q
		redactor.quoted = append(redactor.quoted,
			// cookie: "value", "cookie": "value"
			regexp.MustCompile(`(?im)(`+fieldStart+keyQuote+field+keyQuote+separator+q+value+`)`),
			// {"name": "cookie", "value": "…"}
			regexp.MustCompile(`(?i)(`+q+`name`+q+`\s*:\s*`+q+field+q+`\s*,\s*`+q+`value`+q+`\s*:\s*`+q+value+`)`),
			// {"value": "…", "name": "cookie"}
			regexp.MustCompile(`(?i)(`+q+`value`+q+`\s*:\s*`+q+value+`\s*,\s*`+q+`name`+q+`\s*:\s*`+q+field+q+`)`),
		)
	}
	redactor.line = regexp.MustCompile(`(?im)(` + fieldStart + keyQuote + field + keyQuote + separator + `)(\[[^\]]*\]|[^\r\n]*)`)
	return redactor, nil
}

func (f *fieldRedactor) redact(text string) string {
	if f == nil {
		return text
	}
	for _, pattern := range f.quoted {
		text = pattern.ReplaceAllString(text, "${1}"+redactedValue+"${3}")
	}
	// What is left unquoted goes to the end of the line. A value the
	// quoted forms already replaced is skipped, so the rest of a JSON line
	// survives.
	var out strings.Builder
	last := 0
	for _, match := range f.line.FindAllStringSubmatchIndex(text, -1) {
		value := text[match[4]:match[5]]
		if value == "" || alreadyRedacted(value) {
			continue
		}
		out.WriteString(text[last:match[4]])
		out.WriteString(redactedValue)
		last = match[5]
	}
	if last == 0 {
		return text
	}
	out.WriteString(text[last:])
	return out.String()
}

// alreadyRedacted reports whether a quoted form replaced the value and
// what follows is the rest of a structure (a comma, a closing bracket),
// not more of a header's value: Cookie: "a"; b=c goes to the end.
func alreadyRedacted(value string) bool {
	for _, style := range quoteStyles {
		if rest, ok := strings.CutPrefix(value, style.quote+redactedValue+style.quote); ok {
			rest = strings.TrimLeft(rest, " \t")
			return rest == "" || strings.ContainsRune(",}])", rune(rest[0]))
		}
	}
	return false
}

// RedactFields replaces, in text, the values of the fields rules.yaml
// names under redact_fields.
func (g *Guard) RedactFields(text string) string {
	return g.Rules().redactor.redact(text)
}
