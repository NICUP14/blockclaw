package library

import (
	"context"
	"errors"
	"time"
)

// Settings are the library's limits, from /etc/claw/library/config.yaml
// over these defaults (package settings). The file etc/library/config.yaml
// lists them with what each does.
type Settings struct {
	Documents struct {
		// MostMB bounds the markdown of one document, in MiB: splitting
		// holds the text in memory; a long specification reaches a few MB.
		MostMB int `yaml:"most_mb"`
		// SectionChars is the most text one section holds: what read
		// returns at once.
		SectionChars int `yaml:"section_chars" min:"500"`
		// HeadingChars bounds a section's title. Converters sometimes
		// turn a whole paragraph into a heading.
		HeadingChars int `yaml:"heading_chars" min:"10"`
		// RemovedKept is how long a removed document waits to be put back.
		RemovedKept time.Duration `yaml:"removed_kept"`
	} `yaml:"documents"`
	Search struct {
		Default int `yaml:"default"`
		Most    int `yaml:"most"`
		// SnippetChars is how much of a section a result shows.
		SnippetChars int `yaml:"snippet_chars" min:"20"`
		// HeadingWeight is how much more a word in a heading counts than
		// one in the text.
		HeadingWeight float64 `yaml:"heading_weight"`
	} `yaml:"search"`
	Outline struct {
		// Headings is how many headings an outline shows in full; a
		// longer one shows only its top levels.
		Headings int `yaml:"headings"`
		Levels   int `yaml:"levels" max:"6"`
	} `yaml:"outline"`
	// NamesListed bounds the document names an answer quotes.
	NamesListed int `yaml:"names_listed"`
}

// Check holds what depends on more than one value.
func (s Settings) Check() error {
	if s.Search.Default > s.Search.Most {
		return errors.New("search.default is more than search.most")
	}
	return nil
}

// Defaults are the settings without a file.
func Defaults() Settings {
	var s Settings
	s.Documents.MostMB, s.Documents.SectionChars, s.Documents.HeadingChars = 64, 6000, 120
	s.Documents.RemovedKept = 30 * 24 * time.Hour
	s.Search.Default, s.Search.Most, s.Search.SnippetChars, s.Search.HeadingWeight = 5, 20, 200, 4
	s.Outline.Headings, s.Outline.Levels = 200, 2
	s.NamesListed = 20
	return s
}

// mostBytes is the most markdown one document may have.
func (s Settings) mostBytes() int64 { return int64(s.Documents.MostMB) << 20 }

// limits returns the settings in force.
func (l *Library) limits() Settings {
	if l.config == nil {
		return Defaults()
	}
	return l.config.Get()
}

// Health implements contract.HealthReporter: a settings file that is not
// used.
func (l *Library) Health(context.Context) []string {
	if l.config == nil {
		return nil
	}
	return l.config.Health()
}
