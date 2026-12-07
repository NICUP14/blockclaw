package provider

import (
	"bytes"
	"encoding/json"
	"slices"
	"sort"
)

// orderedSchema writes a JSON schema with every object's properties in the
// order its "required" list names them, then those it does not name, by
// name. A model answering with structured output writes the fields in the
// order the schema lists them, and a gateway that translates the schema
// for another provider keeps the order it was given, so this is the order
// the model thinks in, whichever answers: the order the prompt describes
// the fields in. A Go map, written as it is, would list them by name.
func orderedSchema(schema any) (json.RawMessage, error) {
	var out bytes.Buffer
	if err := writeOrdered(&out, schema); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func writeOrdered(out *bytes.Buffer, value any) error {
	switch typed := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				out.WriteByte(',')
			}
			name, _ := json.Marshal(key)
			out.Write(name)
			out.WriteByte(':')
			var err error
			if properties, ok := typed[key].(map[string]any); ok && key == "properties" {
				err = writeProperties(out, properties, requiredOf(typed["required"]))
			} else {
				err = writeOrdered(out, typed[key])
			}
			if err != nil {
				return err
			}
		}
		out.WriteByte('}')
	case []any:
		out.WriteByte('[')
		for i, item := range typed {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := writeOrdered(out, item); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	default:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return err
		}
		out.Write(encoded)
	}
	return nil
}

// writeProperties writes an object's properties, the required ones first
// in the order required names them.
func writeProperties(out *bytes.Buffer, properties map[string]any, required []string) error {
	var order []string
	for _, name := range required {
		if _, ok := properties[name]; ok && !slices.Contains(order, name) {
			order = append(order, name)
		}
	}
	var rest []string
	for name := range properties {
		if !slices.Contains(order, name) {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	out.WriteByte('{')
	for i, name := range append(order, rest...) {
		if i > 0 {
			out.WriteByte(',')
		}
		encoded, _ := json.Marshal(name)
		out.Write(encoded)
		out.WriteByte(':')
		if err := writeOrdered(out, properties[name]); err != nil {
			return err
		}
	}
	out.WriteByte('}')
	return nil
}

// requiredOf reads a schema's "required" list, as []string or []any.
func requiredOf(value any) []string {
	switch typed := value.(type) {
	case []string:
		return typed
	case []any:
		var names []string
		for _, item := range typed {
			if name, ok := item.(string); ok {
				names = append(names, name)
			}
		}
		return names
	}
	return nil
}
