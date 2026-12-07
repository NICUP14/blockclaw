package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/url"
	"sort"
	"strings"
)

// minRedactLength keeps very short values from being scrubbed: replacing
// every "ab" in tool output would destroy it without protecting anything.
const minRedactLength = 6

// Redactor removes secret values from text. The zero value redacts nothing.
type Redactor struct {
	replacer *strings.Replacer
}

// Redactor returns a redactor for every secret in the store, a login's
// user name and password included, switched off or not.
//
// Besides the value itself it catches the encodings a credential commonly
// shows up in when a tool echoes it: URL-escaped (query and path), escaped
// in a JSON string, and base64, padded or not, in either alphabet, also
// when the value is part of a longer encoded text such as "user:value" in
// a Basic Authorization header.
func (s *Store) Redactor() *Redactor {
	type pair struct{ needle, label string }
	var pairs []pair
	for name, secret := range s.secrets {
		// A login's user name goes too: together with the place, it is
		// half of what someone would need.
		for ref, value := range map[Ref]string{
			{Name: name}: secret.Value, {Name: name, Part: PartUser}: secret.User, {Name: name, Part: PartPassword}: secret.Password,
		} {
			if len(value) < minRedactLength {
				continue
			}
			label := "[secret:" + ref.String() + "]"
			for _, form := range encodedForms(value) {
				pairs = append(pairs, pair{form, label})
			}
		}
	}
	if len(pairs) == 0 {
		return &Redactor{}
	}
	// Longest first, so a secret that contains another is replaced whole.
	sort.Slice(pairs, func(i, j int) bool {
		if len(pairs[i].needle) != len(pairs[j].needle) {
			return len(pairs[i].needle) > len(pairs[j].needle)
		}
		return pairs[i].needle < pairs[j].needle
	})
	args := make([]string, 0, 2*len(pairs))
	for _, p := range pairs {
		args = append(args, p.needle, p.label)
	}
	return &Redactor{replacer: strings.NewReplacer(args...)}
}

// minEmbeddedLength is the shortest piece of base64 searched for when the
// value sits inside a longer encoded text: shorter pieces would match
// ordinary text by chance.
const minEmbeddedLength = 8

// encodedForms lists the ways value may be written, each once.
func encodedForms(value string) []string {
	raw := []byte(value)
	forms := []string{
		value,
		url.QueryEscape(value),
		url.PathEscape(value),
		jsonEscaped(value, true),
		jsonEscaped(value, false),
	}
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		forms = append(forms, encoding.EncodeToString(raw), encoding.WithPadding(base64.NoPadding).EncodeToString(raw))
		// Inside a longer encoded text the value starts at one of three
		// offsets within a group of three bytes, and only the groups made
		// of the value's bytes alone encode the same whatever surrounds
		// them. skip is how many of its bytes share a group with what
		// comes before it.
		for skip := 0; skip < 3; skip++ {
			whole := (len(raw) - skip) / 3 * 3
			if whole <= 0 {
				continue
			}
			if piece := encoding.EncodeToString(raw[skip : skip+whole]); len(piece) >= minEmbeddedLength {
				forms = append(forms, piece)
			}
		}
	}
	seen := map[string]bool{}
	unique := forms[:0]
	for _, form := range forms {
		if form != "" && !seen[form] {
			seen[form] = true
			unique = append(unique, form)
		}
	}
	return unique
}

// jsonEscaped is value as it appears inside a JSON string, with or without
// the escaping of <, > and & that Go and some other encoders apply.
func jsonEscaped(value string, escapeHTML bool) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(escapeHTML)
	if encoder.Encode(value) != nil {
		return ""
	}
	encoded := strings.TrimSuffix(buffer.String(), "\n")
	return encoded[1 : len(encoded)-1] // without the quotes
}

// Redact returns text with every secret value replaced by [secret:name].
func (r *Redactor) Redact(text string) string {
	if r == nil || r.replacer == nil {
		return text
	}
	return r.replacer.Replace(text)
}

// Handler wraps a log handler so that no record can carry a secret.
func (r *Redactor) Handler(next slog.Handler) slog.Handler {
	return &redactingHandler{next: next, redactor: r}
}

type redactingHandler struct {
	next     slog.Handler
	redactor *Redactor
}

func (h *redactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *redactingHandler) Handle(ctx context.Context, record slog.Record) error {
	clean := slog.NewRecord(record.Time, record.Level, h.redactor.Redact(record.Message), record.PC)
	record.Attrs(func(attr slog.Attr) bool {
		clean.AddAttrs(h.redactAttr(attr))
		return true
	})
	return h.next.Handle(ctx, clean)
}

func (h *redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clean := make([]slog.Attr, len(attrs))
	for i, attr := range attrs {
		clean[i] = h.redactAttr(attr)
	}
	return &redactingHandler{next: h.next.WithAttrs(clean), redactor: h.redactor}
}

func (h *redactingHandler) WithGroup(name string) slog.Handler {
	return &redactingHandler{next: h.next.WithGroup(name), redactor: h.redactor}
}

// redactAttr scrubs one attribute. Every value is rendered to text first:
// an error or a struct can carry a secret just as well as a string can.
func (h *redactingHandler) redactAttr(attr slog.Attr) slog.Attr {
	value := attr.Value.Resolve()
	switch value.Kind() {
	case slog.KindGroup:
		group := value.Group()
		clean := make([]any, len(group))
		for i, member := range group {
			clean[i] = h.redactAttr(member)
		}
		return slog.Group(attr.Key, clean...)
	case slog.KindBool, slog.KindInt64, slog.KindUint64, slog.KindFloat64, slog.KindDuration, slog.KindTime:
		return attr
	default:
		return slog.String(attr.Key, h.redactor.Redact(value.String()))
	}
}
