package abilities

import (
	"encoding/json"
	"fmt"
	"testing"
)

// A tool may call its arguments anything, "title" and "examples" included:
// only the schema keywords of those names are noise.
func TestCompactSchemaKeepsArgumentsNamedLikeKeywords(t *testing.T) {
	schema := `{
		"$schema": "https://json-schema.org/draft/2020-12/schema", "title": "Arguments", "type": "object",
		"properties": {
			"title": {"type": "string", "title": "Title", "description": "The page title"},
			"examples": {"type": "array", "items": {"type": "string", "examples": ["a"]}},
			"$id": {"anyOf": [{"type": "string", "$comment": "an id"}, {"type": "null"}]}
		},
		"required": ["title", "examples", "$id"],
		"default": {"title": "a value, not a keyword"},
		"additionalProperties": false
	}`
	want := `{"default":{"title":"a value, not a keyword"},` +
		`"properties":{"$id":{"anyOf":[{"type":"string"},{"type":"null"}]},` +
		`"examples":{"items":{"type":"string"},"type":"array"},` +
		`"title":{"description":"The page title","type":"string"}},` +
		`"required":["title","examples","$id"],"type":"object"}`
	if got := CompactSchema(json.RawMessage(schema)); got != want {
		t.Errorf("CompactSchema =\n%s\nwant\n%s", got, want)
	}
}

// unreadableSchemas are real schemas the validator cannot read: a
// JavaScript lookahead Go's regexp does not support, and a $ref to a
// definition that is not there.
var unreadableSchemas = map[string]string{
	"lookahead":   `{"type":"object","properties":{"to":{"type":"string","pattern":"^(?=.*@).+$"},"count":{"type":"integer"}},"required":["to"]%s}`,
	"missing ref": `{"type":"object","properties":{"to":{"$ref":"#/$defs/missing"},"count":{"type":"integer"}},"required":["to"]%s}`,
}

func TestAnUnreadableSchemaStillChecksTheArgumentNames(t *testing.T) {
	for name, shape := range unreadableSchemas {
		t.Run(name, func(t *testing.T) {
			open := json.RawMessage(fmt.Sprintf(shape, ""))
			closed := json.RawMessage(fmt.Sprintf(shape, `,"additionalProperties":false`))
			if _, err := readSchema(closed); err == nil {
				t.Fatal("the validator reads the schema: pick another example")
			} else {
				t.Logf("the validator's error: %v", err)
			}

			err := ValidateArgs(closed, json.RawMessage(`{"count":2}`))
			if want := `the arguments do not fit the tool's schema: required: missing properties: ["to"] (the tool's arguments are: count, to)`; err == nil || err.Error() != want {
				t.Errorf("a missing required argument: err = %v, want %q", err, want)
			}
			err = ValidateArgs(closed, json.RawMessage(`{"to":"a@example.com","cc":"b@example.com"}`))
			if want := `the arguments do not fit the tool's schema: unexpected additional properties ["cc"] (the tool's arguments are: count, to)`; err == nil || err.Error() != want {
				t.Errorf("an unknown argument: err = %v, want %q", err, want)
			}
			if err := ValidateArgs(open, json.RawMessage(`{"to":"a@example.com","cc":"b@example.com"}`)); err != nil {
				t.Errorf("an unknown argument where additionalProperties is not false was refused: %v", err)
			}
			if err := ValidateArgs(closed, json.RawMessage(`{"to":"a@example.com","count":2}`)); err != nil {
				t.Errorf("a valid call was refused: %v", err)
			}
			// The limit of the check: types, patterns and nested objects
			// are left to the server.
			if err := ValidateArgs(closed, json.RawMessage(`{"to":5,"count":"two"}`)); err != nil {
				t.Errorf("a wrong type was refused, though only names are checked: %v", err)
			}
		})
	}
}
