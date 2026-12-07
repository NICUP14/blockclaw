package issues

import (
	"strings"
	"testing"
)

func TestNormalise(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{"the example from the plan",
			"timeout after 61.2s calling browser.open (task 4812)",
			"timeout after <duration> calling browser.open (task <n>)"},
		{"case and whitespace",
			"  Connection\tREFUSED\r\n\n  by   peer ",
			"connection refused by peer"},

		// Numbers.
		{"integers, decimals and lists of numbers",
			"got 3 of 12 rows, 1,234.50 EUR, pages 1,2,3",
			"got <n> of <n> rows, <n> eur, pages <n>"},
		{"line and column",
			"plan.go:128:14: undefined: x",
			"plan.go:<n>:<n>: undefined: x"},
		{"digits inside a name",
			"sha256 mismatch for layer3",
			"sha<n> mismatch for layer<n>"},
		{"a named status code is the error itself",
			"server replied with status 404 after 3 attempts",
			"server replied with status 404 after <n> attempts"},
		{"more named codes",
			"exit status 137; http 502; code=-32601; errno 13; signal: 9; status code 429",
			"exit status 137; http 502; code=-32601; errno 13; signal: 9; status code 429"},
		{"a long number after a code word is an id, not a code",
			"confirmation code 48121234 rejected",
			"confirmation code <n> rejected"},

		// Durations and times.
		{"go durations in any unit",
			"waited 1m30s, then 250ms, then 1.5h, then 800µs",
			"waited <duration>, then <duration>, then <duration>, then <duration>"},
		{"written durations",
			"retry in 30 seconds, gave up after 5 min and 2 hours",
			"retry in <duration>, gave up after <duration> and <duration>"},
		{"units that are not durations stay",
			"file is 5mb, wall is 3mm, got 2 messages",
			"file is <n>mb, wall is <n>mm, got <n> messages"},
		{"timestamps",
			"2026-11-29T10:04:05.123Z worker died; restarted 2026-11-30 08:00:01 +05:30; log of 2026/11/29 at 23:59:59",
			"<time> worker died; restarted <time> +<n>:<n>; log of <time> at <time>"},
		{"a timestamp with an attached offset",
			"at 2026-11-29T10:04:05+05:30 exactly",
			"at <time> exactly"},

		// Identifiers.
		{"uuids",
			"instance 550e8400-e29b-41d4-a716-446655440000 is gone",
			"instance <id> is gone"},
		{"hex ids and addresses",
			"commit a1b2c3d, container 4f5e6d7c8b9a, at 0xc000123abc",
			"commit <id>, container <id>, at <id>"},
		{"long generated tokens",
			"request req_011cuzv5j8hs2nk7q9wxyzab failed",
			"request req_<id> failed"},
		{"words that only look like hex stay",
			"deadbeef facade defaced the cafe, base64 decoded, utf8 ok",
			"deadbeef facade defaced the cafe, base<n> decoded, utf<n> ok"},

		// Quoted strings.
		{"double, single and back quotes",
			"unknown layer \"Paredes exteriores\", expected 'walls' or `slabs`",
			"unknown layer <str>, expected <str> or <str>"},
		{"escaped quotes inside a string",
			`parsing "say \"hi\" twice": invalid syntax`,
			"parsing <str>: invalid syntax"},
		{"apostrophes are not quotes",
			"can't open the file, it doesn't exist and won't be created",
			"can't open the file, it doesn't exist and won't be created"},
		{"apostrophes next to a real quoted value",
			"can't find 'plan.dxf', it doesn't exist",
			"can't find <str>, it doesn't exist"},

		// URLs.
		{"query string and fragment",
			"GET https://api.example.com/v2/items?id=991&token=abc#top failed",
			"get https://api.example.com/*/items?<query> failed"},
		{"ids in the path, punctuation after the URL",
			"see https://portal.example.org/expediente/48213/documentos.",
			"see https://portal.example.org/expediente/*/documentos."},
		{"a quoted URL keeps its endpoint, as in Go's http errors",
			`Get "https://api.example.com/v1/quotes?symbol=X": context deadline exceeded`,
			"get https://api.example.com/*/quotes?<query>: context deadline exceeded"},
		{"host and port",
			"dial tcp: connect to http://127.0.0.1:8931/mcp refused",
			"dial tcp: connect to http://<n>:<n>/mcp refused"},

		// Paths.
		{"task folders and numbered files",
			"open /home/claw/.claw/tasks/4812/out/plan-3.dxf: no such file or directory",
			"open /home/claw/.claw/tasks/*/out/*.dxf: no such file or directory"},
		{"temporary names and versions",
			"cannot write /tmp/go-build3948571/b001/exe/main in /usr/lib/python3.12/site-packages",
			"cannot write /tmp/*/*/exe/* in /usr/lib/*/*"},
		{"a file name below a variable folder is variable too",
			"cannot convert /home/claw/.claw/tasks/12/in/offer.pdf",
			"cannot convert /home/claw/.claw/tasks/*/in/*.pdf"},
		{"a quoted path is still a path",
			`stat "/var/lib/claw/db/core.db-wal2": permission denied`,
			"stat /var/lib/claw/db/*: permission denied"},
		{"a path without variable parts is kept",
			"exec /usr/bin/pdftotext: not found",
			"exec /usr/bin/pdftotext: not found"},
		{"slashes that are not paths",
			"read/write error and/or n/a for application/json at 3/4",
			"read/write error and/or n/a for application/json at <n>/<n>"},
		{"relative paths keep their names",
			"internal/store/db.go:42: locked",
			"internal/store/db.go:<n>: locked"},
	}
	for _, c := range cases {
		if got := normalise(c.text); got != c.want {
			t.Errorf("%s:\n normalise(%q)\n  = %q\n want %q", c.name, c.text, got, c.want)
		}
	}
}

func TestNormaliseIsStable(t *testing.T) {
	// What normalise produced must not change when normalised again:
	// placeholders are not themselves variable.
	for _, text := range []string{
		"timeout after 61.2s calling browser.open (task 4812)",
		`Get "https://api.example.com/v1/quotes?symbol=X": context deadline exceeded`,
		"open /home/claw/.claw/tasks/4812/out/plan-3.dxf at 2026-11-29T10:04:05Z by 550e8400-e29b-41d4-a716-446655440000",
		"unknown layer \"x\" with status 404 and 0xff\x00",
	} {
		once := normalise(text)
		if twice := normalise(once); twice != once {
			t.Errorf("normalise is not stable for %q:\n once  %q\n twice %q", text, once, twice)
		}
	}
}

func TestFingerprint(t *testing.T) {
	same := [][2]string{
		{"timeout after 61.2s calling browser.open (task 4812)", "timeout after 59.8s calling browser.open (task 4901)"},
		{"timeout after 1m30s calling browser.open (task 1)", "Timeout after 45s  calling browser.open (task 99999)"},
		{`open "/tmp/a1/x.pdf": no such file`, `open "/tmp/b22/y7.pdf": no such file`},
		{"GET https://x.example.org/api/items/12?page=2 returned status 500", "GET https://x.example.org/api/items/977?page=31&q=a returned status 500"},
		{"2026-11-29 10:00:00 worker 3 crashed", "2026-12-01 23:11:54 worker 12 crashed"},
		// Beyond a few hundred characters the text no longer matters: that
		// is where long messages get cut.
		{strings.Repeat("the same long preamble ", 30) + "tail one", strings.Repeat("the same long preamble ", 30) + "another tail"},
	}
	for _, pair := range same {
		if Fingerprint("timeout", "browser", pair[0]) != Fingerprint("timeout", "browser", pair[1]) {
			t.Errorf("different fingerprints for the same problem:\n %q -> %q\n %q -> %q", pair[0], normalise(pair[0]), pair[1], normalise(pair[1]))
		}
	}

	different := [][2]string{
		{"timeout after 61.2s calling browser.open (task 4812)", "timeout after 61.2s calling browser.click (task 4812)"},
		{"server replied with status 404", "server replied with status 503"},
		{"exit status 1", "exit status 137"},
		{"GET https://x.example.org/api/items/12 failed", "GET https://y.example.org/api/items/12 failed"},
		{"GET https://x.example.org/api/items/12 failed", "GET https://x.example.org/api/orders/12 failed"},
		{"cannot convert /tmp/a1/x.pdf", "cannot convert /tmp/a1/x.docx"},
		{"connection refused", "connection reset"},
	}
	for _, pair := range different {
		if Fingerprint("timeout", "browser", pair[0]) == Fingerprint("timeout", "browser", pair[1]) {
			t.Errorf("one fingerprint for two problems: %q and %q both normalise to %q", pair[0], pair[1], normalise(pair[0]))
		}
	}

	base := Fingerprint("timeout", "browser", "x")
	if Fingerprint("tool-failure", "browser", "x") == base || Fingerprint("timeout", "mail", "x") == base {
		t.Error("kind and location must be part of the fingerprint")
	}
	if Fingerprint("timeout", " Browser ", "x") != base {
		t.Error("the location must be compared without regard to case and surrounding space")
	}
	// The fields are kept apart: text cannot spill from one into the next.
	if Fingerprint("timeout", "a", "b c") == Fingerprint("timeout", "a b", "c") {
		t.Error("where and text run together in the fingerprint")
	}
	if len(base) != 32 || strings.Trim(base, "0123456789abcdef") != "" {
		t.Errorf("Fingerprint = %q, want 32 hex characters", base)
	}
}
