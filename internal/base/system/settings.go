package system

import (
	"time"
)

// Settings are the system module's limits, from
// /etc/claw/system/config.yaml over these defaults (package settings).
// The file etc/system/config.yaml lists them with what each does.
type Settings struct {
	// Window is how far back tasks and audit look when the call does not
	// say.
	Window time.Duration `yaml:"window"`
	// Default is how many entries they return when the call does not say,
	// and Most the most they return whatever it says.
	Default int `yaml:"default"`
	Most    int `yaml:"most"`
	// GoalChars and OutcomeChars bound a task's request and its outcome,
	// or a call's reason or error, on its line.
	GoalChars    int `yaml:"goal_chars"`
	OutcomeChars int `yaml:"outcome_chars"`
}

// Check holds what depends on more than one value.
func (s Settings) Check() error {
	if s.Default > s.Most {
		return errDefaultAboveMost
	}
	return nil
}

// Defaults are the settings without a file.
func Defaults() Settings {
	return Settings{Window: 24 * time.Hour, Default: 30, Most: 200, GoalChars: 100, OutcomeChars: 160}
}

// limits returns the settings in force.
func (s *System) limits() Settings {
	if s.config == nil {
		return Defaults()
	}
	return s.config.Get()
}

// SettingsHealth reports a settings file that is not used, for Claw
// doctor.
func (s *System) SettingsHealth() []string {
	if s.config == nil {
		return nil
	}
	return s.config.Health()
}
