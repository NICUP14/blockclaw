package library

import (
	"context"
	"time"
)

// Settings are the library's limits, from /etc/claw/library/config.yaml
// over these defaults (package settings). The file etc/library/config.yaml
// lists them with what each does.
type Settings struct {
	Documents struct {
		// RemovedKept is how long a removed document waits to be put back.
		RemovedKept time.Duration `yaml:"removed_kept"`
	} `yaml:"documents"`
	Search struct {
		// HeadingWeight is how much more a word in a heading counts than
		// one in the text.
		HeadingWeight float64 `yaml:"heading_weight"`
	} `yaml:"search"`
}

// Defaults are the settings without a file.
func Defaults() Settings {
	var s Settings
	s.Documents.RemovedKept = 30 * 24 * time.Hour
	s.Search.HeadingWeight = 4
	return s
}

// limits returns the settings in force.
func (l *Library) limits() Settings {
	return l.config.Get()
}

// Health implements contract.HealthReporter: a settings file that is not
// used.
func (l *Library) Health(context.Context) []string {
	return l.config.Health()
}
