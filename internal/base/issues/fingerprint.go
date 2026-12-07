package issues

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"blockclaw/internal/textutil"
)

// fingerprintChars is how much of the normalised text identifies a problem.
// The start of an error says what failed; the tail is where a long message
// gets cut, and the cut must not make two occurrences look different.
const fingerprintChars = 400

// Fingerprint identifies a problem: two reports with the same fingerprint
// are occurrences of the same issue.
//
// It is a hash of the kind, the location and the error text after normalise
// has replaced everything that changes from one occurrence to the next, so
// "timeout after 61.2s calling viewer.open (task 4812)" and "timeout after
// 59.8s calling viewer.open (task 4901)" are one issue, while the same
// timeout calling viewer.click is another.
func Fingerprint(kind, where, text string) string {
	identity := strings.Join([]string{
		kind,
		strings.ToLower(strings.TrimSpace(where)),
		textutil.Clip(normalise(text), fingerprintChars),
	}, "\x00")
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:16])
}

// The patterns below run on lower-cased text, in the order of the steps in
// normalise. Each replaces one kind of value that varies between
// occurrences of the same error with a fixed placeholder.
var (
	// scheme://host/path?query#fragment, up to the first space or quote.
	// A "<query>" left by an earlier pass is part of the URL, so that
	// normalising twice changes nothing.
	urlPattern = regexp.MustCompile(`[a-z][a-z0-9+.-]*://(?:[^\s"'<>` + "`" + `]|<query>)+`)

	// Quoted values are data: file names, user input, the offending token.
	doubleQuoted = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"`)
	backQuoted   = regexp.MustCompile("`[^`\n]*`")
	// A single quote counts only when it does not touch a letter on the
	// outside, so the apostrophes in "can't" and "doesn't" open nothing.
	singleQuoted = regexp.MustCompile(`(^|[^a-z0-9])('[^'\n]*')($|[^a-z0-9])`)

	// An absolute path: one or more /segments, not glued to a word (which
	// would make it "and/or" or "application/json") or to another slash.
	absolutePath = regexp.MustCompile(`(^|[^a-z0-9/._*>-])((?:/[^\s/:"'()<>,;*?=]+)+)`)

	uuidPattern = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	hexLiteral  = regexp.MustCompile(`\b0x[0-9a-f]+\b`)

	// 2026-11-29, 2026/11/29 10:00, 2026-11-29t10:00:01.123z, …+05:30.
	dateTime = regexp.MustCompile(`\b\d{4}[-/]\d{2}[-/]\d{2}(?:[t ]\d{2}:\d{2}(?::\d{2})?(?:[.,]\d+)?)?(?:z\b|[+-]\d{2}:?\d{2}\b)?`)
	// 10:00:01 on its own. Two-part times are left to the number rule:
	// "12:34" is as likely a line and column as a time of day.
	clockTime = regexp.MustCompile(`\b\d{2}:\d{2}:\d{2}(?:[.,]\d+)?\b`)

	// Go durations (61.2s, 1m30s, 250ms) and written ones (30 seconds).
	// Without this "1m30s" and "45s" would differ after the number rule.
	goDuration   = regexp.MustCompile(`\b(?:\d+(?:\.\d+)?(?:ns|µs|μs|us|ms|s|m|h))+\b`)
	wordDuration = regexp.MustCompile(`\b\d+(?:\.\d+)?\s?(?:milliseconds?|msecs?|seconds?|secs?|minutes?|mins?|hours?|hrs?|days?)\b`)

	// Candidates for generated ids; looksGenerated decides.
	alphanumericRun = regexp.MustCompile(`[a-z0-9]+`)

	// A number, or a number that names the error and must survive: the 404
	// in "status 404" is what tells it from a 503, while the 4812 in
	// "task 4812" is noise.
	numberOrCode = regexp.MustCompile(`\b(?:status|http|code|errno|exit|signal)(?: status| code)?[ :=#]*-?\d{1,5}\b|\d+(?:[.,]\d+)*`)
)

// normalise reduces an error text to what stays the same every time the
// same problem occurs. The steps run from the most specific pattern to the
// most general, so that a URL is treated as a URL before its digits are
// treated as numbers.
func normalise(text string) string {
	// NUL marks stretches of text between two steps; see replaceMarked.
	text = strings.ToLower(strings.ReplaceAll(text, "\x00", " "))

	text = urlPattern.ReplaceAllStringFunc(text, normaliseURL)
	text = doubleQuoted.ReplaceAllStringFunc(text, maskQuoted)
	text = backQuoted.ReplaceAllStringFunc(text, maskQuoted)
	text = replaceMarked(singleQuoted.ReplaceAllString(text, "${1}\x00${2}\x00${3}"), maskQuoted)
	text = replaceMarked(absolutePath.ReplaceAllString(text, "${1}\x00${2}\x00"), normalisePath)

	text = uuidPattern.ReplaceAllString(text, "<id>")
	text = hexLiteral.ReplaceAllString(text, "<id>")
	text = dateTime.ReplaceAllString(text, "<time>")
	text = clockTime.ReplaceAllString(text, "<time>")
	text = goDuration.ReplaceAllString(text, "<duration>")
	text = wordDuration.ReplaceAllString(text, "<duration>")
	text = alphanumericRun.ReplaceAllStringFunc(text, func(run string) string {
		if looksGenerated(run) {
			return "<id>"
		}
		return run
	})
	text = numberOrCode.ReplaceAllStringFunc(text, func(match string) string {
		if match[0] >= 'a' && match[0] <= 'z' {
			return match // a named code such as "status 404"
		}
		return "<n>"
	})

	return textutil.Flatten(text)
}

// maskQuoted replaces a quoted value, quotes included, with a placeholder.
// The exception is a quoted URL or absolute path, as in Go's
// `Get "https://host/x": timeout`: which endpoint or file failed is the
// most useful part of the error, so it is only unwrapped and left to the
// URL and path rules.
func maskQuoted(quoted string) string {
	inner := quoted[1 : len(quoted)-1]
	isLocator := strings.HasPrefix(inner, "/") || strings.Contains(inner, "://")
	if isLocator && !strings.ContainsAny(inner, " \t") {
		return inner
	}
	return "<str>"
}

// replaceMarked applies replace to every stretch of text enclosed in NUL
// markers and removes the markers. It stands in for a replacement function
// that can see capture groups, which the regexp package does not offer.
func replaceMarked(text string, replace func(string) string) string {
	pieces := strings.Split(text, "\x00")
	for i := 1; i < len(pieces); i += 2 {
		pieces[i] = replace(pieces[i])
	}
	return strings.Join(pieces, "")
}

// normaliseURL keeps what says which endpoint failed (scheme, host and the
// fixed parts of the path) and drops what belongs to one request: the query
// string and the fragment.
func normaliseURL(url string) string {
	// Punctuation that ends the sentence around the URL is not part of it.
	trimmed := strings.TrimRight(url, ".,;:!)]}")
	trailing := url[len(trimmed):]

	address, _, hasQuery := cutAny(trimmed, "?#")
	schemeEnd := strings.Index(address, "://") + len("://")
	host, urlPath, hasPath := strings.Cut(address[schemeEnd:], "/")
	normalised := address[:schemeEnd] + host
	if hasPath {
		normalised += normaliseSegments("/" + urlPath)
	}
	if hasQuery {
		normalised += "?<query>"
	}
	return normalised + trailing
}

// cutAny is strings.Cut at the first of several separator characters.
func cutAny(text, separators string) (before, after string, found bool) {
	at := strings.IndexAny(text, separators)
	if at < 0 {
		return text, "", false
	}
	return text[:at], text[at+1:], true
}

// normalisePath replaces the variable parts of an absolute file path:
// /home/claw/.claw/tasks/4812/in/offer.pdf becomes
// /home/claw/.claw/tasks/*/in/*.pdf.
//
// Besides the segments normaliseSegments recognises, the file name is taken
// to be variable when it lies below a variable folder: what a task folder
// or a temporary directory holds differs from one occurrence to the next.
func normalisePath(filePath string) string {
	normalised := normaliseSegments(filePath)
	folder, name := path.Split(normalised)
	if strings.Contains(folder, "*") && !strings.HasPrefix(name, "*") {
		return folder + "*" + stableExtension(name)
	}
	return normalised
}

// normaliseSegments replaces the segments of a path that hold a digit: an
// id, a date, a version or a temporary name. The extension is kept when it
// looks like one, because failing on a .dxf and failing on a .pdf are
// different leads.
func normaliseSegments(filePath string) string {
	segments := strings.Split(filePath, "/")
	for i, segment := range segments {
		if strings.ContainsAny(segment, "0123456789") {
			segments[i] = "*" + stableExtension(segment)
		}
	}
	return strings.Join(segments, "/")
}

// stableExtension returns a segment's extension if it is a short run of
// letters, like ".dxf", and "" for things like ".12" or ".ab3xyz".
func stableExtension(segment string) string {
	extension := path.Ext(segment)
	if len(extension) < 2 || len(extension) > 6 {
		return ""
	}
	for _, r := range extension[1:] {
		if r < 'a' || r > 'z' {
			return ""
		}
	}
	return extension
}

// looksGenerated tells an id a machine made up (a commit hash, a container
// id, a request token) from a word. Such ids mix letters and digits and are
// either hexadecimal and at least 7 long, or simply very long. Runs of
// digits alone are left to the number rule.
func looksGenerated(run string) bool {
	hasDigit := strings.ContainsAny(run, "0123456789")
	hasLetter := strings.ContainsAny(run, "abcdefghijklmnopqrstuvwxyz")
	if !hasDigit || !hasLetter {
		return false
	}
	length := utf8.RuneCountInString(run)
	return length >= 20 || (length >= 7 && strings.Trim(run, "0123456789abcdef") == "")
}
