package abilities

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// managerName is the built-in ability through which the agent manages
// abilities. It is part of the fixed core and cannot be disabled.
const managerName = "abilities"

// manager exposes the service's management functions as tools. Everything
// it installs is recorded as installed by the agent, and the install
// function it calls can only write below /var/lib/claw: nothing here can
// reach the protected zone.
type manager struct{ service *Service }

func (m *manager) Name() string { return managerName }

func (m *manager) Description() string {
	return "List, install, update and remove abilities (MCPs, skills, plugins) and rebuild boxes"
}

// manageTimeout bounds one call that builds or rebuilds a box: the
// whole recipe runs, and a task has no more time than this anyway.
const manageTimeout = time.Hour

const nameSchema = `{"type":"object","properties":{"name":{"type":"string","description":"The ability's name"}},"required":["name"],"additionalProperties":false}`

func (m *manager) Tools() []contract.Tool {
	return []contract.Tool{
		{
			Name:        "list",
			Description: "List everything installed: name, kind, status (ok, degraded, disabled), source and box.",
			Schema:      json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			Effect:      guard.Read,
		},
		{
			Name:        "info",
			Description: "Show the details of one installed ability, including the parts of a plugin.",
			Schema:      json.RawMessage(nameSchema),
			Effect:      guard.Read,
		},
		{
			Name: "install",
			Description: "Install an ability for good. " +
				"A skill you write is given as text: name, content (its SKILL.md) and files (its other files by relative path, scripts/ made runnable); a skill from elsewhere is a source, a folder with SKILL.md or a loose .md file. Installing one again under the name of a skill you installed replaces it, unless it is pinned. A plugin is a folder with plugin.json in its metadata folder. " +
				"An mcp is a manifest .yaml, npm:package, pypi:package, a git URL (with command and steps), or a command with a name. " +
				"A program or library without a server is an mcp too: a cli manifest naming its programs (a library gets a launcher), with steps that install them. " +
				"An MCP needs a box. " +
				"A server that needs an API key or a login is the owner's, as a protected ability.",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"kind":{"type":"string","enum":["plugin","skill","mcp"],"description":"What the source is"},` +
				`"source":{"type":"string","description":"A path in the workspace, a git URL (url#ref), npm:package[@version] or pypi:package[==version]; leave out for a skill given as content"},` +
				`"content":{"type":"string","description":"For a skill you write: the whole text of its SKILL.md, front matter included; name is required with it"},` +
				`"files":{"type":"object","additionalProperties":{"type":"string"},"description":"For a skill given as content: its other files, path relative to the skill's folder to text, such as {\"scripts/convert.sh\": \"...\", \"references/terms.md\": \"...\"}"},` +
				`"box":{"type":"string","description":"For an mcp: the box to install into. For a skill: the box whose tools it is about, which it joins; leave out for a general skill"},` +
				`"internet":{"type":"boolean","description":"Give a newly created box outside network access"},` +
				`"box_description":{"type":"string","description":"For an mcp that creates a new box: one line on what the box's tools are for, which becomes its tool's description"},` +
				`"name":{"type":"string","description":"For a skill given as content: its name, the same as in its SKILL.md. For an mcp that is not a manifest: the ability name"},` +
				`"description":{"type":"string","description":"For an mcp that is not a manifest: one line on what it does, for its box's catalog"},` +
				`"command":{"type":"string","description":"For an mcp that is not a manifest: the command that starts the server over stdio"},` +
				`"steps":{"type":"string","description":"For an mcp: shell commands, run as root in the box, that install it"}` +
				`},"required":["kind"],"additionalProperties":false}`),
			Effect:  guard.Local,
			Timeout: manageTimeout,
		},
		{Name: "remove", Description: "Uninstall an ability. Its box is rebuilt without it; removing a plugin removes all its parts.", Schema: json.RawMessage(nameSchema), Effect: guard.Local, Timeout: manageTimeout},
		{Name: "enable", Description: "Offer a disabled ability again.", Schema: json.RawMessage(nameSchema), Effect: guard.Local},
		{Name: "disable", Description: "Keep an ability installed but stop offering it. Nothing is rebuilt.", Schema: json.RawMessage(nameSchema), Effect: guard.Local},
		{Name: "update", Description: "Fetch a newer version of an ability and smoke-test it; on failure it stays on its previous version. A skill you wrote has nothing newer to fetch.", Schema: json.RawMessage(nameSchema), Effect: guard.Local, Timeout: manageTimeout},
		{
			Name:        "pin",
			Description: "Lock an ability to its current version, so update skips it and a skill you installed is not replaced, or release it.",
			Schema:      json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"The ability's name"},"pinned":{"type":"boolean","description":"true to pin (the default), false to release"}},"required":["name"],"additionalProperties":false}`),
			Effect:      guard.Local,
		},
		{
			Name:        "rebuild",
			Description: "Recreate a box's instance from its recipe. This also cleans it. Application settings are kept unless reset_state is true.",
			Schema:      json.RawMessage(`{"type":"object","properties":{"box":{"type":"string","description":"The box to rebuild"},"reset_state":{"type":"boolean","description":"Also wipe the box's application settings, for when the problem is bad configuration"}},"required":["box"],"additionalProperties":false}`),
			Effect:      guard.Local,
			Timeout:     manageTimeout,
		},
	}
}

func (m *manager) Call(ctx context.Context, tool string, args json.RawMessage) (contract.Result, error) {
	var request struct {
		Name           string            `json:"name"`
		Kind           string            `json:"kind"`
		Source         string            `json:"source"`
		Box            string            `json:"box"`
		Internet       bool              `json:"internet"`
		BoxDescription string            `json:"box_description"`
		Description    string            `json:"description"`
		Command        string            `json:"command"`
		Steps          string            `json:"steps"`
		Content        string            `json:"content"`
		Files          map[string]string `json:"files"`
		Pinned         *bool             `json:"pinned"`
		ResetState     bool              `json:"reset_state"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &request); err != nil {
			return contract.ErrorResult("the arguments could not be read: " + err.Error()), nil
		}
	}
	s := m.service

	// done turns the outcome of a management function into a result.
	done := func(text string, err error) (contract.Result, error) {
		if err != nil {
			return contract.ErrorResult(err.Error()), nil
		}
		return contract.TextResult(text), nil
	}

	switch tool {
	case "list":
		return contract.TextResult(FormatList(s.List())), nil
	case "info":
		info, err := s.Info(request.Name)
		return done(FormatInfo(info), err)
	case "install":
		existed := map[string]bool{}
		for _, name := range s.BoxNames() {
			existed[name] = true
		}
		report, err := s.Install(ctx, InstallRequest{
			Kind: request.Kind, Source: request.Source, By: store.InstalledByAgent,
			Box: request.Box, Internet: request.Internet, BoxDescription: request.BoxDescription,
			Name: request.Name, Description: request.Description, Command: request.Command, Steps: request.Steps,
			Content: request.Content, Files: request.Files,
		})
		if err != nil {
			return done("", err)
		}
		return done(report.Summary()+"\n\n"+report.howToUse(report.Box != "" && !existed[report.Box]), nil)
	case "remove":
		return done(s.Remove(ctx, request.Name))
	case "enable":
		return done(request.Name+" is enabled.", s.SetEnabled(request.Name, true))
	case "disable":
		return done(request.Name+" is disabled.", s.SetEnabled(request.Name, false))
	case "update":
		return done(s.Update(ctx, request.Name))
	case "pin":
		pinned := request.Pinned == nil || *request.Pinned
		state := "pinned"
		if !pinned {
			state = "no longer pinned"
		}
		return done(request.Name+" is "+state+".", s.SetPinned(request.Name, pinned))
	case "rebuild":
		kept := "its application settings were kept"
		if request.ResetState {
			kept = "its application settings were wiped"
		}
		return done(fmt.Sprintf("The %s box was rebuilt from its recipe; %s.", request.Box, kept),
			s.Rebuild(ctx, request.Box, request.ResetState))
	}
	return contract.ErrorResult(fmt.Sprintf("abilities has no tool named %q", tool)), nil
}

// FormatList renders an ability list as compact lines, for chat (/abilities),
// the command line and the agent alike.
func FormatList(list []Info) string {
	if len(list) == 0 {
		return "Nothing is installed."
	}
	var b strings.Builder
	for _, info := range list {
		fmt.Fprintf(&b, "- %s (%s, %s", info.Name, info.Kind, info.Status)
		if info.Box != "" {
			b.WriteString(", in " + info.Box)
		}
		if info.Source != "" && info.Source != shippedSource {
			b.WriteString(", from " + info.Source)
		}
		if info.Pinned {
			b.WriteString(", pinned")
		}
		b.WriteString(")")
		if info.Description != "" && info.Kind != store.CapPlugin {
			b.WriteString(": " + info.Description)
		}
		if len(info.Parts) > 0 {
			b.WriteString(": " + strings.Join(info.Parts, ", "))
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// FormatInfo renders one ability in full.
func FormatInfo(info Info) string {
	lines := []string{
		"name: " + info.Name,
		"kind: " + info.Kind,
		"status: " + info.Status,
	}
	add := func(label, value string) {
		if value != "" {
			lines = append(lines, label+": "+value)
		}
	}
	add("description", info.Description)
	add("box", info.Box)
	add("source", info.Source)
	add("version", info.Version)
	add("installed by", info.InstalledBy)
	if info.Pinned {
		lines = append(lines, "pinned: yes")
	}
	if info.Uses > 0 {
		lines = append(lines, fmt.Sprintf("successful uses: %d", info.Uses))
	}
	add("parts", strings.Join(info.Parts, ", "))
	return strings.Join(lines, "\n")
}

// Summary lists what is installed, then any box that is degraded or
// being built: the answer to "what can you use right now?".
func (s *Service) Summary() string {
	text := FormatList(s.List())
	for _, unit := range s.HealthReport() {
		switch {
		case unit.Building:
			text += fmt.Sprintf("\n%s is being built from its recipe.", unit.Unit)
		case unit.Degraded:
			text += fmt.Sprintf("\n%s is degraded since %s: %s", unit.Unit, unit.Since.Format("Jan 2 15:04"), textutil.OneLine(unit.Error, 200))
		}
	}
	return text
}

// ListText is the ability list as /abilities and `claw abilities list` show it.
func (s *Service) ListText() string { return FormatList(s.List()) }

// InfoText is one ability in full, as `claw abilities info` shows it.
func (s *Service) InfoText(name string) (string, error) {
	info, err := s.Info(name)
	if err != nil {
		return "", err
	}
	return FormatInfo(info), nil
}

// BoxState is how one box, or a remote server, stands for /status.
type BoxState struct {
	// Name is the box's, or the remote server's.
	Name string
	// Remote is set for a remote server a protected ability names, which
	// is listed only while it is degraded.
	Remote bool
	State  string // one of the Box* states below
	// Since is when its build started, for BoxBuilding.
	Since time.Time
	// Error is the first line of why it is degraded or not ready.
	Error string
	// NextTry is when the supervisor tries a degraded one again, zero
	// when it does not know yet.
	NextTry time.Time
}

// The states a box is listed in.
const (
	BoxReady    = "ready"
	BoxBuilding = "being built"
	BoxDegraded = "degraded"
	BoxNotReady = "not ready"
)

// BoxStates lists every box, sorted by name, then every remote server
// that is degraded.
func (s *Service) BoxStates() []BoxState {
	boxes := s.BoxNames()
	s.mu.RLock()
	defer s.mu.RUnlock()
	firstLine := func(text string) string { return textutil.FirstLine(s.redact(text), 160) }
	var states []BoxState
	for _, name := range boxes {
		box := BoxState{Name: name, State: BoxNotReady}
		state, known := s.health[name]
		switch {
		case known && state.building:
			box.State, box.Since = BoxBuilding, state.buildingSince
		case known && !state.degradedSince.IsZero():
			box.State, box.Error, box.NextTry = BoxDegraded, firstLine(state.lastError), state.nextClimb
		case s.ready[name]:
			box.State = BoxReady
		case known:
			box.Error = firstLine(textutil.Or(state.buildError, state.lastError))
		}
		states = append(states, box)
	}
	for _, unit := range slices.Sorted(maps.Keys(s.health)) {
		state := s.health[unit]
		if strings.HasPrefix(unit, remoteUnitPrefix) && !state.degradedSince.IsZero() {
			states = append(states, BoxState{Name: unitName(unit), Remote: true, State: BoxDegraded,
				Error: firstLine(state.lastError), NextTry: state.nextClimb})
		}
	}
	return states
}

// StatusText lists every box, one line each, and any remote server that
// is degraded: the ability system's part of the answer to /status.
func (s *Service) StatusText() string {
	states := s.BoxStates()
	if len(states) == 0 {
		return ""
	}
	lines := []string{"Boxes:"}
	for _, box := range states {
		name := box.Name
		if box.Remote {
			name += " (remote server)"
		}
		line := "- " + name + ": " + box.State
		switch box.State {
		case BoxBuilding:
			line += " since " + box.Since.Format("Jan 2 15:04")
		case BoxDegraded:
			line = "- **" + name + "**: degraded: " + box.Error
			if !box.NextTry.IsZero() {
				line += "; next try at " + box.NextTry.Format("Jan 2 15:04")
			}
		case BoxNotReady:
			if box.Error == "" {
				line += " yet"
			} else {
				line += ": " + box.Error
			}
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
