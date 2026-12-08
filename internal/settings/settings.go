// Package settings reads a settings file: config.yaml in a module's
// folder in /etc/claw, or in the kernel's (/etc/claw/kernel), which are
// root's. A module, or the kernel, declares its settings as a struct with
// its defaults in code; the file sets any of them over the defaults. Every
// limit, period and size a module uses lives there, and the kernel's own
// that are not in config.yaml, so none needs a new binary to change.
//
// The file is read again whenever it changes, on the next use. A missing
// file or key means the default. A file with an unknown key or a bad value
// is not used: the last good settings stay in force, and the problem is
// reported through the module's health (claw doctor) until it is fixed.
//
// A settings struct holds groups (structs) and values: integers, numbers,
// durations (time.Duration, written "30s", "6h"), booleans and text, each
// named by its yaml tag. A number must be above zero unless its field is
// tagged min:"0"; a max:"…" tag bounds it from above. A struct with a
// Check() error method is checked as a whole, for what depends on more than
// one value.
package settings

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"blockclaw/internal/paths"
)

// FileName is the settings file in a module's folder in /etc/claw, and in
// the kernel's.
const FileName = paths.SettingsFile

// File is a module's settings, read from its file.
type File[T any] struct {
	path     string
	defaults T
	logger   *slog.Logger

	mu sync.Mutex
	// read is the content last read, nil before the first read and when
	// the file is missing; current the settings in force.
	read    []byte
	missing bool
	current T
	// problem is what is wrong with the file as it is now; nil when it
	// was used.
	problem error
}

// Open returns the settings at path over defaults. An empty path means the
// defaults alone, for a module opened without a host. A nil logger logs
// nothing.
func Open[T any](path string, defaults T, logger *slog.Logger) *File[T] {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	f := &File[T]{path: path, defaults: defaults, logger: logger, current: defaults}
	f.Get()
	return f
}

// Get returns the settings in force, reading the file again first if it
// changed. Reading a small file is cheap enough to do on every use, and it
// is exact: no change goes unseen because of a clock's resolution.
func (f *File[T]) Get() T {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.path == "" {
		return f.current
	}
	data, err := os.ReadFile(f.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if !f.missing {
			f.missing, f.read, f.problem, f.current = true, nil, nil, f.defaults
		}
		return f.current
	case err != nil:
		// Unreadable is not missing: the owner meant something, so the
		// last good settings stay.
		f.setProblem(err)
		return f.current
	case !f.missing && f.read != nil && bytes.Equal(data, f.read):
		return f.current
	}
	f.missing, f.read = false, data
	value, _, err := Decode(data, f.defaults)
	if err != nil {
		f.setProblem(err)
		return f.current
	}
	if f.problem != nil {
		f.logger.Info("settings fixed and read again", "file", f.path)
	}
	f.current, f.problem = value, nil
	return f.current
}

func (f *File[T]) setProblem(err error) {
	if f.problem == nil || f.problem.Error() != err.Error() {
		f.logger.Error("settings file not used; the last good settings stay in force", "file", f.path, "error", err)
	}
	f.problem = err
}

// Health reports a problem with the file, as a line for claw doctor, or
// nothing when the file is fine or missing.
func (f *File[T]) Health() []string {
	f.Get()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.problem == nil {
		return nil
	}
	return []string{fmt.Sprintf("FAIL  %s is not used, the last good settings stay in force until it is fixed: %v",
		f.path, f.problem)}
}

// Decode reads settings from data over defaults and returns them with the
// keys data set, dotted ("group.key"). Every problem is in the error, one
// per line: an unknown key, a value of the wrong kind or out of range.
func Decode[T any](data []byte, defaults T) (T, []string, error) {
	value := defaults
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return defaults, nil, errors.New(strings.TrimPrefix(err.Error(), "yaml: "))
	}
	d := decoder{}
	if len(document.Content) > 0 && !isNull(document.Content[0]) {
		d.mapping(document.Content[0], reflect.ValueOf(&value).Elem(), "")
	}
	d.check(reflect.ValueOf(value), "")
	if len(d.problems) > 0 {
		return defaults, nil, errors.New(strings.Join(d.problems, "; "))
	}
	return value, d.set, nil
}

// Keys lists every key of a settings struct, dotted, in order.
func Keys(settings any) []string {
	var keys []string
	var walk func(t reflect.Type, prefix string)
	walk = func(t reflect.Type, prefix string) {
		for i := range t.NumField() {
			field := t.Field(i)
			name := key(field)
			if name == "" {
				continue
			}
			if isGroup(field.Type) {
				walk(field.Type, prefix+name+".")
				continue
			}
			keys = append(keys, prefix+name)
		}
	}
	walk(reflect.TypeOf(settings), "")
	return keys
}

// Same reports how a settings file differs from the defaults: a key it
// leaves out, a value that is not the default, a key without a comment, or
// anything Decode refuses. A shipped file must list every key with its
// default and say what it does, so that it is the reference the owner
// edits.
func Same[T any](data []byte, defaults T) error {
	value, set, err := Decode(data, defaults)
	if err != nil {
		return err
	}
	var problems []string
	for _, k := range Keys(defaults) {
		if !slices.Contains(set, k) {
			problems = append(problems, k+" is missing")
		}
	}
	if !reflect.DeepEqual(value, defaults) {
		problems = append(problems, fmt.Sprintf("the values differ from the defaults in code:\n file: %+v\n code: %+v", value, defaults))
	}
	problems = append(problems, uncommented(data)...)
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// uncommented lists the keys of a settings file that have no comment of
// their own, above them or on their line.
func uncommented(data []byte) []string {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil || len(root.Content) == 0 {
		return nil
	}
	var missing []string
	var walk func(node *yaml.Node, prefix string)
	walk = func(node *yaml.Node, prefix string) {
		if node.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			if key.HeadComment == "" && key.LineComment == "" && value.LineComment == "" {
				missing = append(missing, prefix+key.Value+" has no comment")
			}
			walk(value, prefix+key.Value+".")
		}
	}
	walk(root.Content[0], "")
	return missing
}

var durationType = reflect.TypeFor[time.Duration]()

// isGroup reports whether a field holds a group of settings.
func isGroup(t reflect.Type) bool { return t.Kind() == reflect.Struct }

func key(field reflect.StructField) string {
	if !field.IsExported() {
		return ""
	}
	name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
	if name == "-" {
		return ""
	}
	if name == "" {
		return strings.ToLower(field.Name)
	}
	return name
}

func isNull(node *yaml.Node) bool { return node.Kind == yaml.ScalarNode && node.Tag == "!!null" }

type decoder struct {
	problems []string
	set      []string
}

func (d *decoder) fail(node *yaml.Node, format string, args ...any) {
	d.problems = append(d.problems, fmt.Sprintf("line %d: ", node.Line)+fmt.Sprintf(format, args...))
}

// mapping sets the fields of a group from a YAML mapping.
func (d *decoder) mapping(node *yaml.Node, group reflect.Value, prefix string) {
	what := "the file"
	if prefix != "" {
		what = strings.TrimSuffix(prefix, ".")
	}
	if node.Kind != yaml.MappingNode {
		d.fail(node, "%s must be a list of key: value lines", what)
		return
	}
	fields := map[string]int{}
	var names []string
	for i := range group.NumField() {
		if name := key(group.Type().Field(i)); name != "" {
			fields[name] = i
			names = append(names, name)
		}
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		name, value := node.Content[i].Value, node.Content[i+1]
		index, known := fields[name]
		if !known {
			if len(names) == 0 {
				d.fail(node.Content[i], "%s has no setting %q; it has no settings", what, name)
			} else {
				d.fail(node.Content[i], "%s has no setting %q; its settings are %s", what, name, strings.Join(names, ", "))
			}
			continue
		}
		field := group.Field(index)
		if isGroup(field.Type()) {
			if !isNull(value) {
				d.mapping(value, field, prefix+name+".")
			}
			continue
		}
		if value.Kind != yaml.ScalarNode || isNull(value) {
			d.fail(value, "%s%s needs a value", prefix, name)
			continue
		}
		decoded := reflect.New(field.Type())
		if err := value.Decode(decoded.Interface()); err != nil {
			d.fail(value, "%s%s: %q is not %s", prefix, name, value.Value, kind(field.Type()))
			continue
		}
		field.Set(decoded.Elem())
		d.set = append(d.set, prefix+name)
	}
}

func kind(t reflect.Type) string {
	switch {
	case t == durationType:
		return "a duration such as 30s, 10m or 6h"
	case t.Kind() == reflect.Bool:
		return "true or false"
	case t.Kind() == reflect.String:
		return "text"
	case t.Kind() == reflect.Float32 || t.Kind() == reflect.Float64:
		return "a number"
	}
	return "a whole number"
}

// check holds every number to its range and every group to its Check.
func (d *decoder) check(group reflect.Value, prefix string) {
	for i := range group.NumField() {
		field := group.Type().Field(i)
		name := key(field)
		if name == "" {
			continue
		}
		value := group.Field(i)
		if isGroup(field.Type) {
			d.check(value, prefix+name+".")
			continue
		}
		number, ok := asNumber(value)
		if !ok {
			continue
		}
		least := 0.0
		strict := true
		if tag, ok := field.Tag.Lookup("min"); ok {
			least, _ = parseBound(tag, field.Type)
			strict = false
		}
		show := func(n float64) string { return format(n, field.Type) }
		if number < least || (strict && number == least) {
			if strict {
				d.problems = append(d.problems, fmt.Sprintf("%s%s is %s; it must be above zero", prefix, name, show(number)))
			} else {
				d.problems = append(d.problems, fmt.Sprintf("%s%s is %s; it must be at least %s", prefix, name, show(number), show(least)))
			}
		}
		if tag, ok := field.Tag.Lookup("max"); ok {
			if most, _ := parseBound(tag, field.Type); number > most {
				d.problems = append(d.problems, fmt.Sprintf("%s%s is %s; it must be at most %s", prefix, name, show(number), show(most)))
			}
		}
	}
	if checker, ok := group.Interface().(interface{ Check() error }); ok {
		if err := checker.Check(); err != nil {
			label := strings.TrimSuffix(prefix, ".")
			if label != "" {
				label += ": "
			}
			d.problems = append(d.problems, label+err.Error())
		}
	}
}

// asNumber returns a numeric value as a float, durations in nanoseconds.
func asNumber(value reflect.Value) (float64, bool) {
	switch value.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(value.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(value.Uint()), true
	case reflect.Float32, reflect.Float64:
		return value.Float(), true
	}
	return 0, false
}

func parseBound(tag string, t reflect.Type) (float64, error) {
	if t == durationType {
		d, err := time.ParseDuration(tag)
		return float64(d), err
	}
	return strconv.ParseFloat(tag, 64)
}

func format(n float64, t reflect.Type) string {
	if t == durationType {
		return time.Duration(n).String()
	}
	return strconv.FormatFloat(n, 'f', -1, 64)
}
