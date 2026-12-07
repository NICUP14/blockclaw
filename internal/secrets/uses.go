package secrets

import "strings"

// Uses says, by secret name, where each secret is used today: the
// gateway's configuration, config.yaml and the protected abilities. A hint
// to set a missing secret takes its targets from it, and so does a bare
// value (see bare).
type Uses map[string][]Target

// Add records that name is used at target.
func (u Uses) Add(name string, target Target) {
	if name != "" {
		u[name] = addTarget(u[name], target)
	}
}

// SetCommand is the command that sets name with the targets it is used at
// today, for a hint to the owner. A secret used nowhere gets a target
// placeholder the owner fills in.
func (u Uses) SetCommand(name string) string {
	return SetCommand(name, KindSecret, u[name]...)
}

// SetCommand is the command that sets name, of this kind, with these
// targets, each quoted when it holds a space; with none it says where one
// goes.
func SetCommand(name string, kind Kind, targets ...Target) string {
	command := "sudo claw secret set " + name
	if kind == KindLogin {
		command += " --login"
	}
	if len(targets) == 0 {
		return command + " --target <where it may go>"
	}
	for _, target := range targets {
		text := target.String()
		if strings.ContainsAny(text, " '") {
			text = "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
		}
		command += " --target " + text
	}
	return command
}

// bare turns a file that holds only a value, not a sealed document, into
// a secret: its targets are where it is used today. Such a file is what a
// local run outside systemd is given (docs/development.md). A secret used
// nowhere gets no target, so it is filled in nowhere.
func bare(name, raw string, uses Uses) Secret {
	secret := Secret{Name: name, Kind: KindSecret,
		// A value typed at a prompt or piped from echo ends in a newline
		// that is never part of the secret.
		Value: strings.TrimRight(raw, "\r\n")}
	for _, target := range uses[name] {
		secret.Targets = addTarget(secret.Targets, target)
	}
	return secret
}
