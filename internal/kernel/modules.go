// The modules: the built-in features compiled into Claw, each opened
// with a Host of its own and from then on administering itself (see
// package contract, module.go).
//
// This file is the only place in the kernel that names a module. Everything
// else finds what a module does by asking which optional interfaces it
// implements, so adding a feature means writing a module and adding one
// line to the table below.

package kernel

import (
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"

	"blockclaw/internal/abilities"
	"blockclaw/internal/base/issues"
	"blockclaw/internal/base/jobs"
	"blockclaw/internal/base/library"
	"blockclaw/internal/base/memory"
	"blockclaw/internal/base/reminders"
	"blockclaw/internal/contract"
	"blockclaw/internal/paths"
)

// moduleTable lists every module, in the order they are opened.
var moduleTable = []contract.Module{
	issues.Module, // first, so problems while opening the others are filed
	memory.Module,
	library.Module,
	reminders.Module,
	jobs.Module,
}

// moduleFolders are the modules' folders in the workspace. Only the module
// writes its folder, on the host; instances and the agent's files tool only
// read it, so nothing can plant a line the module would trust.
// instanceReadOnly are the folders of the workspace that every instance
// sees read-only, also one whose workspace is writable (home): the
// folder of the modules' folders as a whole, so that no instance can
// change a module's folder or plant one for a module not yet enabled.
func (k *Kernel) instanceReadOnly() []string {
	return []string{k.layout.ModulesWorkspace()}
}

func (k *Kernel) moduleFolders() []string {
	var folders []string
	for _, module := range moduleTable {
		folders = append(folders, k.layout.ModuleWorkspace(module.Name))
	}
	return folders
}

// ownerFolders are the owner's folders and files the agent's files tool
// may read as trusted, being root's: the owner's skills, by their host
// path and by where instances see them; each module's folder in
// /etc/claw (the system module's too, for its settings); and Claw's own configuration, its settings, policy and
// gateway configuration, none of which holds a secret's value. Installed skills
// are not among them: the agent may have written those.
func (k *Kernel) ownerFolders() map[string]string {
	folders := map[string]string{
		k.layout.EtcSkills():      k.layout.EtcSkills(),
		paths.InstanceOwnerSkills: k.layout.EtcSkills(),
	}
	for _, file := range []string{k.layout.ConfigFile(), k.layout.KernelSettings(), k.layout.RulesFile(), k.layout.GatewayConfig()} {
		folders[file] = file
	}
	for _, feature := range Features() {
		folder := k.layout.ModuleEtc(feature)
		folders[folder] = folder
	}
	return folders
}

// systemFeature names the system module. It is built by the kernel
// itself, because it reads the kernel's own state, but it is switched in
// config.yaml like a module.
const systemFeature = "system"

// Features lists every name config.yaml can switch under features.
func Features() []string {
	names := []string{systemFeature}
	for _, module := range moduleTable {
		names = append(names, module.Name)
	}
	sort.Strings(names)
	return names
}

// ModulePrompts are the instructions files each module ships
// (contract.Module.Prompts), by module, for bootstrap to install and
// doctor to check.
func ModulePrompts() map[string]fs.FS {
	prompts := map[string]fs.FS{}
	for _, module := range moduleTable {
		if module.Prompts != nil {
			prompts[module.Name] = module.Prompts
		}
	}
	return prompts
}

// module is an open module.
type module struct {
	name    string
	builtin contract.Builtin
	host    *moduleHost
	// guide is what the module teaches the rest of Claw, from its
	// declaration in the table: fixed text, never data it holds.
	guide contract.Guide
}

// checkFeatures refuses a config.yaml that switches a feature Claw does
// not have: it is almost always a typo, and the feature meant would
// silently stay on.
func (k *Kernel) checkFeatures() error {
	if unknown := k.config.UnknownFeatures(Features()); len(unknown) > 0 {
		return fmt.Errorf("%s: features: no feature is named %s; the features are %s",
			k.layout.ConfigFile(), strings.Join(unknown, ", "), strings.Join(Features(), ", "))
	}
	return nil
}

// openModules opens every module that is switched on and registers its
// tools. A module that cannot be opened stops the kernel: its data is the
// owner's, and running without it would hide that.
func (k *Kernel) openModules() error {
	for _, declared := range moduleTable {
		if !k.config.Enabled(declared.Name) {
			continue
		}
		host := &moduleHost{kernel: k, name: declared.Name, logger: k.logger.With("module", declared.Name)}
		if err := os.MkdirAll(host.Dir(), 0o700); err != nil {
			return err
		}
		builtin, err := declared.Open(host)
		if err != nil {
			return fmt.Errorf("opening the %s module: %w", declared.Name, err)
		}
		if closer, ok := builtin.(contract.Closer); ok {
			k.closers = append(k.closers, closer.Close)
		}
		if builtin.Name() != declared.Name {
			return fmt.Errorf("the %s module calls itself %q", declared.Name, builtin.Name())
		}
		if err := k.abilities.Register(builtin); err != nil {
			return err
		}
		k.modules = append(k.modules, &module{name: declared.Name, builtin: builtin, host: host, guide: declared.Guide})
	}
	return nil
}

// inUse returns the open modules that are in use now: not replaced by an
// MCP server of the same name. Only they take part in anything.
func (k *Kernel) inUse() []*module {
	var active []*module
	for _, m := range k.modules {
		if k.abilities.InUse(m.name) {
			active = append(active, m)
		}
	}
	return active
}

// implementing returns the modules in use that implement T.
func implementing[T any](k *Kernel) []T {
	var found []T
	for _, m := range k.inUse() {
		if part, ok := m.builtin.(T); ok {
			found = append(found, part)
		}
	}
	return found
}

// --- what the modules teach (contract.Guide) ------------------------------------

// guided is one guide with the name of the ability it comes from.
type guided struct {
	name  string
	guide contract.Guide
}

// guides returns the guides of the modules in use, in the table's order,
// then the system module's. It changes only when one is switched on
// or off, so the prompts it goes into stay cached.
func (k *Kernel) guides() []guided {
	var guides []guided
	for _, m := range k.inUse() {
		guides = append(guides, guided{m.name, m.guide})
	}
	if k.abilities.InUse(systemFeature) {
		guides = append(guides, guided{systemFeature, k.systemGuide})
	}
	return guides
}

// moduleSkills is what a main task starts with of the modules in use, in
// the table's order, then the system module: each one's skills whole,
// followed by its actions as its tools define them, so the list can never
// drift from what the tools take; then the actions of every other built-in
// in use, which has no skills. Workers start without it.
func (k *Kernel) moduleSkills() string {
	var parts []string
	seen := map[string]bool{}
	for _, g := range k.guides() {
		builtin, ok := k.builtinInUse(g.name)
		if !ok {
			continue
		}
		seen[g.name] = true
		parts = append(parts, k.moduleSection(builtin, g.guide))
	}
	for _, builtin := range k.abilities.Builtins() {
		if !seen[builtin.Name()] {
			parts = append(parts, k.moduleSection(builtin, contract.Guide{}))
		}
	}
	return strings.Join(parts, "\n\n")
}

// builtinInUse finds a built-in in use by name.
func (k *Kernel) builtinInUse(name string) (contract.Builtin, bool) {
	for _, builtin := range k.abilities.Builtins() {
		if builtin.Name() == name {
			return builtin, true
		}
	}
	return nil, false
}

// moduleSection writes one built-in for a main task's start: its skills,
// loaded as load_skill loads any skill (with where its files are), then its
// actions with their arguments. A skill that is not installed is left out,
// logged and filed as a problem, once per run since every main task's
// start comes here: bootstrap installs them with Claw's own.
func (k *Kernel) moduleSection(builtin contract.Builtin, guide contract.Guide) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n%s.\n", builtin.Name(), strings.TrimRight(strings.TrimSpace(builtin.Description()), "."))
	for _, name := range guide.Skills {
		description, body, err := k.abilities.SkillText(name)
		if err != nil {
			k.logger.Warn("a module's skill is missing; run sudo claw bootstrap --update", "module", builtin.Name(), "skill", name, "error", err)
			if _, reported := k.missingSkills.LoadOrStore(name, true); !reported {
				k.fileIssue(contract.Problem{Kind: "tool-failure", Where: builtin.Name(),
					Summary:  "the " + builtin.Name() + " module's skill " + name + " is missing; run sudo claw bootstrap --update",
					Evidence: err.Error()})
			}
			continue
		}
		fmt.Fprintf(&b, "\n## Skill %s: %s\n%s\n", name, description, body)
	}
	fmt.Fprintf(&b, "\n## The %s tool's actions\n", builtin.Name())
	for _, tool := range builtin.Tools() {
		fmt.Fprintf(&b, "- %s %s: %s\n", tool.Name, abilities.CompactSchema(tool.Schema), strings.TrimSpace(tool.Description))
	}
	return strings.TrimRight(b.String(), "\n")
}

// moduleSkillNames names the skills of every module, the system
// module's included, each with whether its owner is in use (abilities.Options).
func (k *Kernel) moduleSkillNames() map[string]bool {
	names := map[string]bool{}
	add := func(owner string, guide contract.Guide) {
		inUse := k.abilities != nil && k.abilities.InUse(owner)
		for _, skill := range guide.Skills {
			names[skill] = names[skill] || inUse
		}
	}
	for _, declared := range moduleTable {
		add(declared.Name, declared.Guide)
	}
	add(systemFeature, k.systemGuide)
	return names
}

// quickGuidance is the modules' guidance for the quick pass.
func (k *Kernel) quickGuidance() string {
	return joinGuides(k.guides(), func(g contract.Guide) string { return g.Quick })
}

// resultGuidance is the modules' guidance for the check of each result.
func (k *Kernel) resultGuidance() string {
	return joinGuides(k.guides(), func(g contract.Guide) string { return g.ResultCheck })
}

// quickTools are the tools the modules in use let the quick pass call and
// Undo run, as patterns over "ability.tool": each only over its own.
func (k *Kernel) quickTools() []string {
	var patterns []string
	for _, g := range k.guides() {
		for _, pattern := range g.guide.QuickTools {
			patterns = append(patterns, g.name+"."+pattern)
		}
	}
	return patterns
}

func joinGuides(guides []guided, part func(contract.Guide) string) string {
	var parts []string
	for _, g := range guides {
		if text := strings.TrimSpace(part(g.guide)); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}
