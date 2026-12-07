package toolcall

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestDecode(t *testing.T) {
	type arguments struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	var args arguments
	if err := Decode(json.RawMessage(`{"query": "oak", "limit": 3}`), &args); err != nil || args != (arguments{"oak", 3}) {
		t.Errorf("Decode = %+v, %v", args, err)
	}
	// No arguments at all is how a tool without required ones may be called.
	for _, empty := range []json.RawMessage{nil, {}} {
		var none arguments
		if err := Decode(empty, &none); err != nil || none != (arguments{}) {
			t.Errorf("Decode(%q) = %+v, %v", empty, none, err)
		}
	}
	for _, bad := range []string{`{"query": 5}`, `{"query": "oak"`, `[]`, `"text"`} {
		var problem Problem
		if err := Decode(json.RawMessage(bad), &args); !errors.As(err, &problem) {
			t.Errorf("Decode(%s) err = %v, want a Problem the model can correct", bad, err)
		}
	}
}

func TestResult(t *testing.T) {
	result, err := Result("found it", nil)
	if err != nil || result.IsError || result.Text() != "found it" {
		t.Errorf("success = %+v, %v", result, err)
	}

	// A problem, even wrapped, is the model's to act on.
	result, err = Result("", fmt.Errorf("reading: %w", Problemf("no note %q", "x")))
	if err != nil || !result.IsError || result.Text() != `no note "x"` {
		t.Errorf("problem = %+v, %v", result, err)
	}

	// Anything else means the ability is broken.
	broken := errors.New("database is locked")
	if result, err = Result("partial", broken); !errors.Is(err, broken) || len(result.Blocks) != 0 {
		t.Errorf("broken = %+v, %v", result, err)
	}
}

func TestPluralWritesTheNounForTheCount(t *testing.T) {
	for _, c := range []struct {
		count int
		noun  string
		want  string
	}{
		{1, "entry", "1 entry"},
		{2, "entry", "2 entries"},
		{3, "day", "3 days"},
		{0, "section", "0 sections"},
		{2, "heading level", "2 heading levels"},
	} {
		if got := Plural(c.count, c.noun); got != c.want {
			t.Errorf("Plural(%d, %q) = %q, want %q", c.count, c.noun, got, c.want)
		}
	}
}
