package guard

import (
	"strings"
	"testing"
)

func TestCredentialFieldsAreRedactedWhateverTheToolPrintsThem(t *testing.T) {
	rules, err := ParseRules([]byte("redact_fields: [cookie, set-cookie, authorization]\n"))
	if err != nil {
		t.Fatal(err)
	}
	redact := rules.redactor.redact
	for input, want := range map[string]string{
		// Headers as a network log prints them.
		"GET /account HTTP/1.1\nCookie: session=abc123; theme=dark\nAccept: */*": "GET /account HTTP/1.1\nCookie: [redacted]\nAccept: */*",
		"  set-cookie: sid=xyz; HttpOnly":                                        "  set-cookie: [redacted]",
		"Authorization: Bearer eyJhbGciOi":                                       "Authorization: [redacted]",
		// JSON, with the value quoted and escapes inside it.
		`{"cookie": "a=\"1\"; b=2", "accept": "text/html"}`: `{"cookie": "[redacted]", "accept": "text/html"}`,
		`{"headers":{"Authorization":"Basic dXNlcg=="}}`:    `{"headers":{"Authorization":"[redacted]"}}`,
		// A key=value line, as some tools log them.
		"authorization=Bearer abc": "authorization=[redacted]",
		// A tab between name and value, as a copied table has it.
		"cookie\tsession=abc\nAccept\t*/*": "cookie\t[redacted]\nAccept\t*/*",
		// A quoted header value, closed or not.
		`Cookie: "session=abc"`:         `Cookie: "[redacted]"`,
		`Cookie: "session=abc"; b=abc`:  `Cookie: [redacted]`,
		`Cookie: "session=abc`:          `Cookie: [redacted]`,
		`{"Cookie": "a=abc"}, "x": "y"`: `{"Cookie": "[redacted]"}, "x": "y"`,
		// Single quotes, as a Python dict prints them.
		`{'cookie': 'session=abc', 'accept': 'text/html'}`: `{'cookie': '[redacted]', 'accept': 'text/html'}`,
		// JSON written into a JSON string.
		`{"log":"{\"cookie\":\"session=abc\",\"accept\":\"x\"}"}`: `{"log":"{\"cookie\":\"[redacted]\",\"accept\":\"x\"}"}`,
		// Name and value pairs, as an HTTP archive lists headers, in
		// either order and across lines.
		`[{"name": "Cookie", "value": "session=abc"}, {"name": "Accept", "value": "x"}]`: `[{"name": "Cookie", "value": "[redacted]"}, {"name": "Accept", "value": "x"}]`,
		"{\n  \"value\": \"Bearer abc\",\n  \"name\": \"authorization\"\n}":              "{\n  \"value\": \"[redacted]\",\n  \"name\": \"authorization\"\n}",
		`{'name': 'set-cookie', 'value': 'sid=abc'}`:                                     `{'name': 'set-cookie', 'value': '[redacted]'}`,
		// A list of values, across lines.
		"{'set-cookie': [\n  'a=abc',\n  'b=abc'\n], 'x': 1}": "{'set-cookie': [redacted], 'x': 1}",
		// Words that merely contain a field's name are left alone.
		"The cookies of the page were cleared. cookie_banner: shown": "The cookies of the page were cleared. cookie_banner: shown",
	} {
		if got := redact(input); got != want {
			t.Errorf("redact(%q)\n got %q\nwant %q", input, got, want)
		}
	}
	if strings.Contains(redact("Cookie: session=abc123"), "abc123") {
		t.Error("a cookie survived")
	}
}

func TestWithoutFieldsNothingIsRedacted(t *testing.T) {
	rules, err := ParseRules([]byte("default_effect: external\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := rules.redactor.redact("Cookie: a=b"); got != "Cookie: a=b" {
		t.Errorf("redact = %q", got)
	}
	if _, err := ParseRules([]byte("redact_fields: ['cookie; drop']\n")); err == nil || !strings.Contains(err.Error(), "redact_fields") {
		t.Errorf("a bad field name: %v", err)
	}
}
