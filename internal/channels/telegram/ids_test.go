package telegram

import (
	"testing"

	"blockclaw/internal/chat"
)

func TestPlaceIDs(t *testing.T) {
	cases := []struct {
		id    string
		place place
	}{
		{"1000", place{ChatID: 1000}},
		{"-100500", place{ChatID: -100500}},
		{"-100500:7", place{ChatID: -100500, ThreadID: 7}},
		{"1000:3", place{ChatID: 1000, ThreadID: 3}},
	}
	for _, c := range cases {
		if got := formatPlace(c.place); got != c.id {
			t.Errorf("formatPlace(%+v) = %q, want %q", c.place, got, c.id)
		}
		got, err := parsePlace(c.id)
		if err != nil || got != c.place {
			t.Errorf("parsePlace(%q) = %+v, %v; want %+v", c.id, got, err, c.place)
		}
	}
}

func TestParsePlaceRejectsWhatItDidNotMake(t *testing.T) {
	for _, id := range []string{"", "0", "inbox", "12:", ":7", "12:0", "12:-3", "12:x", "1:2:3", " 12", "1.5"} {
		if got, err := parsePlace(id); err == nil {
			t.Errorf("parsePlace(%q) = %+v, want an error", id, got)
		}
	}
}

func TestRefs(t *testing.T) {
	cases := []struct {
		ref               chat.Ref
		chatID, messageID int64
	}{
		{"1000:42", 1000, 42},
		{"-100500:9001", -100500, 9001},
	}
	for _, c := range cases {
		if got := formatRef(c.chatID, c.messageID); got != c.ref {
			t.Errorf("formatRef(%d, %d) = %q, want %q", c.chatID, c.messageID, got, c.ref)
		}
		chatID, messageID, err := parseRef(c.ref)
		if err != nil || chatID != c.chatID || messageID != c.messageID {
			t.Errorf("parseRef(%q) = %d, %d, %v; want %d, %d", c.ref, chatID, messageID, err, c.chatID, c.messageID)
		}
	}
}

func TestParseRefRejectsWhatItDidNotMake(t *testing.T) {
	for _, ref := range []chat.Ref{"", "42", "1000:", ":42", "0:42", "1000:0", "1000:-1", "a:b", "1:2:3"} {
		if chatID, messageID, err := parseRef(ref); err == nil {
			t.Errorf("parseRef(%q) = %d, %d, want an error", ref, chatID, messageID)
		}
	}
}
