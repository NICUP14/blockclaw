package issues

import (
	"context"
	"errors"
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
	// List is issues.list.
	List struct {
		Default int `yaml:"default"`
		Most    int `yaml:"most"`
	} `yaml:"list"`
	// Chat is the owner's /issues.
	Chat struct {
		Shown        int `yaml:"shown"`
		SummaryChars int `yaml:"summary_chars"`
	} `yaml:"chat"`
	// Complaint is an issue filed from a result the owner disliked, or the
	// issue command.
	Complaint struct {
		NoteChars int `yaml:"note_chars"`
		GoalChars int `yaml:"goal_chars"`
	} `yaml:"complaint"`
}

// Check holds what depends on more than one value.
func (s Settings) Check() error {
	if s.List.Default > s.List.Most {
		return errors.New("list.default is more than list.most")
	}
	return nil
}

// Defaults are the settings without a file.
func Defaults() Settings {
	var s Settings
	s.Stored.SummaryChars, s.Stored.WhereChars = 200, 80
	s.Stored.EvidenceLines, s.Stored.EvidenceChars = 6, 800
	s.Stored.FixChars, s.Stored.Tasks = 1000, 10
	s.List.Default, s.List.Most = 20, 100
	s.Chat.Shown, s.Chat.SummaryChars = 15, 140
	s.Complaint.NoteChars, s.Complaint.GoalChars = 300, 300
	return s
}

// limits returns the settings in force.
func (l *Log) limits() Settings {
	if l.config == nil {
		return Defaults()
	}
	return l.config.Get()
}

// Health implements contract.HealthReporter: a settings file that is not
// used.
func (l *Log) Health(context.Context) []string {
	if l.config == nil {
		return nil
	}
	return l.config.Health()
}
