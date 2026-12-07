package abilities

import (
	"blockclaw/internal/contract"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"blockclaw/internal/store"
)

// Statuses an ability can be listed with.
const (
	StatusOK       = "ok"
	StatusDegraded = "degraded"
	StatusDisabled = "disabled"
)

// Info describes one installed ability, for list and info.
type Info struct {
	Name        string
	Kind        string // mcp, skill, plugin or builtin
	Description string
	Status      string
	Source      string
	Version     string
	Box         string
	InstalledBy string
	Pinned      bool
	Uses        int
	// Parts lists what a plugin installed.
	Parts []string
	// Removable says whether Remove can delete it. Abilities that ship
	// with Claw or live in the protected zone can only be disabled.
	Removable bool
}

// kindBuiltin is how an ability inside the kernel is listed.
const kindBuiltin = "builtin"

// shippedSource is the source shown for what came with Claw or was put
// under /etc/claw by the owner.
const shippedSource = "shipped"

// List returns everything that is installed: MCP abilities, skills,
// plugins and built-ins, sorted by name.
func (s *Service) List() []Info {
	s.Refresh(false)
	rows := map[string]store.Ability{}
	if registered, err := s.core.Abilities(); err == nil {
		for _, row := range registered {
			rows[row.Name] = row
		}
	}

	s.mu.RLock()
	snapshot := s.snapshot
	builtins := make(map[string]contract.Builtin, len(s.builtins))
	for name, builtin := range s.builtins {
		builtins[name] = builtin
	}
	s.mu.RUnlock()

	seen := map[string]bool{}
	var list []Info
	add := func(info Info) {
		if row, ok := rows[info.Name]; ok {
			info.Source, info.Version, info.InstalledBy = row.Source, row.Version, row.InstalledBy
			info.Pinned, info.Uses = row.Pinned, row.Uses
			info.Status = StatusOK
		} else {
			info.Source, info.InstalledBy, info.Status = shippedSource, store.InstalledByOwner, StatusOK
		}
		if !s.enabled(info.Name) {
			info.Status = StatusDisabled
		}
		seen[info.Name] = true
		list = append(list, info)
	}

	for name, manifest := range snapshot.Manifests {
		info := Info{Name: name, Kind: store.CapMCP, Description: manifest.Description, Box: manifest.Box,
			Removable: strings.HasPrefix(manifest.Path, s.layout.StateBoxes()+string(filepath.Separator))}
		add(info)
		if last := list[len(list)-1].Status; s.degraded(unitOf(manifest)) && last != StatusDisabled {
			list[len(list)-1].Status = StatusDegraded
		}
	}
	for name, skill := range snapshot.Skills {
		add(Info{Name: name, Kind: store.CapSkill, Description: skill.Description,
			Removable: !strings.HasPrefix(skill.Dir, s.layout.EtcSkills()+string(filepath.Separator))})
	}
	for name, builtin := range builtins {
		if !seen[name] {
			add(Info{Name: name, Kind: kindBuiltin, Description: builtin.Description()})
		}
	}
	for name, row := range rows {
		if row.Kind != store.CapPlugin {
			continue
		}
		info := Info{Name: name, Kind: store.CapPlugin, Description: "Plugin", Removable: true}
		for _, part := range partsOf(rows, name) {
			info.Parts = append(info.Parts, part.Kind+" "+part.Name)
		}
		add(info)
	}

	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

func partsOf(rows map[string]store.Ability, plugin string) []store.Ability {
	var parts []store.Ability
	for _, row := range rows {
		if row.Parent == plugin {
			parts = append(parts, row)
		}
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].Name < parts[j].Name })
	return parts
}

// Info returns one ability by name.
func (s *Service) Info(name string) (Info, error) {
	for _, info := range s.List() {
		if info.Name == name {
			return info, nil
		}
	}
	return Info{}, fmt.Errorf("nothing named %q is installed", name)
}

// SetEnabled keeps an ability installed but stops offering it, or
// offers it again. Nothing is rebuilt.
func (s *Service) SetEnabled(name string, enabled bool) error {
	info, err := s.Info(name)
	if err != nil {
		return err
	}
	if info.Kind == kindBuiltin {
		if name == managerName {
			return errors.New("the abilities ability cannot be disabled")
		}
		return fmt.Errorf("%s is a base feature: switch it off under features in config.yaml", name)
	}
	row, err := s.rowFor(info)
	if err != nil {
		return err
	}
	row.Enabled = enabled
	if err := s.core.PutAbility(row); err != nil {
		return err
	}
	// A plugin's parts follow the plugin.
	if info.Kind == store.CapPlugin {
		parts, _ := s.core.AbilityParts(name)
		for _, part := range parts {
			part.Enabled = enabled
			if err := s.core.PutAbility(part); err != nil {
				return err
			}
		}
	}
	if !enabled {
		s.disconnect(name)
	}
	s.Refresh(true)
	return nil
}

// SetPinned locks an ability to its current version, so update skips
// it, or releases it again.
func (s *Service) SetPinned(name string, pinned bool) error {
	info, err := s.Info(name)
	if err != nil {
		return err
	}
	if info.Kind == kindBuiltin {
		return fmt.Errorf("%s is built in and has no version to pin", name)
	}
	row, err := s.rowFor(info)
	if err != nil {
		return err
	}
	row.Pinned = pinned
	return s.core.PutAbility(row)
}

// rowFor returns an ability's registry row, creating one for something
// that shipped with Claw and so never had one.
func (s *Service) rowFor(info Info) (store.Ability, error) {
	row, err := s.core.Ability(info.Name)
	if err == nil {
		return row, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return store.Ability{}, err
	}
	return store.Ability{
		Name: info.Name, Kind: info.Kind, Source: shippedSource, InstalledBy: store.InstalledByOwner,
		Box: info.Box, Enabled: true,
	}, nil
}

// Remove uninstalls an ability and returns a sentence saying what was
// done. Removing an MCP drops it from its box's recipe and rebuilds
// that instance, which guarantees nothing is left behind; removing the
// last runtime ability of a box made at runtime deletes the
// box; removing a plugin removes every part it installed.
func (s *Service) Remove(ctx context.Context, name string) (string, error) {
	unlock := s.lockInstalls()
	defer unlock()
	return s.remove(ctx, name)
}

// ownerRemoves says how the owner removes, on the host, an ability that
// only root may delete. What a block installed goes with the block, by
// blocks/uninstall. Its receipt is root's, so whether a block installed
// this one cannot be seen from here: the sentence gives both ways.
func (s *Service) ownerRemoves(info Info) string {
	if info.Kind == kindBuiltin {
		return fmt.Sprintf("switches it off under features in %s", s.layout.ConfigFile())
	}
	const block = "runs, on the host, sudo claw uninstall %[1]s if the block %[1]s installed it " +
		"(one installed before blocks had receipts needs sudo claw install %[1]s once first); otherwise "
	if info.Kind == store.CapSkill {
		return fmt.Sprintf("runs, on the host, sudo claw uninstall <block> for the block that installed it; otherwise deletes its folder: sudo rm -r %s",
			filepath.Join(s.layout.EtcSkills(), info.Name))
	}
	s.mu.RLock()
	manifest := s.snapshot.Manifests[info.Name]
	s.mu.RUnlock()
	if manifest != nil {
		if rest, ok := strings.CutPrefix(manifest.Path, s.layout.EtcBoxes()+string(filepath.Separator)); ok {
			// A manifest in a box's folder: a block's box has the block's name.
			box, _, _ := strings.Cut(rest, string(filepath.Separator))
			return fmt.Sprintf(block+"deletes %[2]s, or the box's whole folder, %[3]s", box, manifest.Path, filepath.Join(s.layout.EtcBoxes(), box))
		}
	}
	return fmt.Sprintf(block+"deletes %[2]s (a protected ability)", info.Name, filepath.Join(s.layout.ProtectedAbilities(), info.Name+".yaml"))
}

// remove is Remove for a caller that holds the install lock.
func (s *Service) remove(ctx context.Context, name string) (string, error) {
	info, err := s.Info(name)
	if err != nil {
		// A half-installed plugin may exist only in the registry.
		if row, rowErr := s.core.Ability(name); rowErr != nil || row.Kind != store.CapPlugin {
			return "", err
		}
		info = Info{Name: name, Kind: store.CapPlugin, Removable: true}
	}
	if !info.Removable {
		return "", fmt.Errorf("%s ships with Claw or lives under /etc/claw, so it cannot be removed from here. "+
			"To stop using it now, disable it: abilities action disable, name %s. To remove it, the owner %s", name, name, s.ownerRemoves(info))
	}

	rebuild := map[string]bool{}
	switch info.Kind {
	case store.CapPlugin:
		parts, err := s.core.AbilityParts(name)
		if err != nil {
			return "", err
		}
		for _, part := range parts {
			if box := s.removeFiles(part.Name, part.Kind, part.Box); box != "" {
				rebuild[box] = true
			}
		}
		s.removeConfined(s.pluginFilesDir(name))
	default:
		if box := s.removeFiles(name, info.Kind, info.Box); box != "" {
			rebuild[box] = true
		}
	}
	if err := s.core.DeleteAbility(name); err != nil {
		return "", err
	}
	if err := s.index.Remove(name); err != nil {
		return "", err
	}
	s.Refresh(true)

	done := fmt.Sprintf("Removed %s %s.", info.Kind, name)
	for _, box := range slices.Sorted(maps.Keys(rebuild)) {
		if _, still := s.box(box); !still {
			if err := s.dropBox(ctx, box); err != nil {
				return done, fmt.Errorf("%s removed, but deleting the now empty %s box failed: %w", name, box, err)
			}
			done += fmt.Sprintf(" The %s box is empty and was deleted.", box)
			continue
		}
		if err := s.Rebuild(ctx, box, false); err != nil {
			return done, fmt.Errorf("%s removed, but rebuilding the %s box failed: %w", name, box, err)
		}
		done += fmt.Sprintf(" The %s box was rebuilt without it.", box)
	}
	return done, nil
}

// removeFiles deletes the files of one bare ability and returns the
// box that has to be rebuilt as a result, if any.
func (s *Service) removeFiles(name, kind, box string) string {
	s.disconnect(name)
	switch kind {
	case store.CapSkill:
		os.RemoveAll(filepath.Join(s.layout.StateSkills(), name))
		return ""
	case store.CapMCP:
		if box == "" {
			if manifest, ok := s.manifest(name); ok {
				box = manifest.Box
			}
		}
		if box == "" {
			return ""
		}
		os.Remove(s.manifestPath(box, name))
		os.Remove(s.stepPath(box, name))
		// A runtime box with nothing left in it is removed entirely.
		runtime := s.runtimeBoxDir(box)
		if manifests, _ := filepath.Glob(filepath.Join(runtime, "*.yaml")); len(manifests) == 1 &&
			filepath.Base(manifests[0]) == BoxFile {
			if steps, _ := filepath.Glob(filepath.Join(runtime, RecipeSteps, "*.sh")); len(steps) == 0 {
				if _, shipped := os.Stat(filepath.Join(s.layout.EtcBoxes(), box)); shipped != nil {
					os.RemoveAll(runtime)
				}
			}
		}
		s.index.Remove(name)
		return box
	}
	return ""
}

// Update fetches a newer version of an ability and runs the smoke test
// on it. If that fails, the ability is left on its previous version: its
// files are put back and its box is rebuilt from them.
//
// The new version goes where the old one was: the same box, which, if
// removing the old version deleted it, is made again from its saved
// box.yaml (internet access and limits included).
func (s *Service) Update(ctx context.Context, name string) (string, error) {
	unlock := s.lockInstalls()
	defer unlock()

	if _, err := s.Info(name); err != nil {
		return "", err
	}
	row, err := s.core.Ability(name)
	if err != nil || row.Source == "" || row.Source == shippedSource {
		return "", fmt.Errorf("%s was not installed from a source that can be updated", name)
	}
	if row.Parent != "" {
		return "", fmt.Errorf("%s is part of the %s plugin; update the plugin instead", name, row.Parent)
	}
	if row.Pinned {
		return fmt.Sprintf("%s is pinned to version %s and was skipped.", name, orUnknown(row.Version)), nil
	}
	// A skill the agent wrote is installed from its text (or, before, from
	// a task's folder, which is temporary): it changes the skill by
	// installing it again.
	if row.InstalledBy == store.InstalledByAgent && row.Kind == store.CapSkill && isLocalPath(row.Kind, row.Source) {
		return "", fmt.Errorf("%s is a skill the agent wrote, so there is nothing newer to fetch. To change it, load_skill gives its SKILL.md and says where its other files are; "+
			"install it again with abilities.install, kind skill, under the same name with the new content and files, which replaces it", name)
	}
	// The owner's files reach the kernel packed, once: the folder they
	// came from is on the owner's side, where the kernel cannot look.
	if row.InstalledBy == store.InstalledByOwner && isLocalPath(row.Kind, row.Source) {
		return "", fmt.Errorf("%[1]s was installed from %[2]s, which Claw cannot read by itself; to update it, "+
			"run claw abilities add again with the folder: `claw abilities remove %[1]s`, then `claw abilities add %[3]s %[2]s`",
			name, row.Source, row.Kind)
	}

	backup, err := s.backup(row)
	if err != nil {
		return "", err
	}
	defer backup.discard()

	request := InstallRequest{
		Kind: row.Kind, Source: unpinned(row.Source), By: row.InstalledBy,
		Box: row.Box, Name: name,
	}
	if row.Kind == store.CapPlugin {
		// A plugin's row has no box; its servers' rows say where it
		// put them.
		for _, part := range backup.parts {
			if part.Kind == store.CapMCP && part.Box != "" {
				request.Box = part.Box
				break
			}
		}
	}
	request.spec = backup.spec(s, request.Box)
	if backup.manifest != nil {
		request.Description = backup.manifest.Description
		request.Command = strings.TrimSpace(backup.manifest.Transport.Command + " " + strings.Join(backup.manifest.Transport.Args, " "))
		// The steps given at install (building the server, writing its
		// configuration) still apply to the new version.
		if saved, ok := backup.files[s.stepPath(row.Box, name)]; ok {
			if steps, err := os.ReadFile(saved); err == nil {
				request.Steps = givenSteps(string(steps))
			}
		}
	}

	// The old version has to go before the new one can take its name.
	if _, err := s.remove(ctx, name); err != nil {
		return "", fmt.Errorf("preparing the update of %s failed: %w", name, err)
	}
	report, installErr := s.install(ctx, request)
	if installErr == nil {
		s.restoreRegistry(row, report.Version)
		return fmt.Sprintf("Updated %s from version %s to %s.", name, orUnknown(row.Version), orUnknown(report.Version)), nil
	}

	// Putting the previous version back must finish even when the task
	// that asked for the update is cancelled.
	if err := backup.restore(context.WithoutCancel(ctx), s); err != nil {
		return "", fmt.Errorf("the update of %s failed (%v) and so did putting the previous version back: %w", name, installErr, err)
	}
	return "", fmt.Errorf("the update of %s failed, so it stays on version %s: %w", name, orUnknown(row.Version), installErr)
}

func orUnknown(version string) string {
	if version == "" {
		return "unknown"
	}
	return version
}

// unpinned strips the version from a package source, so that an update
// asks for the newest one. Other sources are returned unchanged.
func unpinned(source string) string {
	for prefix, mark := range map[string]string{"npm:": "@", "pypi:": "=="} {
		if !strings.HasPrefix(source, prefix) {
			continue
		}
		reference := strings.TrimPrefix(source, prefix)
		if at := strings.LastIndex(reference[min(1, len(reference)):], mark); at >= 0 {
			return prefix + reference[:at+1]
		}
	}
	return source
}

// restoreRegistry carries an ability's history over to its new version.
func (s *Service) restoreRegistry(old store.Ability, version string) {
	row, err := s.core.Ability(old.Name)
	if err != nil {
		return
	}
	row.Uses, row.Installed, row.Version = old.Uses, old.Installed, version
	s.core.PutAbility(row)
}

// abilityBackup holds what is needed to put an ability back exactly
// as it was.
type abilityBackup struct {
	row      store.Ability
	parts    []store.Ability
	manifest *Manifest
	dir      string            // a temporary copy of its files
	files    map[string]string // original path -> copy
}

func (s *Service) backup(row store.Ability) (*abilityBackup, error) {
	dir, err := os.MkdirTemp(s.layout.State, "update-backup-")
	if err != nil {
		return nil, err
	}
	backup := &abilityBackup{row: row, dir: dir, files: map[string]string{}}
	backup.parts, _ = s.core.AbilityParts(row.Name)

	keep := func(path string) error {
		stat, err := os.Stat(path)
		if err != nil {
			return nil // nothing to keep
		}
		copyPath := filepath.Join(dir, fmt.Sprint(len(backup.files)))
		backup.files[path] = copyPath
		if stat.IsDir() {
			return s.copyConfined(path, copyPath)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(copyPath, data, stat.Mode())
	}

	names := []store.Ability{row}
	names = append(names, backup.parts...)
	for _, item := range names {
		switch item.Kind {
		case store.CapSkill:
			err = keep(filepath.Join(s.layout.StateSkills(), item.Name))
		case store.CapMCP:
			if manifest, ok := s.manifest(item.Name); ok && item.Name == row.Name {
				backup.manifest = manifest
			}
			// The box's own definition is kept too: when the
			// ability is its box's only content, removing it
			// deletes the whole runtime folder.
			for _, path := range []string{
				s.manifestPath(item.Box, item.Name),
				s.stepPath(item.Box, item.Name),
				filepath.Join(s.runtimeBoxDir(item.Box), BoxFile),
			} {
				if err = keep(path); err != nil {
					break
				}
			}
		case store.CapPlugin:
			err = keep(s.pluginFilesDir(item.Name))
		}
		if err != nil {
			backup.discard()
			return nil, err
		}
	}
	return backup, nil
}

func (b *abilityBackup) discard() { os.RemoveAll(b.dir) }

// spec returns the saved box.yaml of a box made at runtime, or
// nil when none was saved or it cannot be read.
func (b *abilityBackup) spec(s *Service, box string) *boxFile {
	saved, ok := b.files[filepath.Join(s.runtimeBoxDir(box), BoxFile)]
	if !ok {
		return nil
	}
	data, err := os.ReadFile(saved)
	if err != nil {
		return nil
	}
	spec, contract, err := ParseBoxFile(data)
	if err != nil {
		return nil
	}
	return &boxFile{InstanceSpec: spec, Contract: contract}
}

// restore puts the saved files and registry rows back and rebuilds the
// boxes they belong to.
func (b *abilityBackup) restore(ctx context.Context, s *Service) error {
	for original, saved := range b.files {
		if err := s.removeConfined(original); err != nil {
			return err
		}
		stat, err := os.Stat(saved)
		if err != nil {
			return err
		}
		if stat.IsDir() {
			if err := s.copyConfined(saved, original); err != nil {
				return err
			}
			continue
		}
		data, err := os.ReadFile(saved)
		if err != nil {
			return err
		}
		if err := writeFileIn(original, data, stat.Mode()); err != nil {
			return err
		}
	}

	boxes := map[string]bool{}
	for _, row := range append([]store.Ability{b.row}, b.parts...) {
		if err := s.core.PutAbility(row); err != nil {
			return err
		}
		if row.Kind == store.CapMCP && row.Box != "" {
			boxes[row.Box] = true
		}
	}
	s.Refresh(true)
	for _, box := range slices.Sorted(maps.Keys(boxes)) {
		if err := s.Rebuild(ctx, box, false); err != nil {
			return err
		}
	}
	s.Refresh(true)
	s.indexPending(ctx)
	return nil
}
