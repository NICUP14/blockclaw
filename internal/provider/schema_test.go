package provider

import (
	"strings"
	"testing"
)

// An answer's fields are written in the order each object's required list
// names them, nested objects too, then the optional ones by name: the
// order the model writes them in, whichever provider answers. A Go map
// alone would write them by name.
func TestAnAnswersFieldsAreWrittenInTheOrderRequiredNamesThem(t *testing.T) {
	str := map[string]any{"type": "string"}
	item := map[string]any{"type": "object", "properties": map[string]any{"why": str, "change": map[string]any{"type": "integer"}},
		"required": []string{"change", "why"}, "additionalProperties": false}
	schema := map[string]any{"type": "object", "additionalProperties": false,
		"properties": map[string]any{"note_quote": str, "cites": str, "note": str, "verdict": str, "reason": str,
			"flag": map[string]any{"type": "array", "items": item}},
		"required": []any{"verdict", "reason", "flag", "cites"}}
	written, err := orderedSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(written)
	at := 0
	for _, name := range []string{"verdict", "reason", "flag", "change", "why", "cites", "note", "note_quote"} {
		next := strings.Index(raw[at:], `"`+name+`":`)
		if next < 0 {
			t.Fatalf("%s is not after the fields before it: %s", name, raw)
		}
		at += next + len(name)
	}
}
