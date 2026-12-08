// Boxes and their catalogs: how the model reaches what is installed.
//
// Every box that holds an ability is one tool, named after the
// box and described by its contract (box.yaml). Its catalog
// lists, in this order, the box's description, its skills, its
// abilities and under each its tools with their arguments; any other
// action runs one of those tools. Every built-in that is in use is one
// tool too, whose actions are its tools. The guard, the audit log and the
// rules see each call by its full name, ability.tool, as always: a
// box's tool only says where the model finds it.

package abilities

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"blockclaw/internal/config"
	"blockclaw/internal/contract"
	"blockclaw/internal/textutil"
)

// boxTool is one box as the model is given it: its name and
// description, the abilities in it that are switched on, and its skills.
type boxTool struct {
	name        string
	description string
	box         *Box // nil for an ability that runs in no box
	manifests   []*Manifest
	skills      []*Skill
}

// boxTools lists the boxes offered as tools, by name: every
// box, whether or not an ability in it is switched on. An ability
// that runs in no box (a remote protected server) is offered as a
// box of its own, of its name. A built-in keeps its name when a
// box has the same: the box is not offered.
func (s *Service) boxTools() []boxTool {
	s.mu.RLock()
	snapshot := s.snapshot
	s.mu.RUnlock()
	builtins := map[string]bool{}
	for _, builtin := range s.active() {
		builtins[builtin.Name()] = true
	}

	byBox := map[string][]*Manifest{}
	for name := range snapshot.Boxes {
		byBox[name] = nil
	}
	for name, manifest := range snapshot.Manifests {
		if !s.enabled(name) {
			continue
		}
		key := manifest.Box
		if key == "" {
			key = manifest.Name
		}
		byBox[key] = append(byBox[key], manifest)
	}
	var tools []boxTool
	for _, name := range slices.Sorted(maps.Keys(byBox)) {
		if builtins[name] {
			s.logger.Debug("a box has the name of a built-in and is not offered", "box", name)
			continue
		}
		manifests := byBox[name]
		sort.Slice(manifests, func(i, j int) bool { return manifests[i].Name < manifests[j].Name })
		tool := boxTool{name: name, manifests: manifests}
		if box, ok := snapshot.Boxes[name]; ok {
			tool.box = box
			tool.description = box.Contract.FullDescription()
			for _, skillName := range box.Contract.Skills {
				if skill, ok := snapshot.Skills[skillName]; ok && s.enabled(skillName) && !s.hiddenSkill(skillName) {
					tool.skills = append(tool.skills, skill)
				}
			}
		} else if len(manifests) == 1 && manifests[0].Box == "" {
			tool.description = manifests[0].Description
		}
		if tool.description == "" {
			// A box without a description is described by what it
			// holds, so its tool still says something.
			var names []string
			for _, manifest := range manifests {
				names = append(names, manifest.Name+" ("+manifest.Description+")")
			}
			tool.description = "The " + name + " box"
			if len(names) > 0 {
				tool.description += ": " + strings.Join(names, "; ")
			}
		}
		tools = append(tools, tool)
	}
	return tools
}

// boxTool finds one offered box by name.
func (s *Service) boxTool(name string) (boxTool, bool) {
	for _, tool := range s.boxTools() {
		if tool.name == name {
			return tool, true
		}
	}
	return boxTool{}, false
}

// builtinInUse finds a built-in that is in use by name.
func (s *Service) builtinInUse(name string) (contract.Builtin, bool) {
	for _, builtin := range s.active() {
		if builtin.Name() == name {
			return builtin, true
		}
	}
	return nil, false
}

// Boxes lists the boxes offered as tools, with their
// descriptions. The list changes only when a box or an ability
// outside one comes or goes, or a contract changes; a task takes it when
// it starts and keeps it.
func (s *Service) Boxes() []contract.Box {
	var boxes []contract.Box
	for _, tool := range s.boxTools() {
		boxes = append(boxes, contract.Box{Name: tool.name, Description: tool.description})
	}
	return boxes
}

// Builtins lists the built-ins in use, by name: the modules and Claw's
// own abilities that are switched on and not replaced. Each is a tool
// whose actions are its tools.
func (s *Service) Builtins() []contract.Builtin { return s.active() }

// Overview is what every task's fixed start holds of the ability system
// beside the tools of the boxes and built-ins: the skills in no
// box, and the secrets that are switched on. It changes only when one
// of them does.
func (s *Service) Overview() string {
	s.mu.RLock()
	snapshot := s.snapshot
	s.mu.RUnlock()
	inBox := map[string]bool{}
	for _, tool := range s.boxTools() {
		for _, skill := range tool.skills {
			inBox[skill.Name] = true
		}
	}
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(snapshot.Skills)) {
		if isModules, _ := s.moduleSkill(name); !inBox[name] && !isModules && s.enabled(name) {
			lines = append(lines, "- "+name+": "+s.described(snapshot.Skills[name].Description))
		}
	}
	var b strings.Builder
	if len(lines) > 0 {
		b.WriteString("# Skills\n")
		b.WriteString(strings.Join(lines, "\n") + "\n")
	}
	return b.String() + secretsSection(s.secrets.Listed())
}

// Catalog returns a box's catalog as it is now: its description, its
// skills, its abilities and their tools with their arguments.
func (s *Service) Catalog(name string) (string, error) {
	tool, ok := s.boxTool(name)
	if !ok {
		return "", fmt.Errorf("there is no box named %q now: it was removed, or nothing in it is switched on", name)
	}
	return s.renderCatalog(tool, true), nil
}

// CatalogVersion identifies what a box's catalog says, leaving out
// the health of its abilities: it changes when something is installed,
// removed, switched on or off, when a server's tools change, and when the
// contract does. It is "" when the box is gone.
func (s *Service) CatalogVersion(name string) string {
	tool, ok := s.boxTool(name)
	if !ok {
		return ""
	}
	sum := sha256.Sum256([]byte(s.renderCatalog(tool, false)))
	return hex.EncodeToString(sum[:])
}

// descriptionChars is how much of each description a catalog shows
// (catalog.description_chars of the kernel's settings).
func (s *Service) descriptionChars() int {
	return config.KernelSettingsOf(s.settings).Catalog.DescriptionChars
}

// described is a description as a catalog shows it: on one line, cut at
// a word past catalog.description_chars.
func (s *Service) described(text string) string {
	return textutil.ClipAtWord(textutil.Flatten(text), s.descriptionChars())
}

// renderCatalog writes a box's catalog. health adds what is
// degraded or not ready yet, which says nothing about what the box
// holds.
func (s *Service) renderCatalog(g boxTool, health bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# The %s box\n%s\n", g.name, g.description)
	if g.box != nil {
		fmt.Fprintf(&b, "Its abilities write only to %s (their files, downloads and exports) and to %s (what they share); they read the workspace except other boxes' state.\n",
			s.layout.BoxState(g.name), s.layout.Share(g.name))
	}
	if len(g.skills) > 0 {
		b.WriteString("\n## Skills\n")
		for _, skill := range g.skills {
			b.WriteString("- " + skill.Name + ": " + s.described(skill.Description) + "\n")
		}
	}
	if len(g.manifests) == 0 {
		b.WriteString("\n## Abilities\nNone is installed in it now.\n")
		return b.String()
	}
	b.WriteString("\n## Abilities\n")
	for _, manifest := range g.manifests {
		b.WriteString("- " + manifest.Name + ": " + s.described(manifest.Description))
		if health && s.degraded(unitOf(manifest)) {
			b.WriteString(" (degraded: currently failing)")
		}
		b.WriteString("\n")
		hits, err := s.index.Of(manifest.Name)
		if err != nil {
			b.WriteString("  Its tools could not be read.\n")
			continue
		}
		var tools, resources []Hit
		for _, hit := range hits {
			switch hit.Kind {
			case KindTool:
				tools = append(tools, hit)
			case KindResource:
				resources = append(resources, hit)
			}
		}
		if len(tools) == 0 {
			if health {
				b.WriteString("  Its tools are not listed yet: its box is being built or is starting.\n")
			}
			continue
		}
		for _, tool := range tools {
			fmt.Fprintf(&b, "  - %s %s: %s\n", tool.FullName(), CatalogSchema(tool.Schema, s.descriptionChars()), s.described(tool.Description))
		}
		if len(resources) > 0 {
			fmt.Fprintf(&b, "  Documents it offers, read with %s.%s and {\"uri\": …}:\n", manifest.Name, readResourceTool)
			for _, resource := range resources {
				label := strings.TrimSpace(strings.TrimSpace(resource.Title + ": " + s.described(resource.Description)))
				fmt.Fprintf(&b, "  - %s %s\n", resource.Name, strings.Trim(label, ": "))
			}
		}
	}
	return b.String()
}

// Use runs one action of a box's or a built-in's tool for the origin
// ctx carries: a box's catalog, one of its tools named
// ability.tool, or a built-in's tool by its name. A tool runs through
// Call, so it is checked, guarded and audited as any call. What is not in
// the box comes back with its current catalog; what a built-in does
// not have, with its actions.
func (s *Service) Use(ctx context.Context, name, action string, args json.RawMessage) (contract.Result, error) {
	action = strings.TrimSpace(action)
	if builtin, ok := s.builtinInUse(name); ok {
		if !slices.Contains(toolNames(builtin), action) {
			return contract.ErrorResult(fmt.Sprintf("%s has no action %q; its actions are %s", name, action, strings.Join(toolNames(builtin), ", "))), nil
		}
		return s.Call(ctx, name+"."+action, args)
	}
	box, ok := s.boxTool(name)
	if !ok {
		return contract.ErrorResult(fmt.Sprintf("%s is not available any more: it was removed, or switched off", name)), nil
	}
	if action == contract.CatalogAction {
		return contract.TextResult(s.renderCatalog(box, true)), nil
	}
	ability, tool, _ := strings.Cut(action, ".")
	inBox := slices.ContainsFunc(box.manifests, func(manifest *Manifest) bool { return manifest.Name == ability })
	if inBox && tool != "" {
		if _, found, err := s.lookup(ability, tool); err == nil && found {
			return s.Call(ctx, action, args)
		}
	}
	return contract.ErrorResult(fmt.Sprintf("%q is not a tool in the %s box. Its catalog, as it is now:\n\n%s",
		action, name, s.renderCatalog(box, true))), nil
}

// toolNames lists a built-in's tools by name.
func toolNames(builtin contract.Builtin) []string {
	var names []string
	for _, tool := range builtin.Tools() {
		names = append(names, tool.Name)
	}
	return names
}

// hiddenSkill reports a skill of a module that is switched off.
func (s *Service) hiddenSkill(name string) bool {
	isModules, inUse := s.moduleSkill(name)
	return isModules && !inUse
}
