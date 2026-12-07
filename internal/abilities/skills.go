package abilities

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"blockclaw/internal/paths"
	"blockclaw/internal/textutil"
)

// SkillFile is the file that makes a folder a skill, as in the open Agent
// Skills format.
const SkillFile = "SKILL.md"

// byteOrderMark is what some editors put at the start of a UTF-8 file.
const byteOrderMark = "\ufeff"

// maxCatalogDescription bounds a skill's line in a list of skills: the limit
// the Agent Skills format sets for a description, so a skill written for
// it is never cut.
const maxCatalogDescription = 1024

// Skill is a folder of instructions (and optionally scripts and reference
// files) that teaches the agent how to approach a kind of request.
type Skill struct {
	Name        string
	Description string
	// Dir is the skill's folder.
	Dir string
}

// LoadSkill reads the name and description of the skill in dir.
func LoadSkill(dir string) (*Skill, error) {
	data, err := os.ReadFile(filepath.Join(dir, SkillFile))
	if err != nil {
		return nil, err
	}
	name, description, _, err := ParseSkillFile(dir, data)
	if err != nil {
		return nil, err
	}
	return &Skill{Name: name, Description: description, Dir: dir}, nil
}

// ParseSkillFile reads a SKILL.md: its name and description from its front
// matter, and its instructions. A skill embedded in Claw, such as a
// module's, is read with it; dir names the skill's folder, the name it has
// when its front matter gives none.
func ParseSkillFile(dir string, data []byte) (name, description, body string, err error) {
	front, body := splitFrontMatter(string(data))
	var header struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal([]byte(front), &header); err != nil {
		return "", "", "", fmt.Errorf("%s: its front matter is not valid YAML: %w", filepath.Join(dir, SkillFile), err)
	}
	name = textutil.Or(header.Name, filepath.Base(dir))
	if !ValidName(name) {
		return "", "", "", fmt.Errorf("%s: skill name %q must be lower-case letters, digits and dashes", dir, name)
	}
	description = textutil.OneLine(header.Description, maxCatalogDescription)
	if description == "" {
		return "", "", "", fmt.Errorf("%s: the skill needs a description in its front matter", filepath.Join(dir, SkillFile))
	}
	return name, description, strings.TrimSpace(body), nil
}

// Body returns the skill's instructions: SKILL.md without its front matter.
func (s *Skill) Body() (string, error) {
	data, err := os.ReadFile(filepath.Join(s.Dir, SkillFile))
	if err != nil {
		return "", err
	}
	_, body := splitFrontMatter(string(data))
	return strings.TrimSpace(body), nil
}

// Files lists the skill's other files, relative to its folder.
func (s *Skill) Files() ([]string, error) {
	var files []string
	err := filepath.WalkDir(s.Dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || entry.Name() == SkillFile {
			return nil
		}
		relative, err := filepath.Rel(s.Dir, path)
		if err != nil {
			return err
		}
		files = append(files, relative)
		return nil
	})
	sort.Strings(files)
	return files, err
}

// splitFrontMatter separates the YAML block between two "---" lines at the
// top of a markdown file from the text that follows it.
func splitFrontMatter(text string) (front, body string) {
	text = strings.TrimPrefix(text, byteOrderMark)
	normalised := strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(normalised, "---\n") {
		return "", normalised
	}
	rest := normalised[len("---\n"):]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", normalised
	}
	front = rest[:end]
	body = rest[end+len("\n---"):]
	// Drop the remainder of the closing line.
	if newline := strings.Index(body, "\n"); newline >= 0 {
		body = body[newline+1:]
	} else {
		body = ""
	}
	return front, body
}

// WrapLooseSkill turns a single markdown file of instructions into a skill
// folder at dir. The skill is named after the file and described by the
// file's first heading and first paragraph; both can be edited afterwards.
func WrapLooseSkill(markdownPath, dir string) (*Skill, error) {
	data, err := os.ReadFile(markdownPath)
	if err != nil {
		return nil, err
	}
	name := skillNameFromFile(markdownPath)
	if !ValidName(name) {
		return nil, fmt.Errorf("cannot derive a skill name from the file name %q", filepath.Base(markdownPath))
	}

	_, body := splitFrontMatter(string(data))
	description := describeMarkdown(body)
	if description == "" {
		return nil, errors.New("the file has no text to describe the skill with")
	}

	header, err := yaml.Marshal(map[string]string{"name": name, "description": description})
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	content := "---\n" + string(header) + "---\n\n" + strings.TrimSpace(body) + "\n"
	if err := os.WriteFile(filepath.Join(dir, SkillFile), []byte(content), 0o644); err != nil {
		return nil, err
	}
	return LoadSkill(dir)
}

// skillNameFromFile derives a valid name from a file name:
// "Cut List_Notes.md" becomes "cut-list-notes".
func skillNameFromFile(path string) string {
	return slugName(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
}

// slugName turns free text into a valid ability name where possible:
// lower-case letters and digits, with every other run of characters
// replaced by one dash, starting with a letter. It returns "" when the
// text holds no letter to start with.
func slugName(text string) string {
	var name strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(text) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			name.WriteRune(r)
			lastDash = false
		case !lastDash:
			name.WriteByte('-')
			lastDash = true
		}
	}
	slug := strings.TrimLeft(strings.Trim(name.String(), "-"), "0123456789-")
	if len(slug) > 41 {
		slug = strings.TrimRight(slug[:41], "-")
	}
	return slug
}

// describeMarkdown builds a description from the first heading and the
// first paragraph of a markdown text.
func describeMarkdown(body string) string {
	var heading string
	var paragraph []string
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "#"):
			if heading == "" && len(paragraph) == 0 {
				heading = strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
				continue
			}
			if len(paragraph) > 0 {
				return joinDescription(heading, paragraph)
			}
		case trimmed == "":
			if len(paragraph) > 0 {
				return joinDescription(heading, paragraph)
			}
		default:
			paragraph = append(paragraph, trimmed)
		}
	}
	return joinDescription(heading, paragraph)
}

func joinDescription(heading string, paragraph []string) string {
	text := strings.Join(paragraph, " ")
	if heading != "" && text != "" {
		text = heading + ": " + text
	} else if heading != "" {
		text = heading
	}
	return textutil.OneLine(text, maxCatalogDescription)
}

// LoadSkill returns a skill's instructions for the model's context,
// together with where its files can be found inside the instances.
func (s *Service) LoadSkill(name string) (string, error) {
	s.mu.RLock()
	skill, ok := s.snapshot.Skills[strings.ToLower(strings.TrimSpace(name))]
	s.mu.RUnlock()
	if !ok || !s.enabled(skill.Name) || s.hiddenSkill(skill.Name) {
		return "", fmt.Errorf("there is no skill named %q; the list of skills and the boxes' catalogs name them", name)
	}
	body, err := skill.Body()
	if err != nil {
		return "", err
	}
	files, _ := skill.Files()
	_, own := s.agentsOwnSkill(skill.Name)
	own = own && skill.Dir == filepath.Join(s.layout.StateSkills(), skill.Name) // not one of the owner's of the same name
	dir, ok := s.instanceSkillDir(skill)
	if !ok || (len(files) == 0 && !own) {
		return body, nil
	}
	var note strings.Builder
	fmt.Fprintf(&note, "%s\n\n---\nThis skill's folder is %s inside every instance, read-only.", body, dir)
	if len(files) > 0 {
		// The files tool reads the owner's skills; the ones the agent
		// installed are not trusted for it, so they are read with the shell.
		reader := "shell"
		if strings.HasPrefix(dir, paths.InstanceOwnerSkills+"/") {
			reader = "files"
		}
		fmt.Fprintf(&note, " Its files:\n- %s\n"+
			"Read them there with the %s tool.",
			strings.Join(files, "\n- "), reader)
	}
	if own {
		// The agent may improve its own skills (skill-writing says how).
		note.WriteString("\nYou installed this skill.")
	}
	return note.String(), nil
}

// SkillText is a skill's description and its instructions as load_skill
// gives them, with where its files are, for a module's skills, which the
// kernel loads into every main task's start.
func (s *Service) SkillText(name string) (description, body string, err error) {
	s.mu.RLock()
	skill, ok := s.snapshot.Skills[name]
	s.mu.RUnlock()
	if !ok {
		return "", "", fmt.Errorf("there is no skill named %q", name)
	}
	body, err = s.LoadSkill(name)
	return skill.Description, body, err
}

// instanceSkillDir returns where instances see a skill's folder: the
// skill folders are mounted into every instance read-only, so a script is
// run from where it is installed and nothing in an instance can change it.
func (s *Service) instanceSkillDir(skill *Skill) (string, bool) {
	for _, mount := range []struct{ host, instance string }{
		{s.layout.EtcSkills(), paths.InstanceOwnerSkills},
		{s.layout.StateSkills(), paths.InstanceInstalledSkills},
	} {
		if relative, ok := below(mount.host, skill.Dir); ok {
			return path.Join(mount.instance, filepath.ToSlash(relative)), true
		}
	}
	return "", false
}

// below returns dir relative to root, if it lies inside it.
func below(root, dir string) (string, bool) {
	relative, err := filepath.Rel(root, dir)
	return relative, err == nil && relative != "." && filepath.IsLocal(relative)
}
