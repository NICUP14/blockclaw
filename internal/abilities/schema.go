package abilities

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"blockclaw/internal/textutil"
)

// emptyObjectSchema is used for tools that declare no arguments.
const emptyObjectSchema = `{"type":"object","properties":{}}`

// noiseKeys are schema keywords that tell the model nothing it needs in
// order to write arguments.
var noiseKeys = map[string]bool{
	"$schema": true, "$id": true, "title": true, "examples": true, "$comment": true,
}

// CompactSchema returns a tool's argument schema in the smallest form that
// still tells the model how to call it: no metadata, each description
// on one line, no whitespace. The full schema stays in the index for validation.
func CompactSchema(schema json.RawMessage) string { return CatalogSchema(schema, 0) }

// CatalogSchema is CompactSchema with each description cut to chars at a
// word (textutil.ClipAtWord), as a box's catalog shows it; 0 keeps them
// whole.
func CatalogSchema(schema json.RawMessage, chars int) string {
	var decoded any
	if len(schema) == 0 || json.Unmarshal(schema, &decoded) != nil {
		return emptyObjectSchema
	}
	compacted, err := marshalSorted(pruneSchema(decoded, chars))
	if err != nil {
		return emptyObjectSchema
	}
	return compacted
}

// Keywords whose value holds subschemas. Only these are pruned further:
// anything else (enum, const, default, required) is data, and its keys are
// kept whatever they are called.
var (
	// schemaMaps map names to schemas: the names are the tool's own (a
	// property may well be called "title") and are never dropped.
	schemaMaps = map[string]bool{
		"properties": true, "patternProperties": true, "$defs": true, "definitions": true, "dependentSchemas": true,
	}
	// schemaValues hold one schema, or a list of them.
	schemaValues = map[string]bool{
		"items": true, "prefixItems": true, "additionalItems": true, "additionalProperties": true,
		"unevaluatedItems": true, "unevaluatedProperties": true, "contains": true, "propertyNames": true,
		"not": true, "if": true, "then": true, "else": true, "allOf": true, "anyOf": true, "oneOf": true,
	}
)

// pruneSchema drops noise from one schema and from the schemas inside it,
// and cuts each description to chars (0: whole).
func pruneSchema(value any, chars int) any {
	schema, ok := value.(map[string]any)
	if !ok {
		return value // true, false, or not a schema at all
	}
	pruned := make(map[string]any, len(schema))
	for key, item := range schema {
		switch {
		case noiseKeys[key]:
		case key == "additionalProperties" && item == false:
			// The usual default for tool arguments; it only adds noise.
		case key == "description":
			if text, ok := item.(string); ok {
				item = textutil.ClipAtWord(textutil.Flatten(text), chars)
			}
			pruned[key] = item
		case schemaMaps[key]:
			if named, ok := item.(map[string]any); ok {
				kept := make(map[string]any, len(named))
				for name, sub := range named {
					kept[name] = pruneSchema(sub, chars)
				}
				item = kept
			}
			pruned[key] = item
		case schemaValues[key]:
			if list, ok := item.([]any); ok {
				kept := make([]any, len(list))
				for i, sub := range list {
					kept[i] = pruneSchema(sub, chars)
				}
				item = kept
			} else {
				item = pruneSchema(item, chars)
			}
			pruned[key] = item
		default:
			pruned[key] = item
		}
	}
	return pruned
}

// marshalSorted encodes JSON without escaping characters such as "<" that
// only matter inside HTML. Go already writes object keys in sorted order,
// which keeps the output byte-identical between runs.
func marshalSorted(value any) (string, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

// ValidateArgs checks a call's arguments against the tool's schema and
// returns a message precise enough for the model to fix the call. A nil
// error means the arguments are valid.
func ValidateArgs(schema, args json.RawMessage) error {
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage("{}")
	}
	var instance any
	if err := json.Unmarshal(args, &instance); err != nil {
		return fmt.Errorf("the arguments are not valid JSON: %v", err)
	}
	if _, isObject := instance.(map[string]any); !isObject {
		return fmt.Errorf("the arguments must be a JSON object, not %s", jsonKind(instance))
	}
	resolved, err := readSchema(schema)
	if err != nil {
		// Indexing reported the schema; the names are still checked.
		return checkNames(schema, instance.(map[string]any))
	}
	if resolved == nil {
		return nil
	}
	if err := resolved.Validate(instance); err != nil {
		return doesNotFit(schema, cleanValidationError(err))
	}
	return nil
}

// readSchema parses and resolves a tool's argument schema. A nil schema
// and no error mean the tool declares none: there is nothing to check.
// An error means the schema cannot be read (a pattern Go's regexp does
// not support, a $ref to nothing, a malformed keyword); indexing reports
// it, and calls get only checkNames.
func readSchema(schema json.RawMessage) (*jsonschema.Resolved, error) {
	if len(bytes.TrimSpace(schema)) == 0 {
		return nil, nil
	}
	var parsed jsonschema.Schema
	if err := json.Unmarshal(schema, &parsed); err != nil {
		return nil, err
	}
	return parsed.Resolve(nil)
}

// checkNames is what is left to check of a call to a tool whose schema
// cannot be read: from the schema's top level, read as plain JSON, every
// required argument is there and, when additionalProperties is false, no
// argument but the properties. Types, patterns and nested objects are not
// checked. A schema that is not even a JSON object lets the call through.
func checkNames(schema json.RawMessage, args map[string]any) error {
	var top map[string]json.RawMessage
	if json.Unmarshal(schema, &top) != nil {
		return nil
	}
	// Each keyword on its own, so one malformed keyword does not hide the
	// others; a malformed one checks nothing.
	var (
		properties map[string]json.RawMessage
		required   []any
		additional *bool
	)
	_ = json.Unmarshal(top["properties"], &properties)
	_ = json.Unmarshal(top["required"], &required)
	_ = json.Unmarshal(top["additionalProperties"], &additional)

	if additional != nil && !*additional && properties != nil {
		var unknown []string
		for name := range args {
			if _, declared := properties[name]; !declared {
				unknown = append(unknown, name)
			}
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			return doesNotFit(schema, fmt.Sprintf("unexpected additional properties %q", unknown))
		}
	}
	var missing []string
	for _, item := range required {
		if name, isName := item.(string); isName {
			if _, present := args[name]; !present {
				missing = append(missing, name)
			}
		}
	}
	if len(missing) > 0 {
		return doesNotFit(schema, fmt.Sprintf("required: missing properties: %q", missing))
	}
	return nil
}

// doesNotFit is the refusal of arguments that do not fit a tool's schema.
func doesNotFit(schema json.RawMessage, what string) error {
	message := "the arguments do not fit the tool's schema: " + what
	if names := propertyNames(schema); len(names) > 0 {
		message += " (the tool's arguments are: " + strings.Join(names, ", ") + ")"
	}
	return errors.New(message)
}

// cleanValidationError tidies the validator's message into one line.
func cleanValidationError(err error) string {
	message := err.Error()
	message = strings.TrimPrefix(message, "validating root: ")
	return strings.Join(strings.Fields(message), " ")
}

func jsonKind(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case []any:
		return "an array"
	case string:
		return "a string"
	case float64:
		return "a number"
	case bool:
		return "a boolean"
	}
	return "another type"
}

// propertyNames lists the properties an object schema declares, sorted.
func propertyNames(schema json.RawMessage) []string {
	var decoded struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(schema, &decoded) != nil {
		return nil
	}
	return slices.Sorted(maps.Keys(decoded.Properties))
}
