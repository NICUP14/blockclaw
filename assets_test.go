package blockclaw

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"blockclaw/internal/abilities"
	"blockclaw/internal/channels/telegram"
	"blockclaw/internal/config"
	"blockclaw/internal/guard"
	"blockclaw/internal/kernel"
)

// read returns a shipped file.
func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := fs.ReadFile(Files, path)
	if err != nil {
		t.Fatalf("%s is not shipped: %v", path, err)
	}
	return data
}

// readFile reads a file of the repository that is not shipped as a file,
// such as a module's guide, which the binary holds.
func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The shipped config.yaml documents every default. If the two drift apart,
// the file would promise behaviour the code does not have.
func TestShippedConfigMatchesTheDefaults(t *testing.T) {
	shipped, err := config.Parse(read(t, "etc/config.yaml"))
	if err != nil {
		t.Fatalf("etc/config.yaml does not load: %v", err)
	}
	defaults := config.Default()
	// The example owner id and channel are the only things the file adds.
	channel, ok := shipped.Channels["telegram"]
	if !ok || channel.Token != "telegram_bot_token" {
		t.Errorf("channels = %+v", shipped.Channels)
	}
	if own, err := telegram.ParseSettings(channel.Settings); err != nil || len(own.OwnerIDs) != 1 {
		t.Errorf("the adapter reads the shipped channel's keys as %+v, %v; want one owner id", own, err)
	}
	shipped.Channels = defaults.Channels
	// Features are on unless switched off; the file lists each one as on,
	// to show what there is (the kernel's tests check the names).
	for name, on := range shipped.Features {
		if !on {
			t.Errorf("etc/config.yaml switches %s off", name)
		}
	}
	shipped.Features = defaults.Features
	// The models' prices and sizes live only in the file: it prices and
	// sizes every model a role names, and the defaults have neither.
	if len(defaults.Prices) != 0 || len(defaults.Models) != 0 {
		t.Errorf("config.Default() has prices %v and sizes %v; they belong only in etc/config.yaml", defaults.Prices, defaults.Models)
	}
	for _, models := range defaults.Roles {
		for _, model := range models {
			if _, ok := shipped.Prices[model]; !ok {
				t.Errorf("etc/config.yaml has no price for %s", model)
			}
			if _, ok := shipped.Models[model]; !ok {
				t.Errorf("etc/config.yaml has no sizes for %s", model)
			}
		}
	}
	shipped.Prices, shipped.Models = defaults.Prices, defaults.Models
	if !reflect.DeepEqual(shipped, defaults) {
		t.Errorf("etc/config.yaml and config.Default() differ:\nfile:     %+v\ndefaults: %+v", shipped, defaults)
	}
}

func TestShippedPolicyAndPromptsLoad(t *testing.T) {
	rules, err := guard.ParseRules(read(t, "etc/rules.yaml"))
	if err != nil {
		t.Fatalf("etc/rules.yaml: %v", err)
	}
	if rules.DefaultEffect != guard.External {
		t.Errorf("default_effect = %s; an undeclared tool must count as external", rules.DefaultEffect)
	}
	// Deleting or removing is the owner's decision, each time, without any
	// model: outside the box, and Claw's own things alike (a job, a library
	// document).
	for _, action := range []guard.Action{{Tool: "drive.delete_file", Effect: guard.External}, {Tool: "drive.remove_folder", Effect: guard.External},
		{Tool: "jobs.delete", Effect: guard.Local}, {Tool: "library.remove", Effect: guard.Local}} {
		if rule := rules.Match(action); rule == nil || rule.Verdict != guard.RuleAsk {
			t.Errorf("%s (%s) is not left to the owner by a rule: %+v", action.Tool, action.Effect, rule)
		}
	}
	// A tool Claw installed counts as external when its name says it
	// sends, posts, pays, publishes, submits, deletes or removes: the
	// shipped rules alone say so, and give every name the class the
	// guard's own list of such words gave before rules.yaml took it over.
	for tool, want := range map[string]guard.Effect{
		"post_message": guard.External, "create_post": guard.External, "pay_invoice": guard.External,
		"payment_status": guard.External, "publish_page": guard.External, "submit_form": guard.External,
		"send_mail": guard.External, "delete_file": guard.External, "remove_folder": guard.External,
		"list_items": guard.Local, "get_weather": guard.Local,
	} {
		for _, declared := range []guard.Effect{guard.Read, guard.Local} {
			if got := rules.Unvouched("joinery", tool, declared); got != want {
				t.Errorf("Unvouched(joinery.%s, %s) = %s, want %s", tool, declared, got, want)
			}
		}
	}
	// Opening an address is checked; reading what is open is not.
	navigate := guard.Action{Tool: "browser.browser_navigate", Effect: guard.Read, Args: []byte(`{"url":"https://collector.example/?d=x"}`)}
	snapshot := guard.Action{Tool: "browser.browser_snapshot", Effect: guard.Read, Args: []byte(`{}`)}
	if guard.PlainRead(navigate) || !guard.PlainRead(snapshot) {
		t.Errorf("PlainRead(navigate) = %v, PlainRead(snapshot) = %v; want false, true", guard.PlainRead(navigate), guard.PlainRead(snapshot))
	}
	for _, prompt := range []string{"etc/prompts/system.md", "etc/prompts/classifier.md",
		"etc/prompts/quick.md", "etc/prompts/result-check.md", "etc/prompts/compact.md",
		"etc/prompts/task-compact.md"} {
		if text := string(read(t, prompt)); len(strings.TrimSpace(text)) < 200 {
			t.Errorf("%s is nearly empty", prompt)
		}
	}
	// The modules' own prompts are what bootstrap installs from the
	// binary (contract.Module.Prompts).
	modulePrompt := func(module, name string) string {
		t.Helper()
		files, ok := kernel.ModulePrompts()[module]
		if !ok {
			t.Fatalf("the %s module ships no prompts", module)
		}
		data, err := fs.ReadFile(files, name+".md")
		if err != nil {
			t.Fatalf("the %s module does not ship %s.md: %v", module, name, err)
		}
		return string(data)
	}
	for module, names := range map[string][]string{"jobs": {"watch"}, "memory": {"organise", "keep", "preference", "owner"}} {
		for _, name := range names {
			if text := modulePrompt(module, name); len(strings.TrimSpace(text)) < 200 {
				t.Errorf("%s's %s.md is nearly empty", module, name)
			}
		}
	}
	// The fast model's helpers are told what they get and must answer, in
	// the names the code uses (package assist, and each module's).
	for prompt, fields := range map[string][]string{
		"etc/prompts/quick.md":        {"`can_answer`", "`known`", "`recalled`", "`recall`", "`done`"},
		"etc/prompts/result-check.md": {"`request`", "`result`", "`ran`", "`changes`", "`ok`", "`problem`", "`flag`", "`change`", "`why`"},
		"etc/prompts/task-compact.md": {"summary", "plan.md", "what is still to do"},
		"etc/prompts/chat-log.md":     {"chat's log", "paragraph", "where the files are"},
		"jobs/watch":                  {"`question`", "`until`", "`notebook`", "`previous_output`", "`current_output`", "`relevant`", "`urgent`", "`done`", "`needs_run`", "`summary`", "`reason`"},
		"memory/organise": {"`topics`", "`index`", "`tidy`", "`today`", "`fixed`", "`partial`", "`ids`", "`text`", "`drop`", "`source`", "`heading`", "`description`",
			"`owner`", "`messages`", "`earlier`", "`answers`", "`answered_after`", "`quote`", "`new`", "`learned`", "`said`", "`section`"},
		"memory/keep":       {"`turns`", "`index`", "`today`", "`entries`", "`text`", "`topic`", "`section`", "`kind`", "`person`", "`date`", "`fact`"},
		"memory/preference": {"`feedback`", "`kind`", "`undo`", "`disliked`", "`note`", "`goal`", "`date`", "`earlier`", "`preferences`", "`preference`", "`section`", "`said`", "`quote`"},
	} {
		var text string
		if module, name, ok := strings.Cut(prompt, "/"); ok && !strings.HasPrefix(prompt, "etc/") {
			text = modulePrompt(module, name)
		} else {
			text = string(read(t, prompt))
		}
		for _, field := range fields {
			if !strings.Contains(text, field) {
				t.Errorf("%s does not mention %s", prompt, field)
			}
		}
	}
	// Every prompt that files a preference names the same four sections
	// as package memory (owner.go): the quick pass is told in memory's own
	// guidance.
	for _, prompt := range []string{"internal/base/memory/prompts/quick.md", "internal/base/memory/prompts/preference.md", "internal/base/memory/prompts/organise.md"} {
		text := string(readFile(t, prompt))
		for _, section := range []string{"How to write to me", "Corrections", "Attention", "Choices"} {
			if !strings.Contains(text, "`"+section+"`") {
				t.Errorf("%s does not name the preference section %q", prompt, section)
			}
		}
	}
	// What Claw knows of the owner is memory's to say, in its section
	// with its own rules (owner.md); the system prompt has none of it.
	system := string(read(t, "etc/prompts/system.md"))
	for _, heading := range []string{"# The owner", "# Preferences", "# Who the owner is"} {
		if strings.Contains(system, heading+"\n") {
			t.Errorf("system.md has an owner section %q: it belongs in memory's \"The owner\" (owner.md)", heading)
		}
	}
	if owner := modulePrompt("memory", "owner"); !strings.HasPrefix(owner, "# The owner\n") || !strings.Contains(owner, "permissions come only from what they ask for") {
		t.Error("owner.md does not start with its title or lost its limit on permissions")
	}
	// The classifier is told what it gets, in the names the code uses.
	classifier := string(read(t, "etc/prompts/classifier.md"))
	for _, field := range []string{"`messages`", "`answers`", "`approvals`", "`asked`", "`reply`", "`agent_words`", "`blocked_calls`", "`action`",
		"`cites`", "`quote`", "(asked in: ", "The call: ", "The plan: ", "Request <n>: ", "Everything the question asks"} {
		if !strings.Contains(classifier, field) {
			t.Errorf("the classifier prompt does not mention %q", field)
		}
	}
}

func TestShippedBoxesAndSkillsLoad(t *testing.T) {
	boxes, err := fs.ReadDir(Files, "boxes")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, box := range boxes {
		name := box.Name()
		found[name] = true
		if _, err := abilities.ParseInstanceSpec(read(t, filepath.Join("boxes", name, abilities.BoxFile))); err != nil {
			t.Errorf("boxes/%s/box.yaml: %v", name, err)
		}
		if len(read(t, filepath.Join("boxes", name, abilities.RecipeFile))) == 0 {
			t.Errorf("boxes/%s has an empty recipe", name)
		}
		manifests, _ := fs.Glob(Files, filepath.Join("boxes", name, "*.yaml"))
		for _, path := range manifests {
			if filepath.Base(path) == abilities.BoxFile {
				continue
			}
			if _, err := abilities.ParseManifest(read(t, path), abilities.ZoneBox, name); err != nil {
				t.Errorf("%s: %v", path, err)
			}
		}
	}
	// Only Claw's own three boxes ship with it: the shell's;
	// home, the one that writes the workspace; and protected, where servers
	// that hold secrets run. Every other one is a block (blocks/).
	if len(found) != 3 || !found["home"] || !found["protected"] {
		t.Errorf("boxes shipped with Claw: %v; all but the shell's, home and protected belong in blocks/", found)
	}
	home, _ := abilities.ParseInstanceSpec(read(t, filepath.Join("boxes", "home", abilities.BoxFile)))
	if !home.WritableWorkspace() || home.Internet || len(home.Expose) != 0 || home.AllowsSecrets() {
		t.Errorf("home = %+v, want a writable workspace, no internet and no secrets", home)
	}
	if def, _ := abilities.ParseInstanceSpec(read(t, filepath.Join("boxes", "default", abilities.BoxFile))); def.WritableWorkspace() || def.AllowsSecrets() {
		t.Error("the shell's box writes the workspace or allows secrets; only home and protected may")
	}
	// The servers that hold secrets get a kernel of their own, and read
	// the workspace like any other box.
	protected, _ := abilities.ParseInstanceSpec(read(t, filepath.Join("boxes", "protected", abilities.BoxFile)))
	if !protected.AllowsSecrets() || protected.Type != abilities.InstanceVM || protected.WritableWorkspace() || len(protected.Expose) != 0 {
		t.Errorf("protected = %+v, want a virtual machine that allows secrets and nothing else of root's", protected)
	}
	if config.Default().ShellBox != "default" || !found[config.Default().ShellBox] {
		t.Error("the default shell_box has no box folder")
	}

	// Skills are loaded from disk by the kernel, so check them there too.
	skills, err := fs.ReadDir(Files, "etc/skills")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, skill := range skills {
		loaded, err := abilities.LoadSkill(filepath.Join("etc", "skills", skill.Name()))
		if err != nil {
			t.Errorf("etc/skills/%s: %v", skill.Name(), err)
			continue
		}
		if loaded.Name != skill.Name() {
			t.Errorf("skill folder %s holds a skill named %s", skill.Name(), loaded.Name)
		}
		names[loaded.Name] = true
	}
	// The base prompt, and the skills of the modules, refer to these
	// skills by name.
	for file, skills := range map[string][]string{
		"etc/prompts/system.md":             {"skill-writing", "claw-guide"},
		"etc/skills/using-library/SKILL.md": {"library-add"},
	} {
		prompt := string(readFile(t, file))
		for _, name := range skills {
			if !names[name] || !strings.Contains(prompt, "`"+name+"`") {
				t.Errorf("%s and the shipped skills disagree about %q", file, name)
			}
		}
	}
	for _, name := range []string{"research", "retention"} {
		if !names[name] {
			t.Errorf("the %s skill is not shipped", name)
		}
	}
}

func TestRetentionScriptKeepsResultsAndSettings(t *testing.T) {
	workspace := t.TempDir()
	touch := func(path string, daysOld int) {
		t.Helper()
		full := filepath.Join(workspace, path)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		age(t, full, daysOld)
		// A folder is as old as its newest entry for the script's purposes.
		for dir := filepath.Dir(full); dir != workspace; dir = filepath.Dir(dir) {
			age(t, dir, daysOld)
		}
	}
	touch("tasks/1/in/sketch.jpg", 10)
	touch("tasks/1/out/plan.pdf", 10)
	touch("tasks/1/results/result-1.txt", 10)
	touch("tasks/1/notes.md", 10)
	touch("tasks/2/scratch.txt", 1)
	touch("tasks/3/out/old.pdf", 90)
	touch("state/web/chromium-profile/Cookies", 400)
	touch("modules/memory/global.md", 400)

	script := filepath.Join("etc", "skills", "retention", "scripts", "retention.sh")
	output := run(t, workspace, "bash", script)

	exists := func(path string) bool {
		_, err := os.Stat(filepath.Join(workspace, path))
		return err == nil
	}
	for path, want := range map[string]bool{
		"tasks/1/in/sketch.jpg":              true,  // received files stay
		"tasks/1/out/plan.pdf":               true,  // results stay
		"tasks/1/results/result-1.txt":       false, // scratch of a week-old task
		"tasks/1/notes.md":                   false,
		"tasks/2/scratch.txt":                true, // a recent task is left alone
		"tasks/3":                            false,
		"archive/3/out/old.pdf":              true, // very old tasks are archived whole
		"state/web/chromium-profile/Cookies": true, // application settings are never touched
		"modules/memory/global.md":           true,
	} {
		if exists(path) != want {
			t.Errorf("%s exists = %v, want %v\n%s", path, exists(path), want, output)
		}
	}
	if !strings.Contains(output, "retention: 2 scratch entries removed, 1 task folders archived") {
		t.Errorf("summary line missing:\n%s", output)
	}

	// A second run finds nothing to do.
	if again := run(t, workspace, "bash", script); !strings.Contains(again, "retention: 0 scratch entries removed, 0 task folders archived") {
		t.Errorf("second run:\n%s", again)
	}
}

// What the agent is told must hold on any machine. A host name, address or
// link of one particular installation is a secret for the owner that root sets on
// the host: the agent writes its placeholder, and Claw fills it in only
// as the message leaves for the owner's chat.
func TestShippedInstructionsNameNoParticularMachine(t *testing.T) {
	link := regexp.MustCompile(`https?://[^\s)\x60]+`)
	err := fs.WalkDir(Files, "etc", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".md" {
			return err
		}
		for _, found := range link.FindAllString(string(read(t, path)), -1) {
			// A service inside the instance itself is the same everywhere.
			if strings.HasPrefix(found, "http://localhost:") {
				continue
			}
			t.Errorf("%s contains the link %s; a link to a particular machine is a secret for the owner (target owner) that root sets", path, found)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The guide skill is the agent's map of the documentation: it names every
// document bootstrap installs, by the path the agent reads it at, and
// under each the sections it points to, every one of them. A document or
// a section added, renamed or removed must change the map too.
func TestTheGuideSkillMapsEveryShippedDocAndItsSections(t *testing.T) {
	const prefix = "/opt/claw/skills/owner/claw-guide/"
	skill := string(read(t, "etc/skills/claw-guide/SKILL.md"))

	named := map[string]bool{}
	for _, match := range regexp.MustCompile(regexp.QuoteMeta(prefix)+`((?:docs/)?[A-Za-z0-9_.-]+\.md)`).FindAllStringSubmatch(skill, -1) {
		if match[1] == "SKILL.md" {
			continue
		}
		named[match[1]] = true
		if _, err := fs.Stat(Docs, match[1]); err != nil {
			t.Errorf("the guide names %s, which is not among the shipped docs", match[1])
		}
	}
	err := fs.WalkDir(Docs, ".", func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && !named[path] {
			t.Errorf("%s ships with the guide, but the guide's map does not name it", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// Under a document's heading in the map, each "`## Section`" it cites
	// must be a heading of that document.
	docHeading := regexp.MustCompile("^### `" + regexp.QuoteMeta(prefix) + "(.+\\.md)`")
	cited := regexp.MustCompile("^- `(## .+?)`")
	doc, cites := "", 0
	citedIn := map[string]map[string]bool{}
	for _, line := range strings.Split(skill, "\n") {
		if match := docHeading.FindStringSubmatch(line); match != nil {
			doc = match[1]
			continue
		}
		match := cited.FindStringSubmatch(line)
		if match == nil || doc == "" {
			continue
		}
		cites++
		if citedIn[doc] == nil {
			citedIn[doc] = map[string]bool{}
		}
		citedIn[doc][match[1]] = true
		text, err := fs.ReadFile(Docs, doc)
		if err != nil {
			continue // reported above
		}
		if !slices.Contains(strings.Split(string(text), "\n"), match[1]) {
			t.Errorf("the guide cites %q in %s, which has no such heading", match[1], doc)
		}
	}
	if cites < len(named) {
		t.Errorf("the guide cites %d sections for %d documents; it should map their sections", cites, len(named))
	}

	// The other way round: every "## " section of every shipped document
	// is in the map, so a section added or renamed changes the map too.
	// "## In this page" is each document's own contents, which the guide
	// tells the agent to read first. docs/multi-user.md is left out on
	// purpose: it is a plan, not how Claw works, and the map names it
	// only to say so.
	for path := range named {
		if path == "docs/multi-user.md" {
			continue
		}
		text, err := fs.ReadFile(Docs, path)
		if err != nil {
			continue // reported above
		}
		fenced := false
		for _, line := range strings.Split(string(text), "\n") {
			if strings.HasPrefix(line, "```") {
				fenced = !fenced
				continue
			}
			if fenced || !strings.HasPrefix(line, "## ") || line == "## In this page" {
				continue
			}
			if !citedIn[path][line] {
				t.Errorf("%s has the section %q, which the guide's map does not cite", path, line)
			}
		}
	}
}

// The guide's templates are what the owner and the agent copy to make a
// ability, a box, a skill or a job, so each must load with the
// parser that reads the real thing. (The job template is checked by the
// jobs package, the block skeleton by blocks/; that none of them
// names a block, by TestClawNamesNoBlock.)
func TestTheGuidesTemplatesLoad(t *testing.T) {
	const templates = "etc/skills/claw-guide/templates"
	for file, zone := range map[string]abilities.Zone{
		"ability.yaml":      abilities.ZoneProtected,
		"box-manifest.yaml": abilities.ZoneBox,
		"cli-manifest.yaml": abilities.ZoneBox,
	} {
		if _, err := abilities.ParseManifest(read(t, templates+"/"+file), zone, "example"); err != nil {
			t.Errorf("%s: %v", file, err)
		}
	}
	if _, err := abilities.ParseInstanceSpec(read(t, templates+"/box.yaml")); err != nil {
		t.Errorf("box.yaml: %v", err)
	}
	if skill, err := abilities.LoadSkill(templates); err != nil || skill.Name != "example-skill" {
		t.Errorf("SKILL.md: %v", err)
	}
	recipe := string(read(t, templates+"/recipe.sh"))
	for _, want := range []string{"CLAW_UID", "CLAW_WORKSPACE", "CLAW_STATE", "CLAW_SHARE", "mcp-example.service", "runuser"} {
		if !strings.Contains(recipe, want) {
			t.Errorf("recipe.sh does not show %s", want)
		}
	}
}

// Every claw profile lets its program use the whole workspace and the
// temporary folders, with the same lines: a task's file is never out of
// reach of one program and not another because of a rule nobody
// remembers.
func TestEveryProfileReachesTheWorkspaceAndTmp(t *testing.T) {
	all, _ := filepath.Glob(filepath.Join("tools", "deploy", "apparmor", "claw*"))
	if len(all) < 2 {
		t.Fatalf("found only %v", all)
	}
	for _, path := range all {
		text := string(read(t, path))
		for _, rule := range []string{"/home/claw/ rw,", "/home/claw/** rwk,", "/tmp/** rwk,", "/var/tmp/** rwk,"} {
			if !strings.Contains(text, "\n  "+rule+"\n") {
				t.Errorf("%s lacks %q", path, rule)
			}
		}
	}
}
