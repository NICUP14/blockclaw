package system

// Settings are the system module's settings, from
// /etc/claw/system/config.yaml over these defaults (package settings). It
// has none now: what its tools return is bounded only by the call and the
// task's input guard. The file stays, as every module's does.
type Settings struct{}

// Defaults are the settings without a file.
func Defaults() Settings { return Settings{} }

// SettingsHealth reports a settings file that is not used, for Claw
// doctor.
func (s *System) SettingsHealth() []string {
	return s.config.Health()
}
