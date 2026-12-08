package issues

import (
	"context"
)

// Settings are the issue log's limits, from /etc/claw/issues/config.yaml
// over these defaults (package settings). The file etc/issues/config.yaml
// lists them with what each does.
type Settings struct {
	// Stored bounds what one issue keeps: it is read in digests and
	// exports many times, and one noisy report must not dominate them.
	Stored struct {
		SummaryChars  int `yaml:"summary_chars"`
		WhereChars    int `yaml:"where_chars"`
		EvidenceLines int `yaml:"evidence_lines"`
		EvidenceChars int `yaml:"evidence_chars"`
		FixChars      int `yaml:"fix_chars"`
		Tasks         int `yaml:"tasks"`
	} `yaml:"stored"`
	// Complaint is an issue filed from a result the owner disliked, or the
	// issue command.
	Complaint struct {
		NoteChars int `yaml:"note_chars"`
		GoalChars int `yaml:"goal_chars"`
	} `yaml:"complaint"`
}

// Defaults are the settings without a file.
func Defaults() Settings {
	var s Settings
	s.Stored.SummaryChars, s.Stored.WhereChars = 200, 80
	s.Stored.EvidenceLines, s.Stored.EvidenceChars = 6, 800
	s.Stored.FixChars, s.Stored.Tasks = 1000, 10
	s.Complaint.NoteChars, s.Complaint.GoalChars = 300, 300
	return s
}

// limits returns the settings in force.
func (l *Log) limits() Settings {
	return l.config.Get()
}

// Health implements contract.HealthReporter: a settings file that is not
// used.
func (l *Log) Health(context.Context) []string {
	return l.config.Health()
}
