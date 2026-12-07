package abilities

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"blockclaw/internal/guard"
	"blockclaw/internal/secrets"
)

// Manifest describes one MCP ability. The whole format is four fields
// (name, description, transport, effects) plus five optional ones.
//
// A manifest does not say how far it is trusted: its zone follows from the
// folder it lives in.
type Manifest struct {
	Name        string    `yaml:"name"`
	Description string    `yaml:"description"`
	Transport   Transport `yaml:"transport"`
	Effects     Effects   `yaml:"effects"`
	// Exclude lists tools, by name or pattern, that the ability offers
	// but Claw never does: they are not listed, not found and not
	// called. For a tool that would undo the guard, such as one that runs
	// arbitrary code with everything the ability can reach.
	Exclude []string `yaml:"exclude,omitempty"`

	// Timeout overrides the default deadline of a tool call.
	Timeout Duration `yaml:"timeout,omitempty"`
	// Probe names a plain read the supervisor makes instead of a ping,
	// for when a ping would not notice a frozen application.
	Probe *Probe `yaml:"probe,omitempty"`
	// Secrets lists the secrets a protected ability may receive. Only these
	// can be referred to with ${secret:name} in the transport.
	Secrets []string `yaml:"secrets,omitempty"`
	// Box is the box whose instance runs the server. A
	// box manifest's is the folder it lives in, set by the loader.
	// A protected ability names one of root's boxes that allow
	// secrets, or none for a remote server reached over HTTP.
	Box string `yaml:"box,omitempty"`

	// Zone is set by the loader from the manifest's location.
	Zone Zone `yaml:"-"`
	// Path is the file the manifest was read from.
	Path string `yaml:"-"`
}

// Zone is where an ability runs.
type Zone string

const (
	// ZoneProtected abilities are root's, in /etc/claw/abilities,
	// and may hold credentials. Their servers run in a box that
	// allows secrets, or are remote. Only the owner adds them.
	ZoneProtected Zone = "protected"
	// ZoneBox abilities run inside a box instance and never
	// hold a secret.
	ZoneBox Zone = "box"
)

// Transport kinds.
const (
	// TransportHTTP is an MCP server reached over streamable HTTP.
	TransportHTTP = "http"
	// TransportStdio is an MCP server started as a process and spoken to
	// over its standard input and output.
	TransportStdio = "stdio"
	// TransportCLI is not an MCP server at all: it exposes command-line
	// programs installed in a box, one tool per program.
	TransportCLI = "cli"
)

// Transport says how the kernel reaches the ability.
type Transport struct {
	Kind string `yaml:"kind"`

	// URL is the endpoint of an http transport. In a box manifest
	// the host part may be the box's name, which the kernel replaces
	// with the instance's address.
	URL string `yaml:"url,omitempty"`
	// Headers are sent with every request of an http transport.
	Headers map[string]string `yaml:"headers,omitempty"`

	// Command, Args and Env start a stdio server.
	Command string            `yaml:"command,omitempty"`
	Args    []string          `yaml:"args,omitempty"`
	Env     map[string]string `yaml:"env,omitempty"`

	// Commands are the programs a cli transport exposes.
	Commands []string `yaml:"commands,omitempty"`
}

// Effects maps tools to effect classes. Default covers every tool that is
// not listed by name.
type Effects struct {
	Default guard.Effect
	Tools   map[string]guard.Effect
}

// UnmarshalYAML reads the flat form used in manifests:
//
//	effects: {default: read, save_draft: local}
func (e *Effects) UnmarshalYAML(node *yaml.Node) error {
	var flat map[string]string
	if err := node.Decode(&flat); err != nil {
		return err
	}
	e.Tools = map[string]guard.Effect{}
	for tool, value := range flat {
		effect, err := guard.ParseEffect(value)
		if err != nil {
			return fmt.Errorf("line %d: effects.%s: %w", node.Line, tool, err)
		}
		if tool == "default" {
			e.Default = effect
		} else {
			e.Tools[tool] = effect
		}
	}
	return nil
}

// MarshalYAML writes the flat form back, default first.
func (e Effects) MarshalYAML() (any, error) {
	node := &yaml.Node{Kind: yaml.MappingNode}
	add := func(key string, effect guard.Effect) {
		node.Content = append(node.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: key},
			&yaml.Node{Kind: yaml.ScalarNode, Value: string(effect)})
	}
	if e.Default != "" {
		add("default", e.Default)
	}
	tools := make([]string, 0, len(e.Tools))
	for tool := range e.Tools {
		tools = append(tools, tool)
	}
	sort.Strings(tools)
	for _, tool := range tools {
		add(tool, e.Tools[tool])
	}
	return node, nil
}

// For returns the effect of a tool: its own entry, else the manifest's
// default, else fallback (the policy's default for undeclared tools).
func (e Effects) For(tool string, fallback guard.Effect) guard.Effect {
	if effect, ok := e.Tools[tool]; ok {
		return effect
	}
	if e.Default != "" {
		return e.Default
	}
	return fallback
}

// Probe is a harmless tool call used as a health check.
type Probe struct {
	Tool string         `yaml:"tool"`
	Args map[string]any `yaml:"args,omitempty"`
}

// Duration is a time.Duration written as "90s" or "5m".
type Duration time.Duration

// UnmarshalYAML parses the textual form.
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	parsed, err := time.ParseDuration(node.Value)
	if err != nil || parsed <= 0 {
		return fmt.Errorf("line %d: %q is not a positive duration such as 90s or 5m", node.Line, node.Value)
	}
	*d = Duration(parsed)
	return nil
}

// MarshalYAML writes the textual form.
func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

// validName is the shape of ability, box and skill names. They end
// up in tool names, file names and instance names.
var validName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`)

// ValidName reports whether name can be used for an ability, a box
// or a skill.
func ValidName(name string) bool { return validName.MatchString(name) }

// LoadManifest reads one manifest file. zone and box say where the
// file lives, which decides what it is allowed to contain.
func LoadManifest(path string, zone Zone, box string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	manifest, err := ParseManifest(data, zone, box)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	manifest.Path = path
	return manifest, nil
}

// ParseManifest decodes and validates a manifest.
func ParseManifest(data []byte, zone Zone, box string) (*Manifest, error) {
	manifest := &Manifest{}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(manifest); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the manifest is empty")
		}
		return nil, errors.New(strings.TrimPrefix(err.Error(), "yaml: "))
	}
	manifest.Zone = zone
	if zone == ZoneBox {
		if manifest.Box != "" && manifest.Box != box {
			return nil, fmt.Errorf("box %q: a box manifest's box is the folder it is in, %q; leave box out", manifest.Box, box)
		}
		manifest.Box = box
	}
	if err := manifest.validate(); err != nil {
		return nil, err
	}
	return manifest, nil
}

func (m *Manifest) validate() error {
	if !ValidName(m.Name) {
		return fmt.Errorf("name %q must be lower-case letters, digits and dashes, starting with a letter", m.Name)
	}
	if strings.TrimSpace(m.Description) == "" {
		return errors.New("description is required: it is the ability's line in its box's catalog")
	}
	if strings.ContainsAny(m.Description, "\r\n") {
		return errors.New("description must be a single line")
	}
	if m.Zone == ZoneProtected && m.Box != "" && !ValidName(m.Box) {
		return fmt.Errorf("box %q is not a valid box name", m.Box)
	}
	if err := m.validateTransport(); err != nil {
		return fmt.Errorf("transport: %w", err)
	}
	if m.Probe != nil && m.Probe.Tool == "" {
		return errors.New("probe: tool is required")
	}
	for _, pattern := range m.Exclude {
		if _, err := path.Match(pattern, ""); err != nil || strings.TrimSpace(pattern) == "" {
			return fmt.Errorf("exclude: %q is not a tool name or pattern", pattern)
		}
	}
	if m.Probe != nil && m.Excludes(m.Probe.Tool) {
		return fmt.Errorf("probe: %s is excluded", m.Probe.Tool)
	}
	if err := m.validateProbe(); err != nil {
		return fmt.Errorf("probe: %w", err)
	}
	return m.validateSecrets()
}

// validateProbe allows only a call the guard would let through unchecked:
// the supervisor makes it every minute, all day, with no task and no owner
// behind it, so it must be a plain read (guard.PlainRead).
func (m *Manifest) validateProbe() error {
	if m.Probe == nil {
		return nil
	}
	tool := m.Probe.Tool
	// An undeclared class falls to the policy's default, which this file
	// cannot vouch for: only a tool declared read here qualifies.
	if effect := m.Effects.For(tool, ""); effect != guard.Read {
		return fmt.Errorf("%s is not declared read in effects; probe with a tool that only looks, or declare %s: read if that is all it does", tool, tool)
	}
	args, err := json.Marshal(m.Probe.Args)
	if err != nil {
		return fmt.Errorf("args: %w", err)
	}
	if !guard.PlainRead(guard.Action{Tool: m.Name + "." + tool, Effect: guard.Read, Args: args}) {
		return errors.New("args carry a web address, which the guard checks like a change; probe with arguments that name no address")
	}
	return nil
}

func (m *Manifest) validateTransport() error {
	t := m.Transport
	switch t.Kind {
	case TransportHTTP:
		parsed, err := url.Parse(t.URL)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return fmt.Errorf("url %q must be an http or https address", t.URL)
		}
		if t.Command != "" || len(t.Commands) > 0 || len(t.Args) > 0 || len(t.Env) > 0 {
			return errors.New("an http transport takes url and headers only")
		}
		if m.Zone == ZoneProtected && m.Box != "" && parsed.Hostname() != m.Box {
			return fmt.Errorf("url %q: a server in the %s box is served by its instance, with the box's name as the host (http://%s:<port>/...); "+
				"a remote server names no box", t.URL, m.Box, m.Box)
		}
	case TransportStdio:
		if t.Command == "" {
			return errors.New("a stdio transport needs command")
		}
		if m.Box == "" {
			return errors.New("a stdio server runs in a box: name one of root's boxes that allow secrets, such as box: protected. " +
				"Nothing but the kernel runs on the host")
		}
		if t.URL != "" || len(t.Commands) > 0 {
			return errors.New("a stdio transport takes command, args and env only")
		}
	case TransportCLI:
		if m.Zone != ZoneBox {
			return errors.New("a cli transport runs programs inside a box, so it cannot be used in the protected zone")
		}
		if len(t.Commands) == 0 {
			return errors.New("a cli transport needs commands: the programs to expose")
		}
		tools := map[string]string{}
		for _, command := range t.Commands {
			if !validCommand.MatchString(command) {
				return fmt.Errorf("command %q must be a plain program name", command)
			}
			// "a-b" and "a_b" would both be offered as tool a_b, and a
			// call could only ever reach one of them.
			tool := cliToolName(command)
			if other, clash := tools[tool]; clash {
				return fmt.Errorf("commands %q and %q would both be the tool %s; list only one of them", other, command, tool)
			}
			tools[tool] = command
		}
		if t.URL != "" || t.Command != "" {
			return errors.New("a cli transport takes commands only")
		}
	case "":
		return errors.New("kind is required: http, stdio or cli")
	default:
		return fmt.Errorf("unknown kind %q: use http, stdio or cli", t.Kind)
	}
	return nil
}

// validCommand is a bare program name: no path, no shell syntax.
var validCommand = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

// validateSecrets enforces the rule that keeps credentials away from the
// agent's code: only a protected ability, root's, may list or refer to
// secrets, and it may only refer to the ones it lists. Its server runs in
// a box that allows secrets, which the agent's code never enters
// (the scan checks the box).
func (m *Manifest) validateSecrets() error {
	listed := map[string]bool{}
	for _, name := range m.Secrets {
		if !secrets.ValidName(name) {
			return fmt.Errorf("secrets: %q is not a valid secret name", name)
		}
		listed[name] = true
	}
	var used []string
	for _, value := range m.Transport.Env {
		used = append(used, secrets.Placeholders(value)...)
	}
	for _, value := range m.Transport.Headers {
		used = append(used, secrets.Placeholders(value)...)
	}
	for _, value := range append([]string{m.Transport.URL, m.Transport.Command}, m.Transport.Args...) {
		if secrets.HasPlaceholder(value) {
			return errors.New("secrets may only appear in transport.env and transport.headers: anything else can end up in a process list or a log")
		}
	}

	if m.Zone != ZoneProtected && (len(m.Secrets) > 0 || len(used) > 0) {
		return errors.New("only a protected ability in /etc/claw/abilities may use secrets: they reach a server only at its start, in a box of root's that allows them")
	}
	for _, name := range used {
		if !listed[name] {
			return fmt.Errorf("${secret:%s} is used but %q is not listed under secrets", name, name)
		}
	}
	return nil
}

// Encode writes the manifest as YAML, as the installer stores it.
func (m *Manifest) Encode() ([]byte, error) {
	stored := *m
	if stored.Zone == ZoneBox {
		stored.Box = "" // the folder says it
	}
	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := encoder.Encode(&stored); err != nil {
		return nil, err
	}
	return out.Bytes(), encoder.Close()
}

// Excludes reports whether Claw never offers the tool.
func (m *Manifest) Excludes(tool string) bool {
	for _, pattern := range m.Exclude {
		if matched, _ := path.Match(pattern, tool); matched {
			return true
		}
	}
	return false
}
