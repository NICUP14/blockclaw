package abilities

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"blockclaw/internal/paths"
)

// Snapshot is everything installed on disk at one moment: the manifests,
// the boxes they live in, and the skills.
type Snapshot struct {
	// Manifests holds every MCP ability by name, protected and box.
	Manifests map[string]*Manifest
	// Boxes holds the boxes by name.
	Boxes map[string]*Box
	// Skills holds the skills by name.
	Skills map[string]*Skill
	// Problems lists files that could not be loaded. They do not stop the
	// rest from working; `claw doctor` reports them.
	Problems []error
}

// Scan reads the ability folders of a layout.
func Scan(layout paths.Layout) *Snapshot {
	snapshot := &Snapshot{
		Manifests: map[string]*Manifest{},
		Boxes:     map[string]*Box{},
		Skills:    map[string]*Skill{},
	}
	// The boxes first, which protected abilities may name; then the
	// protected abilities, whose names win over the boxes'.
	snapshot.scanBoxes(layout.EtcBoxes(), layout.StateBoxes())
	snapshot.scanProtected(layout.ProtectedAbilities())
	for _, name := range sortedNames(snapshot.Boxes) {
		for _, manifest := range snapshot.Boxes[name].Manifests {
			if manifest.Zone == ZoneBox {
				snapshot.addManifest(manifest)
			}
		}
	}
	// Later folders win, so a skill in /etc/claw/skills shadows an
	// installed one of the same name. Skills come only from these two
	// folders, which no instance can write to: a skill the agent wrote
	// reaches the catalog through abilities.install, which records who
	// installed it.
	snapshot.scanSkills(layout.StateSkills(), layout.EtcSkills())
	return snapshot
}

func (s *Snapshot) scanProtected(dir string) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
	sort.Strings(files)
	for _, path := range files {
		manifest, err := LoadManifest(path, ZoneProtected, "")
		if err != nil {
			s.Problems = append(s.Problems, err)
			continue
		}
		if manifest.Box == "" { // a remote server
			s.addManifest(manifest)
			continue
		}
		// Its server holds secrets, so it runs only where root allowed
		// them, beside nothing the agent installed (loadBox).
		box, ok := s.Boxes[manifest.Box]
		if !ok || !box.Spec.AllowsSecrets() {
			s.Problems = append(s.Problems, fmt.Errorf("%s: the box %q is not one of root's boxes that allow secrets "+
				"(secrets: %s in /etc/claw/boxes/%s/%s)", path, manifest.Box, SecretsAllowed, manifest.Box, BoxFile))
			continue
		}
		if s.addManifest(manifest) {
			box.Manifests = append(box.Manifests, manifest)
		}
	}
}

func (s *Snapshot) scanBoxes(shippedRoot, runtimeRoot string) {
	names := map[string]bool{}
	for _, name := range append(subdirectories(shippedRoot), subdirectories(runtimeRoot)...) {
		names[name] = true
	}
	for _, name := range sortedNames(names) {
		if !ValidName(name) {
			s.Problems = append(s.Problems, fmt.Errorf("box folder %q is not a valid box name", name))
			continue
		}
		box, problems := loadBox(name, filepath.Join(shippedRoot, name), filepath.Join(runtimeRoot, name))
		s.Problems = append(s.Problems, problems...)
		if box == nil {
			continue
		}
		s.Boxes[name] = box
	}
}

// addManifest adds a manifest, unless another already has its name.
func (s *Snapshot) addManifest(manifest *Manifest) bool {
	if earlier, duplicate := s.Manifests[manifest.Name]; duplicate {
		s.Problems = append(s.Problems, fmt.Errorf("%s: ability %q is already defined in %s", manifest.Path, manifest.Name, earlier.Path))
		return false
	}
	s.Manifests[manifest.Name] = manifest
	return true
}

func (s *Snapshot) scanSkills(roots ...string) {
	for _, root := range roots {
		for _, name := range subdirectories(root) {
			dir := filepath.Join(root, name)
			if !fileExists(filepath.Join(dir, SkillFile)) {
				continue
			}
			skill, err := LoadSkill(dir)
			if err != nil {
				s.Problems = append(s.Problems, err)
				continue
			}
			s.Skills[skill.Name] = skill
		}
	}
}

// Signature summarises the ability folders of a layout by path, size
// and modification time. Two equal signatures mean nothing was installed,
// removed or edited in between, which lets the kernel poll cheaply.
func Signature(layout paths.Layout) string {
	hash := sha256.New()
	for _, root := range []string{
		layout.ProtectedAbilities(), layout.EtcBoxes(), layout.StateBoxes(),
		layout.EtcSkills(), layout.StateSkills(),
	} {
		filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil // a missing folder simply contributes nothing
			}
			if entry.IsDir() {
				return nil
			}
			name := entry.Name()
			if !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".sh") && name != SkillFile {
				return nil
			}
			if info, err := entry.Info(); err == nil {
				fmt.Fprintf(hash, "%s\x00%d\x00%d\n", path, info.Size(), info.ModTime().UnixNano())
			}
			return nil
		})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func sortedNames[V any](set map[string]V) []string {
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ensureDir creates a directory that only the kernel's user may enter.
func ensureDir(dir string) error { return os.MkdirAll(dir, 0o700) }
