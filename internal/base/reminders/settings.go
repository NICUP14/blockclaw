package reminders

import (
	"context"
	"fmt"
	"time"
)

// Settings are the reminders' timings and limits, from
// /etc/claw/reminders/config.yaml over these defaults (package
// settings). The file etc/reminders/config.yaml lists them with what each
// does.
type Settings struct {
	Say struct {
		// Every is how often due reminders are looked for. Reminders are
		// set to the minute, so half a minute is enough.
		Every time.Duration `yaml:"every" max:"1h"`
		// AgainAfter is how long a said reminder may stay unanswered
		// before it is said once more.
		AgainAfter time.Duration `yaml:"again_after"`
		// LateAfter is how far past its time a reminder must be to be
		// called late, which happens when the machine was off.
		LateAfter time.Duration `yaml:"late_after"`
	} `yaml:"say"`
	Ahead struct {
		// Tasks is how many days ahead every task is told about, and
		// reminders.list looks without a number of days.
		Tasks int `yaml:"tasks" max:"366"`
		// Overview is how many days ahead /reminders looks.
		Overview int `yaml:"overview" max:"366"`
	} `yaml:"ahead"`
	// MorningHour is when "tomorrow" and a date without a time ring.
	MorningHour int `yaml:"morning_hour" min:"0" max:"23"`
	// TextChars keeps a reminder a line, not a document.
	TextChars int `yaml:"text_chars"`
	// Later is the snooze a reminder said offers as a reply.
	Later time.Duration `yaml:"later" min:"1m"`
}

// Defaults are the settings without a file.
func Defaults() Settings {
	var s Settings
	s.Say.Every, s.Say.AgainAfter, s.Say.LateAfter = 30*time.Second, time.Hour, 10*time.Minute
	s.Ahead.Tasks, s.Ahead.Overview = 7, 30
	s.MorningHour, s.TextChars, s.Later = 9, 300, time.Hour
	return s
}

// limits returns the settings in force.
func (r *Reminders) limits() Settings {
	if r.config == nil {
		return Defaults()
	}
	return r.config.Get()
}

// Health implements contract.HealthReporter: a settings file that is not
// used.
func (r *Reminders) Health(context.Context) []string {
	if r.config == nil {
		return nil
	}
	return r.config.Health()
}

// laterLabel is the snooze reply: "Snooze 1 hour", "Snooze 30 minutes".
func laterLabel(later time.Duration) string {
	minutes := int(later / time.Minute)
	switch {
	case minutes == 60:
		return "Snooze 1 hour"
	case minutes%60 == 0:
		return fmt.Sprintf("Snooze %d hours", minutes/60)
	case minutes == 1:
		return "Snooze 1 minute"
	}
	return fmt.Sprintf("Snooze %d minutes", minutes)
}
