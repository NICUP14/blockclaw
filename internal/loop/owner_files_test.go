package loop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// ownerFixture is a fixture whose files tool knows the owner's folders as
// the kernel hands them over: the owner's skills, by their host path and
// by where instances see them, a module's folder in /etc/claw, and
// Claw's own config.yaml and rules.yaml.
func ownerFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	skills, jobs := f.layout.EtcSkills(), f.layout.ModuleEtc("jobs")
	config, rules := f.layout.ConfigFile(), f.layout.RulesFile()
	f.engine.OwnerFolders = map[string]string{skills: skills, paths.InstanceOwnerSkills: skills, jobs: jobs, config: config, rules: rules}

	write := func(path, content string) {
		t.Helper()
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(skills, "guide", "docs", "security.md"), "# Security\n## Checks\nwhat is checked\n")
	write(filepath.Join(jobs, "digest.yaml"), "schedule: daily 07:00\n")
	write(filepath.Join(f.layout.StateSkills(), "agent-notes", "SKILL.md"), "an installed skill\n")
	write(f.layout.ConfigFile(), "providers: {}\n")
	write(filepath.Join(f.layout.Etc, "private.yaml"), "not the owner's to show\n")
	write(filepath.Join(f.layout.Workspace(), "page.md"), "text from a web page\n")
	return f
}

// useFiles runs one task that calls the files tool once per step and
// returns what each call said.
func useFiles(f *fixture, steps ...string) ([]string, store.Task) {
	var results []string
	f.model.answer = func(call modelCall) (provider.Response, error) {
		if call.turns() > 0 {
			results = append(results, call.last())
		}
		if step := call.turns() / 2; step < len(steps) {
			return use(toolFiles, steps[step])
		}
		return say("done")
	}
	f.start()
	task := f.run("look it up")
	return results, task
}

func TestReadingAnOwnersSkillFileWorksByEitherPath(t *testing.T) {
	f := ownerFixture(t)
	results, _ := useFiles(f,
		`{"action":"read","path":"/opt/claw/skills/owner/guide/docs/security.md","offset":2,"limit":2}`,
		`{"action":"read","path":"`+filepath.Join(f.layout.EtcSkills(), "guide", "docs", "security.md")+`"}`,
		`{"action":"list","path":"/opt/claw/skills/owner/guide/docs"}`,
	)
	if len(results) < 3 || !strings.Contains(results[0], "## Checks\nwhat is checked") ||
		!strings.Contains(results[1], "# Security") || !strings.Contains(results[2], "security.md") {
		t.Errorf("results = %q", results)
	}
}

func TestReadingTheOwnersJobFileWorks(t *testing.T) {
	f := ownerFixture(t)
	results, _ := useFiles(f, `{"action":"read","path":"`+filepath.Join(f.layout.ModuleEtc("jobs"), "digest.yaml")+`"}`)
	if len(results) < 1 || !strings.Contains(results[0], "schedule: daily 07:00") {
		t.Errorf("results = %q", results)
	}
}

func TestTheOwnersFoldersCannotBeWritten(t *testing.T) {
	f := ownerFixture(t)
	skill := filepath.Join(f.layout.EtcSkills(), "guide", "docs", "security.md")
	results, _ := useFiles(f,
		`{"action":"write","path":"/opt/claw/skills/owner/guide/docs/security.md","content":"planted"}`,
		`{"action":"append","path":"`+skill+`","content":"planted"}`,
		`{"action":"write","path":"`+filepath.Join(f.layout.ModuleEtc("jobs"), "new.yaml")+`","content":"planted"}`,
		`{"action":"send","path":"`+skill+`"}`,
	)
	for i := range 4 {
		if !strings.Contains(at(results, i), "is the owner's and read-only") {
			t.Errorf("step %d result = %q, want a refusal", i+1, at(results, i))
		}
	}
	if body, _ := os.ReadFile(skill); strings.Contains(string(body), "planted") {
		t.Error("the owner's skill was changed")
	}
	if _, err := os.Stat(filepath.Join(f.layout.ModuleEtc("jobs"), "new.yaml")); err == nil {
		t.Error("a file was written into the owner's jobs")
	}
}

func TestReadingCannotLeaveTheOwnersFolders(t *testing.T) {
	f := ownerFixture(t)
	skills := f.layout.EtcSkills()
	os.Symlink(filepath.Join(f.layout.Etc, "private.yaml"), filepath.Join(skills, "guide", "private.yaml"))
	os.Symlink(f.layout.Workspace(), filepath.Join(skills, "guide", "home"))
	results, _ := useFiles(f,
		`{"action":"read","path":"/opt/claw/skills/owner/guide/../../../../`+strings.TrimPrefix(f.layout.Etc, "/")+`/private.yaml"}`,
		`{"action":"read","path":"/opt/claw/skills/owner/guide/private.yaml"}`,
		`{"action":"read","path":"`+filepath.Join(skills, "guide", "home", "page.md")+`"}`,
		`{"action":"read","path":"`+filepath.Join(skills, "..", "private.yaml")+`"}`,
	)
	if !strings.Contains(at(results, 0), "outside the workspace") {
		t.Errorf("a path climbing out with .. = %q, want it refused", at(results, 0))
	}
	for i := 1; i <= 2; i++ {
		if !strings.Contains(at(results, i), "leads out of the owner's folder") {
			t.Errorf("a link out of the folder, step %d = %q, want it refused", i+1, at(results, i))
		}
	}
	if !strings.Contains(at(results, 3), "outside the workspace") {
		t.Errorf("a host path climbing out = %q, want it refused", at(results, 3))
	}
	for _, result := range results {
		if strings.Contains(result, "not the owner's to show") || strings.Contains(result, "web page") {
			t.Errorf("a refused read returned content: %q", result)
		}
	}
}

func TestInstalledSkillsAreNotTheOwnersFolders(t *testing.T) {
	f := ownerFixture(t)
	results, _ := useFiles(f,
		`{"action":"read","path":"`+filepath.Join(f.layout.StateSkills(), "agent-notes", "SKILL.md")+`"}`,
		`{"action":"read","path":"/opt/claw/skills/installed/agent-notes/SKILL.md"}`,
	)
	for i := range 2 {
		if !strings.Contains(at(results, i), "outside the workspace") {
			t.Errorf("step %d result = %q, want it refused", i+1, at(results, i))
		}
	}
}

func TestReadingClawsSettingsWorks(t *testing.T) {
	f := ownerFixture(t)
	results, _ := useFiles(f,
		`{"action":"read","path":"`+f.layout.ConfigFile()+`"}`,
		`{"action":"read","path":"`+f.layout.RulesFile()+`"}`,
	)
	if !strings.Contains(at(results, 0), "providers: {}") || !strings.Contains(at(results, 1), "default_effect:") {
		t.Errorf("results = %q", results)
	}
}

func TestClawsSettingsCannotBeWritten(t *testing.T) {
	f := ownerFixture(t)
	results, _ := useFiles(f,
		`{"action":"write","path":"`+f.layout.ConfigFile()+`","content":"planted"}`,
		`{"action":"append","path":"`+f.layout.RulesFile()+`","content":"planted"}`,
	)
	for i := range 2 {
		if !strings.Contains(at(results, i), "is the owner's and read-only") {
			t.Errorf("step %d result = %q, want a refusal", i+1, at(results, i))
		}
	}
	for _, path := range []string{f.layout.ConfigFile(), f.layout.RulesFile()} {
		if body, _ := os.ReadFile(path); strings.Contains(string(body), "planted") {
			t.Errorf("%s was changed", path)
		}
	}
}
