package abilities

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Files that make up a box folder.
const (
	// BoxFile describes the box's instance.
	BoxFile = "box.yaml"
	// RecipeFile holds the install steps that ship with the box.
	RecipeFile = "recipe.sh"
	// BoxParts is the folder of drop-ins of box.yaml, in root's
	// box folder only: a block that runs in one of Claw's own
	// boxes adds its part there, as <block>.yaml, holding its
	// description and skills and nothing else. blocks/install copies
	// it from the block's own box.yaml, as root.
	BoxParts = "box.d"
	// RecipeSteps is the folder of install steps added to a box's
	// recipe, one file per block or ability, so removing one is
	// deleting its file and rebuilding. Root's (a block's, in
	// /etc/claw/boxes/<box>/recipe.d) run before those
	// installed at runtime.
	RecipeSteps = "recipe.d"
	// SourceFolder holds the files a recipe of root's installs from (code,
	// configuration, unit files): src/ beside recipe.sh, and
	// recipe.d/<step>/ beside a step. They are copied into the instance
	// before the script runs (pushSource), which finds them at
	// $CLAW_SRC. What the agent installs at runtime has none.
	SourceFolder = "src"
)

// Instance types.
const (
	InstanceContainer = "container"
	InstanceVM        = "vm"
)

// InstanceSpec is box.yaml: what kind of machine a box runs in.
type InstanceSpec struct {
	// Type is InstanceContainer or InstanceVM.
	Type string `yaml:"type"`
	// Image is the base image, such as "images:debian/13".
	Image string `yaml:"image"`
	// Internet turns outside network access on. It is off unless a
	// box's tools need it; the link to the kernel always stays.
	Internet bool `yaml:"internet"`
	// CPU, Memory and Disk are optional limits ("4", "4GiB", "20GiB").
	CPU    int    `yaml:"cpu,omitempty"`
	Memory string `yaml:"memory,omitempty"`
	Disk   string `yaml:"disk,omitempty"`
	// Workspace is WorkspaceReadOnly (also when empty) or
	// WorkspaceReadWrite. Only a box in root's folder may have a
	// writable workspace.
	Workspace string `yaml:"workspace,omitempty"`
	// Expose lists ports of the instance that Claw offers on the
	// host's 127.0.0.1 at the same number, such as a remote view. Only a
	// box in root's folder may expose ports.
	Expose []int `yaml:"expose,omitempty"`
	// Secrets is SecretsAllowed when the servers of root's protected
	// manifests may run here and receive secrets at their start. Only a
	// box in root's folder may allow it, and no code of the agent's
	// runs in one: shell refuses it, abilities.install does not install into it,
	// and its runtime folder is ignored.
	Secrets string `yaml:"secrets,omitempty"`
}

// SecretsAllowed is the one value of box.yaml's secrets.
const SecretsAllowed = "allowed"

// AllowsSecrets reports whether servers in the box may receive
// secrets at their start.
func (s InstanceSpec) AllowsSecrets() bool { return s.Secrets == SecretsAllowed }

// How a box's instance mounts the workspace.
const (
	WorkspaceReadOnly  = "read-only"
	WorkspaceReadWrite = "read-write"
)

// WritableWorkspace reports whether the box's instance may write the
// whole workspace.
func (s InstanceSpec) WritableWorkspace() bool { return s.Workspace == WorkspaceReadWrite }

// protectedOnly names what a box.yaml may only ask for in root's
// folder, or "" when it asks for none of it.
func (s InstanceSpec) protectedOnly() string {
	switch {
	case s.WritableWorkspace():
		return "workspace: " + WorkspaceReadWrite
	case len(s.Expose) > 0:
		return "expose"
	case s.AllowsSecrets():
		return "secrets: " + SecretsAllowed
	}
	return ""
}

// DefaultInstanceSpec is what a box created on demand starts from.
func DefaultInstanceSpec() InstanceSpec {
	return InstanceSpec{Type: InstanceContainer, Image: "images:debian/13"}
}

// Contract is what a box.yaml says the box is for: one line that
// describes it, which is its tool's description, and the skills that go
// with it, by name. Its tools are not listed: they come from the
// abilities installed in it. The skills follow the open Agent Skills
// format unchanged; the catalog shows each one's own description.
type Contract struct {
	Description string   `yaml:"description,omitempty"`
	Skills      []string `yaml:"skills,omitempty"`
	// Parts are the descriptions of root's drop-ins (BoxParts), each
	// headed by the drop-in's name: lines added after the description.
	Parts []string `yaml:"-"`
}

// FullDescription is the description with the drop-ins' lines after it,
// one per line: the box tool's description.
func (c Contract) FullDescription() string {
	return strings.TrimSpace(strings.Join(append([]string{c.Description}, c.Parts...), "\n"))
}

// boxFile is the whole of a box.yaml: the instance it runs in and
// its contract. They are kept apart because only the instance decides
// whether the box must be rebuilt (recipeFingerprint).
type boxFile struct {
	InstanceSpec `yaml:",inline"`
	Contract     `yaml:",inline"`
}

// Box is one box: an instance, the recipe that builds
// it and the abilities that live in it.
//
// A box can have two folders. The one under /etc/claw ships with
// Claw or was put there by the owner; the one under /var/lib/claw
// holds what was installed at runtime. They are merged here.
type Box struct {
	Name string
	Spec InstanceSpec
	// Contract is the box's description and skills: root's, with the
	// skills installed at runtime added. What the agent adds never changes
	// root's description or drops one of root's skills.
	Contract Contract
	// Recipe is the path of recipe.sh, or "" when the box has none.
	Recipe string
	// Steps are the install steps added to the recipe, in the order they
	// run: root's first, then those installed at runtime.
	Steps []string
	// Sources maps the recipe and each of root's steps that has one to its
	// folder of files (SourceFolder).
	Sources map[string]string
	// Manifests are the abilities in the box.
	Manifests []*Manifest
	// Shipped reports that the box has a folder under /etc/claw,
	// so it stays even when nothing installed at runtime is left in it.
	Shipped bool
	// Broken is set when the box.yaml that decides its machine
	// cannot be read. Such a box is neither built nor deleted: its
	// instance is kept as it is until the file is fixed, because a wrong
	// guess (the default machine) would recreate it, losing what it holds.
	// It happens when an older kernel reads a newer file during an update.
	Broken error
}

// ParseInstanceSpec decodes and validates a box.yaml, and returns the
// instance it describes.
func ParseInstanceSpec(data []byte) (InstanceSpec, error) {
	spec, _, err := ParseBoxFile(data)
	return spec, err
}

// ParseBoxFile decodes and validates a box.yaml: the instance
// and the contract.
func ParseBoxFile(data []byte) (InstanceSpec, Contract, error) {
	file := boxFile{InstanceSpec: DefaultInstanceSpec()}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&file); err != nil && !errors.Is(err, io.EOF) {
		return file.InstanceSpec, Contract{}, errors.New(strings.TrimPrefix(err.Error(), "yaml: "))
	}
	file.Description = strings.TrimSpace(file.Description)
	if strings.ContainsAny(file.Description, "\r\n") {
		return file.InstanceSpec, Contract{}, errors.New("description must be one line")
	}
	for _, skill := range file.Skills {
		if !ValidName(skill) {
			return file.InstanceSpec, Contract{}, fmt.Errorf("skills: %q is not a skill name (lower-case letters, digits and dashes)", skill)
		}
	}
	spec, err := validSpec(file.InstanceSpec)
	return spec, file.Contract, err
}

// validSpec checks an instance's definition.
func validSpec(spec InstanceSpec) (InstanceSpec, error) {
	if spec.Type != InstanceContainer && spec.Type != InstanceVM {
		return spec, fmt.Errorf("type %q must be container or vm", spec.Type)
	}
	if spec.Image == "" {
		return spec, errors.New("image is required")
	}
	if spec.CPU < 0 {
		return spec, errors.New("cpu cannot be negative")
	}
	if spec.Workspace != "" && spec.Workspace != WorkspaceReadOnly && spec.Workspace != WorkspaceReadWrite {
		return spec, fmt.Errorf("workspace %q must be %s or %s", spec.Workspace, WorkspaceReadOnly, WorkspaceReadWrite)
	}
	if spec.Secrets != "" && !spec.AllowsSecrets() {
		return spec, fmt.Errorf("secrets %q can only be %s", spec.Secrets, SecretsAllowed)
	}
	seen := map[int]bool{}
	for _, port := range spec.Expose {
		if port < 1 || port > 65535 || seen[port] {
			return spec, fmt.Errorf("expose %d is not a port, or is listed twice", port)
		}
		seen[port] = true
	}
	return spec, nil
}

// Encode writes the spec as YAML.
func (s InstanceSpec) Encode() ([]byte, error) { return yaml.Marshal(s) }

// encodeBoxFile writes a whole box.yaml.
func encodeBoxFile(spec InstanceSpec, contract Contract) ([]byte, error) {
	return yaml.Marshal(boxFile{InstanceSpec: spec, Contract: contract})
}

// merge adds a runtime contract to root's: root's description stands when
// it has one, and the runtime skills join root's.
func (c Contract) merge(runtime Contract) Contract {
	merged := Contract{Description: c.Description, Skills: append([]string(nil), c.Skills...), Parts: append(append([]string(nil), c.Parts...), runtime.Parts...)}
	if merged.Description == "" {
		merged.Description = runtime.Description
	}
	for _, skill := range runtime.Skills {
		if !slices.Contains(merged.Skills, skill) {
			merged.Skills = append(merged.Skills, skill)
		}
	}
	return merged
}

// loadBox merges a box's folders. Either may be missing, but not
// both. Problems with single manifests are returned separately so one
// broken file does not hide the rest of the box.
func loadBox(name, shippedDir, runtimeDir string) (*Box, []error) {
	box := &Box{Name: name, Spec: DefaultInstanceSpec(), Sources: map[string]string{}}
	var problems []error

	specFound := false
	var shippedContract, runtimeContract Contract
	unreadable := map[string]error{}
	for _, dir := range []string{runtimeDir, shippedDir} { // the shipped spec wins
		data, err := os.ReadFile(filepath.Join(dir, BoxFile))
		if err != nil {
			continue
		}
		spec, contract, err := ParseBoxFile(data)
		if err != nil {
			err = fmt.Errorf("%s: %w", filepath.Join(dir, BoxFile), err)
			problems = append(problems, err)
			unreadable[dir] = err
			continue
		}
		// Trust follows where the file lives: what only root may grant is
		// ignored in a folder the agent can write.
		if asked := spec.protectedOnly(); asked != "" && dir == runtimeDir {
			problems = append(problems, fmt.Errorf("%s: %s is honoured only in a box folder under /etc/claw/boxes; ignored",
				filepath.Join(dir, BoxFile), asked))
			spec.Workspace, spec.Expose, spec.Secrets = "", nil, ""
		}
		if dir == runtimeDir {
			runtimeContract = contract
		} else {
			shippedContract = contract
		}
		box.Spec, specFound = spec, true
	}
	// The file that decides the machine is root's when root has one, else
	// the runtime one. When that file cannot be read, nothing is guessed.
	if err, ok := unreadable[shippedDir]; ok {
		box.Broken = err
	} else if err, ok := unreadable[runtimeDir]; ok && !fileExists(filepath.Join(shippedDir, BoxFile)) {
		box.Broken = err
	}

	if info, err := os.Stat(shippedDir); err == nil && info.IsDir() {
		box.Shipped = true
		if recipe := filepath.Join(shippedDir, RecipeFile); fileExists(recipe) {
			box.Recipe = recipe
			if source := filepath.Join(shippedDir, SourceFolder); dirExists(source) {
				box.Sources[recipe] = source
			}
		}
	}
	// A box that allows secrets is root's alone: nothing installed at
	// runtime is built into it or runs in it.
	dirs := []string{shippedDir, runtimeDir}
	if box.Spec.AllowsSecrets() {
		dirs = dirs[:1]
		if leftovers := runtimeAdditions(runtimeDir); len(leftovers) > 0 {
			problems = append(problems, fmt.Errorf("%s: the %s box allows secrets, so nothing installed at runtime is used in it; ignored: %s",
				runtimeDir, name, strings.Join(leftovers, ", ")))
		}
	}
	parts, partProblems := boxParts(filepath.Join(shippedDir, BoxParts))
	problems = append(problems, partProblems...)
	shippedContract = shippedContract.merge(parts)
	box.Contract = shippedContract
	if len(dirs) > 1 {
		box.Contract = shippedContract.merge(runtimeContract)
	}
	for _, dir := range dirs {
		steps, _ := filepath.Glob(filepath.Join(dir, RecipeSteps, "*.sh"))
		sort.Strings(steps)
		box.Steps = append(box.Steps, steps...)
		// Only root's steps bring files: the agent's are one script each.
		for _, step := range steps {
			if source := strings.TrimSuffix(step, ".sh"); dir == shippedDir && dirExists(source) {
				box.Sources[step] = source
			}
		}
	}

	seen := map[string]string{}
	for _, dir := range dirs {
		paths, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
		sort.Strings(paths)
		for _, path := range paths {
			if filepath.Base(path) == BoxFile {
				continue
			}
			manifest, err := LoadManifest(path, ZoneBox, name)
			if err != nil {
				problems = append(problems, err)
				continue
			}
			// A cli transport runs whatever arguments the agent writes.
			if manifest.Transport.Kind == TransportCLI && box.Spec.AllowsSecrets() {
				problems = append(problems, fmt.Errorf("%s: the %s box allows secrets, so it runs no command-line programs for the agent; ignored", path, name))
				continue
			}
			if earlier, duplicate := seen[manifest.Name]; duplicate {
				problems = append(problems, fmt.Errorf("%s: ability %q is already defined in %s", path, manifest.Name, earlier))
				continue
			}
			seen[manifest.Name] = path
			box.Manifests = append(box.Manifests, manifest)
		}
	}

	if !specFound && !box.Shipped && len(box.Manifests) == 0 && len(box.Steps) == 0 {
		return nil, problems
	}
	return box, problems
}

// boxParts reads the drop-ins in a box's box.d folder, in
// the order of their file names: their skills, and their descriptions
// headed by their names.
func boxParts(dir string) (Contract, []error) {
	var joined Contract
	var problems []error
	paths, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
	sort.Strings(paths)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		part, err := ParseBoxPart(data)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w; ignored", path, err))
			continue
		}
		joined = joined.merge(Contract{Skills: part.Skills})
		if part.Description != "" {
			joined.Parts = append(joined.Parts, partName(strings.TrimSuffix(filepath.Base(path), ".yaml"))+": "+part.Description)
		}
	}
	return joined, problems
}

// ParseBoxPart decodes and checks a drop-in of box.yaml: a
// description and skills, and nothing else.
func ParseBoxPart(data []byte) (Contract, error) {
	var part Contract
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&part); err != nil && !errors.Is(err, io.EOF) {
		return Contract{}, fmt.Errorf("%s (a drop-in holds description and skills, nothing else)", strings.TrimPrefix(err.Error(), "yaml: "))
	}
	part.Description = strings.TrimSpace(part.Description)
	if strings.ContainsAny(part.Description, "\r\n") {
		return Contract{}, errors.New("description must be one line")
	}
	for _, skill := range part.Skills {
		if !ValidName(skill) {
			return Contract{}, fmt.Errorf("skills: %q is not a skill name (lower-case letters, digits and dashes)", skill)
		}
	}
	return part, nil
}

// partName writes a drop-in's file name as the head of its line:
// "notes" becomes "Notes".
func partName(name string) string {
	if name == "" {
		return name
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// runtimeAdditions lists what was installed at runtime into a box's
// folder: its manifests and recipe steps.
func runtimeAdditions(dir string) []string {
	manifests, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
	steps, _ := filepath.Glob(filepath.Join(dir, RecipeSteps, "*.sh"))
	var found []string
	for _, path := range append(manifests, steps...) {
		if filepath.Base(path) != BoxFile {
			found = append(found, filepath.Base(path))
		}
	}
	return found
}

// scripts lists what a build runs after the base setup, in order: the
// recipe, then the steps.
func (c *Box) scripts() []string {
	if c.Recipe == "" {
		return c.Steps
	}
	return append([]string{c.Recipe}, c.Steps...)
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// subdirectories lists the names of the folders directly inside dir.
func subdirectories(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			names = append(names, entry.Name())
		}
	}
	return names
}
