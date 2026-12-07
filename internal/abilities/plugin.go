package abilities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// A plugin is packaging, not a third kind of ability: one folder in the
// open plugin layout that bundles skills and MCP servers. Installing it
// unpacks each part to where a bare skill or MCP would go and records the
// parts, so that removing the plugin removes all of them in one step.
//
// Plugins written for Claude Code or Codex work unchanged. The parts
// Claw has no use for (hooks, commands, agents, user interface) are
// ignored and listed in the install report.

// pluginMetadataDirs are where the open plugin layout keeps plugin.json.
var pluginMetadataDirs = []string{".claude-plugin", ".codex-plugin", ".plugin"}

// pluginRootVariables are the placeholders plugins use for their own
// folder in commands and arguments.
var pluginRootVariables = []string{"${CLAUDE_PLUGIN_ROOT}", "${PLUGIN_ROOT}", "${CODEX_PLUGIN_ROOT}"}

// unsupportedPluginParts are folders and files of the plugin layout that
// Claw ignores.
var unsupportedPluginParts = []string{"hooks", "commands", "agents", "output-styles", "settings.json", ".lsp.json"}

// pluginFile is plugin.json.
type pluginFile struct {
	Name        string          `json:"name"`
	Version     string          `json:"version"`
	Description string          `json:"description"`
	MCPServers  json.RawMessage `json:"mcpServers"`
	// Claw holds the two things the open layout has no place for.
	Claw struct {
		// Box is the box the plugin's servers go into.
		Box string `json:"box"`
		// Internet gives that box outside network access when the
		// plugin has to create it.
		Internet bool `json:"internet"`
		// Install holds shell steps, run as root in the box, that
		// install what the servers need.
		Install string `json:"install"`
	} `json:"claw"`
}

// pluginServer is one entry of a plugin's MCP server list.
type pluginServer struct {
	Type    string            `json:"type"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

// readPlugin loads plugin.json from a plugin folder.
func readPlugin(dir string) (*pluginFile, error) {
	for _, metadata := range pluginMetadataDirs {
		data, err := os.ReadFile(filepath.Join(dir, metadata, "plugin.json"))
		if err != nil {
			continue
		}
		var plugin pluginFile
		if err := json.Unmarshal(data, &plugin); err != nil {
			return nil, fmt.Errorf("%s/plugin.json is not valid JSON: %w", metadata, err)
		}
		if plugin.Name = slugName(plugin.Name); plugin.Name == "" {
			return nil, fmt.Errorf("%s/plugin.json needs a name", metadata)
		}
		return &plugin, nil
	}
	return nil, fmt.Errorf("not a plugin: no plugin.json in %s (to install a bare skill or MCP, state that kind)",
		strings.Join(pluginMetadataDirs, ", "))
}

// servers returns the plugin's MCP servers. They are listed inline in
// plugin.json, or in a file it names, or in .mcp.json at the plugin's root.
func (p *pluginFile) servers(dir string) (map[string]pluginServer, error) {
	raw := p.MCPServers
	var path string
	if len(raw) > 0 && json.Unmarshal(raw, &path) == nil {
		raw = nil
	} else if len(raw) == 0 {
		path = ".mcp.json"
	}
	if path != "" {
		data, err := os.ReadFile(filepath.Join(dir, filepath.Clean("/"+path)))
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		// The file either is the server map or wraps it in "mcpServers".
		var wrapped struct {
			MCPServers json.RawMessage `json:"mcpServers"`
		}
		if json.Unmarshal(data, &wrapped) == nil && len(wrapped.MCPServers) > 0 {
			raw = wrapped.MCPServers
		} else {
			raw = data
		}
	}
	var servers map[string]pluginServer
	if err := json.Unmarshal(raw, &servers); err != nil {
		return nil, fmt.Errorf("the plugin's MCP server list could not be read: %w", err)
	}
	return servers, nil
}

// pluginFilesDir is where a plugin's own files are kept. It is inside the
// workspace because the plugin's servers, which run in an instance, need
// to read them.
func (s *Service) pluginFilesDir(name string) string {
	return s.layout.PluginFiles(name)
}

// installPlugin installs every skill and MCP server of a plugin. If any
// part fails, the parts already installed are removed again.
func (s *Service) installPlugin(ctx context.Context, request InstallRequest) (InstallReport, error) {
	source, err := s.fetch(ctx, request)
	if err != nil {
		return InstallReport{}, err
	}
	defer source.cleanup()

	plugin, err := readPlugin(source.Path)
	if err != nil {
		return InstallReport{}, fmt.Errorf("%s: %w", request.Source, err)
	}
	if err := s.nameIsFree(plugin.Name, store.CapPlugin, ""); err != nil {
		return InstallReport{}, err
	}
	servers, err := plugin.servers(source.Path)
	if err != nil {
		return InstallReport{}, err
	}
	skillDirs, _ := filepath.Glob(filepath.Join(source.Path, "skills", "*", SkillFile))
	if len(servers) == 0 && len(skillDirs) == 0 {
		return InstallReport{}, errors.New("the plugin contains no skills and no MCP servers, so there is nothing Claw can use")
	}

	version := plugin.Version
	if version == "" {
		version = source.Version
	}
	report := InstallReport{Name: plugin.Name, Kind: store.CapPlugin, Version: version}
	for _, part := range unsupportedPluginParts {
		if _, err := os.Stat(filepath.Join(source.Path, part)); err == nil {
			report.Ignored = append(report.Ignored, part)
		}
	}

	// The plugin row comes first so that its parts can point at it; on
	// failure, removing it removes whatever parts were registered.
	if err := s.register(plugin.Name, store.CapPlugin, request, version, "", ""); err != nil {
		return InstallReport{}, err
	}
	rollback := func(cause error) (InstallReport, error) {
		if _, err := s.remove(context.WithoutCancel(ctx), plugin.Name); err != nil {
			return InstallReport{}, fmt.Errorf("%w (and undoing the partial install failed: %v)", cause, err)
		}
		return InstallReport{}, cause
	}

	filesDir := s.pluginFilesDir(plugin.Name)
	if err := s.removeConfined(filesDir); err != nil {
		return rollback(err)
	}
	if err := s.copyConfined(source.Path, filesDir); err != nil {
		return rollback(err)
	}

	skills, err := s.installPluginSkills(request, plugin, skillDirs, version)
	if err != nil {
		return rollback(err)
	}
	report.Parts = append(report.Parts, skills...)

	report.Box = pluginBox(plugin, request)
	mcps, err := s.installPluginServers(ctx, request, plugin, servers, report.Box, source.Path, filesDir, version)
	if err != nil {
		return rollback(err)
	}
	report.Parts = append(report.Parts, mcps...)
	return report, nil
}

// installPluginSkills installs the plugin's skill folders as its parts.
// They are taken from the plugin's private copy, and each records the
// plugin's source and version.
func (s *Service) installPluginSkills(request InstallRequest, plugin *pluginFile, skillFiles []string, version string) ([]string, error) {
	sort.Strings(skillFiles)
	var parts []string
	for _, skillFile := range skillFiles {
		part := request
		part.Kind, part.Name = store.CapSkill, ""
		installed, err := s.installSkillAt(fetched{Path: filepath.Dir(skillFile), Version: version}, part, plugin.Name)
		if err != nil {
			return nil, fmt.Errorf("skill %s: %w", filepath.Base(filepath.Dir(skillFile)), err)
		}
		parts = append(parts, "skill "+installed.Name)
	}
	return parts, nil
}

// pluginBox is where a plugin's MCP servers go: the box the
// plugin names, else the one asked for, else one named after the plugin.
func pluginBox(plugin *pluginFile, request InstallRequest) string {
	switch {
	case plugin.Claw.Box != "":
		return plugin.Claw.Box
	case request.Box != "":
		return request.Box
	}
	return plugin.Name
}

// installPluginServers installs the plugin's MCP servers into box,
// each from a manifest drafted from its .mcp.json entry and staged in the
// plugin's private copy. The plugin's own install steps run once, with its
// first server.
func (s *Service) installPluginServers(ctx context.Context, request InstallRequest, plugin *pluginFile,
	servers map[string]pluginServer, box, sourceDir, filesDir, version string) ([]string, error) {
	var parts []string
	steps := plugin.Claw.Install
	for _, serverName := range slices.Sorted(maps.Keys(servers)) {
		manifest, err := pluginManifest(serverName, servers[serverName], plugin, box, filesDir)
		if err != nil {
			return nil, fmt.Errorf("MCP server %s: %w", serverName, err)
		}
		encoded, err := manifest.Encode()
		if err != nil {
			return nil, err
		}
		staged := filepath.Join(sourceDir, ".claw-"+manifest.Name+".yaml")
		if err := os.WriteFile(staged, encoded, 0o600); err != nil {
			return nil, err
		}
		part := InstallRequest{
			Kind: store.CapMCP, Source: staged, By: request.By,
			Box: box, Internet: plugin.Claw.Internet || request.Internet,
			BoxDescription: request.BoxDescription,
			Steps:          steps, private: true, spec: request.spec,
		}
		installed, err := s.installMCP(ctx, part, plugin.Name)
		if err != nil {
			return nil, fmt.Errorf("MCP server %s: %w", serverName, err)
		}
		// Record where the part really came from, not the staged file.
		if row, err := s.core.Ability(installed.Name); err == nil {
			row.Source, row.Version = request.Source, version
			s.core.PutAbility(row)
		}
		parts = append(parts, "mcp "+installed.Name)
		steps = ""
	}
	return parts, nil
}

// pluginManifest turns one of a plugin's MCP server entries into a manifest.
func pluginManifest(serverName string, server pluginServer, plugin *pluginFile, box, filesDir string) (*Manifest, error) {
	name := slugName(serverName)
	if name == "" {
		return nil, fmt.Errorf("%q cannot be used as an ability name", serverName)
	}
	inPlace := func(value string) string {
		for _, variable := range pluginRootVariables {
			value = strings.ReplaceAll(value, variable, filesDir)
		}
		return value
	}

	description := textutil.OneLine(plugin.Description, 160)
	if description == "" {
		description = "Tools of the " + plugin.Name + " plugin"
	}
	manifest := &Manifest{Name: name, Description: description, Zone: ZoneBox, Box: box}

	switch {
	case server.URL != "":
		manifest.Transport = Transport{Kind: TransportHTTP, URL: server.URL, Headers: server.Headers}
	case server.Command != "":
		manifest.Transport = Transport{Kind: TransportStdio, Command: inPlace(server.Command), Env: map[string]string{}}
		for _, arg := range server.Args {
			manifest.Transport.Args = append(manifest.Transport.Args, inPlace(arg))
		}
		for key, value := range server.Env {
			manifest.Transport.Env[key] = inPlace(value)
		}
	default:
		return nil, errors.New("it has neither a command nor a url")
	}
	if err := manifest.validate(); err != nil {
		return nil, err
	}
	return manifest, nil
}
