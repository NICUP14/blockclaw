// Package blocks holds no code: it is the tests of the folders beside
// it, which blocks/install puts on a host. Each folder is checked
// against the installer's rules, so that one that passes here installs.
package blocks

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"blockclaw/internal/abilities"
	"blockclaw/internal/guard"
	"blockclaw/internal/secrets"
)

// names lists the block folders.
func names(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != "node_modules" {
			found = append(found, entry.Name())
		}
	}
	if len(found) == 0 {
		t.Fatal("no blocks")
	}
	return found
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestEveryBlockFollowsTheInstallersRules(t *testing.T) {
	for _, name := range names(t) {
		t.Run(name, func(t *testing.T) { checkBlock(t, name, name) })
	}
}

// The skeleton in Claw's guide is what a new block starts from, so
// it must pass the same rules once renamed: its folder is called
// block, everything in it example.
func TestTheBlockTemplateFollowsTheInstallersRules(t *testing.T) {
	checkBlock(t, blockTemplate, "example")
	for _, part := range []string{"ability.yaml", "box.yaml", "secrets.yaml", "install.sh", "src", "box", "jobs", "docs", "README.md", filepath.Join("skills", "example-guide")} {
		if !exists(filepath.Join(blockTemplate, part)) {
			t.Errorf("the block template lacks %s", part)
		}
	}
}

// blockTemplate is the skeleton block in Claw's guide skill.
var blockTemplate = filepath.Join("..", "etc", "skills", "claw-guide", "templates", "block")

// checkBlock checks the block folder dir, installed as name.
func checkBlock(t *testing.T, dir, name string) {
	t.Helper()
	valid := regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	if !valid.MatchString(name) {
		t.Fatalf("the installer refuses the name %q", name)
	}
	if path := filepath.Join(dir, "ability.yaml"); exists(path) {
		manifest, err := abilities.ParseManifest(read(t, path), abilities.ZoneProtected, "")
		if err != nil {
			t.Fatalf("ability.yaml: %v", err)
		}
		if manifest.Name != name {
			t.Errorf("ability.yaml names %q; the block is %q", manifest.Name, name)
		}
		// Its server runs in a box of Claw's that allows secrets.
		if manifest.Box != "" {
			spec, err := abilities.ParseInstanceSpec(read(t, filepath.Join("..", "boxes", manifest.Box, abilities.BoxFile)))
			if err != nil || !spec.AllowsSecrets() {
				t.Errorf("ability.yaml runs in %q, which is not a box Claw ships that allows secrets: %v", manifest.Box, err)
			}
		}
	}
	// What the installer installs, and nothing it would leave behind
	// unnoticed: nothing of a block runs on the host.
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		switch entry.Name() {
		case "box", "install.sh", "src", "ability.yaml", "box.yaml", "secrets.yaml", "skills", "docs", "jobs", "README.md":
		default:
			t.Errorf("%s: the installer installs no %s", dir, entry.Name())
		}
	}
	checkSecretRequests(t, dir)
	// Its help for people is its README; the longer documents go into its
	// guide skill.
	if !exists(filepath.Join(dir, "README.md")) {
		t.Errorf("%s has no README.md", dir)
	}
	if exists(filepath.Join(dir, "docs")) && !exists(filepath.Join(dir, "skills", name+"-guide")) {
		t.Errorf("%s: docs/ is installed into the guide skill, skills/%s-guide, which it lacks", dir, name)
	}
	if exists(filepath.Join(dir, "skills", name+"-guide", "docs")) {
		t.Errorf("%s: the guide's documents belong in the block's docs/, which the installer copies into the skill", dir)
	}
	// A step goes into one of Claw's own boxes, the one its
	// ability names; a box of its own brings its folder.
	box := ""
	if exists(filepath.Join(dir, "ability.yaml")) {
		manifest, _ := abilities.ParseManifest(read(t, filepath.Join(dir, "ability.yaml")), abilities.ZoneProtected, "")
		if manifest != nil {
			box = manifest.Box
		}
	}
	own := map[string]bool{"default": true, "home": true, "protected": true}
	if box != "" && !own[box] && !(box == name && exists(filepath.Join(dir, "box"))) {
		t.Errorf("%s: the installer refuses the box %q", dir, box)
	}
	if exists(filepath.Join(dir, "install.sh")) || exists(filepath.Join(dir, "src")) {
		if !own[box] || !exists(filepath.Join(dir, "install.sh")) {
			t.Errorf("%s: install.sh and src/ install into the Claw box its ability.yaml names; it names %q", dir, box)
		}
	}
	// Its part of a Claw box's contract: a block that runs in
	// one ships it, a description and skills of its own, and no other does.
	part := filepath.Join(dir, abilities.BoxFile)
	switch {
	case own[box] && !exists(part):
		t.Errorf("%s runs in Claw's %s box, so it needs box.yaml: its description and skills there", dir, box)
	case !own[box] && exists(part):
		t.Errorf("%s: box.yaml is a part of one of Claw's boxes, which it does not run in", dir)
	case exists(part):
		contract, err := abilities.ParseBoxPart(read(t, part))
		if err != nil || contract.Description == "" || len(contract.Skills) == 0 {
			t.Errorf("%s: %v; want a description and its skills", part, err)
		}
		for _, skill := range contract.Skills {
			if !exists(filepath.Join(dir, "skills", skill, "SKILL.md")) {
				t.Errorf("%s names the skill %s, which the block does not have", part, skill)
			}
		}
	}
	checkBox(t, dir, name)
	checkSkills(t, dir, name)
}

// checkBox checks a block's box as the kernel
// will load it.
func checkBox(t *testing.T, block, name string) {
	dir := filepath.Join(block, "box")
	if !exists(dir) {
		return
	}
	if _, err := abilities.ParseInstanceSpec(read(t, filepath.Join(dir, abilities.BoxFile))); err != nil {
		t.Errorf("boxes/%s: %v", abilities.BoxFile, err)
	}
	if len(read(t, filepath.Join(dir, abilities.RecipeFile))) == 0 {
		t.Errorf("boxes/%s is empty", abilities.RecipeFile)
	}
	manifests, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
	for _, path := range manifests {
		if filepath.Base(path) == abilities.BoxFile {
			continue
		}
		if _, err := abilities.ParseManifest(read(t, path), abilities.ZoneBox, name); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

// checkSkills loads each skill as the kernel does, and keeps links to one
// particular machine out of them: a link the owner opens is a secret with
// the target owner, and a block's fixed values live in its manifest.
func checkSkills(t *testing.T, block, name string) {
	skills, _ := filepath.Glob(filepath.Join(block, "skills", "*"))
	link := regexp.MustCompile(`https?://[^\s)\x60]+`)
	for _, dir := range skills {
		skill, err := abilities.LoadSkill(dir)
		if err != nil {
			t.Errorf("%s: %v", dir, err)
			continue
		}
		if skill.Name != filepath.Base(dir) {
			t.Errorf("skill folder %s holds a skill named %s", dir, skill.Name)
		}
		checkCitations(t, block, name, dir)
		for _, found := range link.FindAllString(string(read(t, filepath.Join(dir, "SKILL.md"))), -1) {
			if !strings.HasPrefix(found, "http://localhost:") {
				t.Errorf("%s contains the link %s; a link to a particular machine is a secret with the target owner "+
					"(sudo claw secret set <name> --target owner), or a fixed value in the block's manifest", dir, found)
			}
		}
	}
}

// checkCitations checks that every file a skill names where it is
// installed exists in the block: in the skill's folder, or, for the
// guide, in the block's docs/, which the installer copies there.
func checkCitations(t *testing.T, block, name, dir string) {
	t.Helper()
	skill := filepath.Base(dir)
	cited := regexp.MustCompile(`/opt/claw/skills/owner/` + regexp.QuoteMeta(skill) + `/([A-Za-z0-9_./-]+[A-Za-z0-9_])`)
	for _, match := range cited.FindAllStringSubmatch(string(read(t, filepath.Join(dir, "SKILL.md"))), -1) {
		path := filepath.Join(dir, match[1])
		if rest, isDoc := strings.CutPrefix(match[1], "docs/"); isDoc && skill == name+"-guide" {
			path = filepath.Join(block, "docs", rest)
		}
		if !exists(path) {
			t.Errorf("%s cites %s, which the block does not install", dir, match[0])
		}
	}
}

// Network access is off unless a box's tools need it: the browser,
// and the aggregator, which reads the web every half hour.
func TestOnlyBoxesThatReadTheWebAreOnline(t *testing.T) {
	online := map[string]bool{"web": true, "aggregator": true}
	for _, name := range names(t) {
		path := filepath.Join(name, "box", abilities.BoxFile)
		if !exists(path) {
			continue
		}
		spec, err := abilities.ParseInstanceSpec(read(t, path))
		if err != nil {
			t.Fatal(err)
		}
		if want := online[name]; spec.Internet != want {
			t.Errorf("%s: internet = %v, want %v", name, spec.Internet, want)
		}
	}
}

// An instance reads the workspace and writes only its box's state and
// share folder: no recipe points a program at another place in the
// workspace, and every one uses the names Claw hands over today.
func TestNoRecipeWritesOutsideItsBoxsFolders(t *testing.T) {
	recipes, _ := filepath.Glob(filepath.Join("*", "box", abilities.RecipeFile))
	steps, _ := filepath.Glob(filepath.Join("*", "install.sh"))
	shipped, _ := filepath.Glob(filepath.Join("..", "boxes", "*", abilities.RecipeFile))
	for _, path := range append(append(recipes, steps...), shipped...) {
		recipe := string(read(t, path))
		for _, outside := range []string{"CLAW_WORKSPACE", "/home/claw", "CLAW_STATE_HOME"} {
			if strings.Contains(recipe, outside) {
				t.Errorf("%s names %s: a program's files belong in ${CLAW_STATE}, what it hands on in ${CLAW_SHARE}", path, outside)
			}
		}
	}
}

// The remote view keeps its address across rebuilds: the web box
// exposes its port on the host's loopback.
func TestTheWebBoxExposesItsRemoteView(t *testing.T) {
	spec, err := abilities.ParseInstanceSpec(read(t, filepath.Join("web", "box", abilities.BoxFile)))
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Expose) != 1 || spec.Expose[0] != 6080 || !strings.Contains(string(read(t, filepath.Join("web", "box", abilities.RecipeFile))), "VIEW_PORT=6080") {
		t.Errorf("expose = %v, want the remote view's port 6080", spec.Expose)
	}
}

func TestTheMailBlockCannotSendOrDelete(t *testing.T) {
	mail, err := abilities.ParseManifest(read(t, "mail/ability.yaml"), abilities.ZoneProtected, "")
	if err != nil {
		t.Fatal(err)
	}
	// Its server runs in the protected box, installed there by its
	// step from the lockfile in its src/, install scripts off.
	step := string(read(t, filepath.Join("mail", "install.sh")))
	lock := string(read(t, filepath.Join("mail", "src", "package-lock.json")))
	if mail.Box != "protected" || !strings.Contains(step, "npm ci --prefix /opt/imap-mcp --ignore-scripts --omit=dev") ||
		!strings.Contains(step, `"${CLAW_SRC}/package-lock.json"`) ||
		!strings.HasPrefix(mail.Transport.Command, "/opt/imap-mcp/node_modules/.bin/") || !strings.Contains(lock, `"integrity": "sha512-`) {
		t.Errorf("mail runs %s in %q; its step does not install it from the lockfile", mail.Transport.Command, mail.Box)
	}
	allowed := mail.Transport.Env["IMAP_MCP_ENABLED_TOOLS"]
	for _, forbidden := range []string{"send", "reply", "forward", "delete", "move", "add_account", "update_account", "remove_account"} {
		if strings.Contains(allowed, forbidden) {
			t.Errorf("the mail allowlist contains a %q tool: %s", forbidden, allowed)
		}
	}
	if !strings.Contains(allowed, "imap_save_draft") || mail.Effects.For("imap_save_draft", guard.External) != guard.Local {
		t.Errorf("saving a draft must be allowed and local: %s", allowed)
	}
	// Its account file says where it logs in: protected configuration,
	// which neither the server nor a misled savePath can change.
	if !strings.Contains(step, "\nclaw-protect .imap-mcp/accounts.json\n") {
		t.Error("the mail step does not protect the server's account file")
	}
}

// The browser holds a logged-in profile. What keeps its session data away
// from the model is Claw's shipped policy, which names no ability,
// and the web block's manifest; both are checked here together.
func TestTheBrowserIsGuardedByTheShippedPolicy(t *testing.T) {
	policy := read(t, filepath.Join("..", "etc", "rules.yaml"))
	path := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(path, policy, 0o644); err != nil {
		t.Fatal(err)
	}
	guardian, err := guard.New(guard.Options{RulesPath: path})
	if err != nil {
		t.Fatal(err)
	}
	if got := guardian.RedactFields("Cookie: session=abc\nAuthorization: Bearer xyz"); strings.Contains(got, "abc") || strings.Contains(got, "xyz") {
		t.Errorf("credentials survive the shipped redaction: %q", got)
	}

	browser, err := abilities.LoadManifest(filepath.Join("web", "box", "browser.yaml"), abilities.ZoneBox, "web")
	if err != nil {
		t.Fatal(err)
	}
	if !browser.Excludes("browser_run_code_unsafe") || browser.Excludes("browser_navigate") {
		t.Errorf("exclude = %v", browser.Exclude)
	}
	rules, err := guard.ParseRules(policy)
	if err != nil {
		t.Fatal(err)
	}
	evaluate := guard.Action{Tool: "browser.browser_evaluate", Effect: browser.Effects.For("browser_evaluate", rules.DefaultEffect)}
	// No rule lets a page script through: as an external call it goes to
	// the classifier.
	if rule := rules.Match(evaluate); evaluate.Effect != guard.External || (rule != nil && rule.Verdict == guard.RuleAllow) {
		t.Errorf("a page script is %s, matched by %+v; want external and judged", evaluate.Effect, rule)
	}
}

// The aggregator changes nothing outside its box: its tools only look
// or change its own state, its probe writes nothing, the key to its feed
// reader is protected, and everything it runs is pinned and installed at
// build time.
func TestTheAggregatorKeepsToItsBox(t *testing.T) {
	manifest, err := abilities.LoadManifest(filepath.Join("aggregator", "box", "aggregator.yaml"), abilities.ZoneBox, "aggregator")
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Effects.Default != guard.Local {
		t.Errorf("default effect = %s, want local: no tool reaches outside the box", manifest.Effects.Default)
	}
	for tool, effect := range manifest.Effects.Tools {
		if effect == guard.External {
			t.Errorf("%s is external; the aggregator sends nothing anywhere", tool)
		}
	}
	// Every tool of its server is declared: one that only looks is read,
	// one that changes its state local.
	tools := serverTools(t, filepath.Join("aggregator", "box", "src", "aggregator", "server.py"))
	if len(tools) == 0 {
		t.Fatal("no tools found in the aggregator's server")
	}
	for tool, looks := range tools {
		want := guard.Local
		if looks {
			want = guard.Read
		}
		if got := manifest.Effects.For(tool, guard.External); got != want {
			t.Errorf("%s is %s in the manifest, want %s", tool, got, want)
		}
	}
	for tool := range manifest.Effects.Tools {
		if _, known := tools[tool]; !known {
			t.Errorf("the manifest declares %s, which the server does not have", tool)
		}
	}
	if manifest.Probe == nil || manifest.Probe.Tool != "feeds" {
		t.Errorf("probe = %+v, want the feeds list", manifest.Probe)
	}

	recipe := string(read(t, filepath.Join("aggregator", "box", abilities.RecipeFile)))
	for _, want := range []string{
		"\nclaw-protect miniflux/api-key miniflux/admin-password\n",
		"\nclaw-protect config.yaml\n",
		"--require-hashes --only-binary=:all: --no-deps --requirement \"${CLAW_SRC}/requirements.txt\"",
		"echo \"${MINIFLUX_SHA256}  ${workdir}/miniflux\" | sha256sum --check --quiet",
		"HF_HUB_OFFLINE=1",
		"LISTEN_ADDR=127.0.0.1:8080",
		"discover --quiet -s tests -t .",
	} {
		if !strings.Contains(recipe, want) {
			t.Errorf("the aggregator recipe lacks %q", want)
		}
	}
	// Every model file is checked against its checksum.
	for _, block := range regexp.MustCompile(`(?s)fetch_model [^\n]*<<'SUMS'\n(.*?)\nSUMS`).FindAllStringSubmatch(recipe, -1) {
		for _, line := range strings.Split(block[1], "\n") {
			if !regexp.MustCompile(`^[0-9a-f]{64} \S+$`).MatchString(line) {
				t.Errorf("model file line %q is not a sha256 and a file name", line)
			}
		}
	}
	if strings.Count(recipe, "<<'SUMS'") != 2 {
		t.Error("the aggregator recipe should pin two models")
	}
}

// serverTools reads the tools of the aggregator's server from its source:
// each name, and whether it only looks (LOOKS or READS_WEB) or changes
// something (CHANGES).
func serverTools(t *testing.T, path string) map[string]bool {
	t.Helper()
	tools := map[string]bool{}
	decorated := regexp.MustCompile(`(?m)^@tool\((LOOKS|READS_WEB|CHANGES)(?:, name="([a-z_]+)")?\)\ndef ([a-z_]+)\(`)
	for _, match := range decorated.FindAllStringSubmatch(string(read(t, path)), -1) {
		name := match[3]
		if match[2] != "" {
			name = match[2]
		}
		tools[name] = match[1] != "CHANGES"
	}
	return tools
}

// A tool's name is short lower-case words joined by "_" (docs/writing-blocks.md:
// The standard), and the tools that change something are named by what
// they do. The aggregator's server is the block's own, so its names
// are held to that; the others keep their upstream servers' names.
func TestTheAggregatorsToolNamesAreLowerCaseWords(t *testing.T) {
	word := regexp.MustCompile(`^[a-z]+(_[a-z]+)*$`)
	for tool := range serverTools(t, filepath.Join("aggregator", "box", "src", "aggregator", "server.py")) {
		if !word.MatchString(tool) {
			t.Errorf("%s is not lower-case words joined by _", tool)
		}
	}
}

// The sections every block's README and guide skill have, in this
// order (docs/writing-blocks.md: The standard). A guide may add sections of
// its own between them.
var (
	readmeSections = []string{"What it installs", "Install", "Set it up", "Update", "Remove"}
	guideSections  = []string{"What it is", "What it adds", "Where it runs", "Setting it up", "What it changes in Claw",
		"Safety", "When it fails", "Updating", "Removing it", "More detail", "How to answer"}
)

func TestEveryBlocksReadmeAndGuideHaveTheStandardSections(t *testing.T) {
	for _, name := range names(t) {
		t.Run(name, func(t *testing.T) { checkDocuments(t, name, name) })
	}
	t.Run("template", func(t *testing.T) { checkDocuments(t, blockTemplate, "example") })
}

func checkDocuments(t *testing.T, dir, name string) {
	t.Helper()
	readme := headings(string(read(t, filepath.Join(dir, "README.md"))))
	if !slices.Equal(readme, readmeSections) {
		t.Errorf("README.md has the sections %q, want %q", readme, readmeSections)
	}
	guide := filepath.Join(dir, "skills", name+"-guide", "SKILL.md")
	if !exists(guide) {
		t.Fatalf("%s has no guide skill, skills/%s-guide", dir, name)
	}
	want := guideSections
	if !exists(filepath.Join(dir, "docs")) {
		want = slices.DeleteFunc(slices.Clone(want), func(s string) bool { return s == "More detail" })
	}
	next := 0
	for _, heading := range headings(string(read(t, guide))) {
		at := slices.IndexFunc(want, func(section string) bool {
			return heading == section || (section == "Safety" && strings.HasPrefix(heading, "Safety and "))
		})
		switch {
		case at < 0:
			continue // a section of the block's own
		case at != next:
			t.Errorf("%s: %q comes before %q; the order is %q", guide, heading, want[next], want)
			return
		}
		next++
	}
	if next < len(want) {
		t.Errorf("%s lacks the section %q; the order is %q", guide, want[next], want)
	}
}

// headings lists a markdown document's "## " headings, outside code.
func headings(text string) []string {
	var found []string
	fenced := false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if heading, ok := strings.CutPrefix(line, "## "); ok && !fenced && heading != "Contents" {
			found = append(found, strings.TrimSpace(heading))
		}
	}
	return found
}

// A job stays quiet when it finds nothing, names the chat it runs and
// reports in (chat), and names the role it runs on (docs/writing-blocks.md:
// The standard).
func TestEveryBlocksJobStaysQuietAndReportsInItsChat(t *testing.T) {
	jobs, _ := filepath.Glob(filepath.Join("*", "jobs", "*.yaml"))
	template, _ := filepath.Glob(filepath.Join(blockTemplate, "jobs", "*.yaml"))
	for _, path := range append(jobs, template...) {
		text := strings.Join(strings.Fields(string(read(t, path))), " ")
		for _, want := range []string{"kind nothing", "chat: ", "role: "} {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", path, want)
			}
		}
	}
}

// Every long-running unit a recipe or step writes restarts forever: by
// default systemd gives up after five quick failures, and nothing in the
// instance would start it again.
func TestEveryLongRunningUnitRestartsForever(t *testing.T) {
	scripts, _ := filepath.Glob(filepath.Join("*", "box", abilities.RecipeFile))
	steps, _ := filepath.Glob(filepath.Join("*", "install.sh"))
	unit := regexp.MustCompile(`(?s)\[Unit\]\n(.*?)\n[A-Z]+\n`)
	for _, path := range append(scripts, steps...) {
		for _, match := range unit.FindAllStringSubmatch(string(read(t, path)), -1) {
			body := match[1]
			if !strings.Contains(body, "[Service]") || strings.Contains(body, "Type=oneshot") {
				continue
			}
			for _, want := range []string{"Restart=always", "RestartSec=2", "StartLimitIntervalSec=0"} {
				if !strings.Contains(body, "\n"+want+"\n") {
					t.Errorf("%s: a unit lacks %s:\n%s", path, want, body)
				}
			}
		}
	}
}

// The extras block's jobs must work on any Claw: they name no
// block or ability, so they depend on none being installed, and
// each loads a skill that is there whatever is installed: its own
// block's, or one Claw ships.
func TestTheExtrasJobsDependOnNoAbilityAndLoadSkillsThatShip(t *testing.T) {
	loads := map[string]string{
		"discoveries":       filepath.Join("extras", "skills", "discovering-tools", "SKILL.md"),
		"skill-suggestions": filepath.Join("..", "etc", "skills", "skill-writing", "SKILL.md"),
	}
	files, err := filepath.Glob(filepath.Join("extras", "jobs", "*.yaml"))
	if err != nil || len(files) != len(loads) {
		t.Fatalf("extras jobs = %v, want one for each of %v (%v)", files, loads, err)
	}
	for _, file := range files {
		var job struct {
			Name   string `yaml:"name"`
			Prompt string `yaml:"prompt"`
		}
		if err := yaml.Unmarshal(read(t, file), &job); err != nil {
			t.Fatal(err)
		}
		if call := regexp.MustCompile(`\b[a-z][a-z0-9-]*\.[a-z][a-z0-9_]*\b`).FindString(job.Prompt); call != "" {
			t.Errorf("%s names the tool %s; it must work whatever is installed", job.Name, call)
		}
		for _, name := range names(t) {
			if name != "extras" && regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(name)+`\b`).MatchString(job.Prompt) {
				t.Errorf("%s names the block %s; it must work whatever is installed", job.Name, name)
			}
		}
		skill, ok := loads[job.Name]
		if !ok {
			t.Errorf("%s: say in this test which skill it loads", file)
			continue
		}
		if name := filepath.Base(filepath.Dir(skill)); !strings.Contains(job.Prompt, name) || !exists(skill) {
			t.Errorf("%s must load the %s skill, which must ship", job.Name, name)
		}
	}
}

// requestedName is how blocks/install reads a secret's name from
// secrets.yaml for the receipt: each entry's name: line.
var requestedName = regexp.MustCompile(`(?m)^[- \t]*name:[ \t]*["']?([a-z][a-z0-9_]*)`)

// checkSecretRequests holds a block's secrets.yaml to what its installer
// reads: requests that parse as claw secret request --from reads them, each
// name on a name: line of its own, and every secret its protected ability
// names among them, so the owner is asked for each.
func checkSecretRequests(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, "secrets.yaml")
	var requested []string
	if exists(path) {
		data := read(t, path)
		requests, err := secrets.ParseRequestFile(data)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for _, request := range requests {
			requested = append(requested, request.Name)
		}
		var named []string
		for _, match := range requestedName.FindAllStringSubmatch(string(data), -1) {
			named = append(named, match[1])
		}
		if !slices.Equal(named, requested) {
			t.Errorf("%s: the installer reads the names %v, but the file asks for %v: write each entry's name on a name: line of its own", path, named, requested)
		}
	}
	if !exists(filepath.Join(dir, "ability.yaml")) {
		return
	}
	manifest, err := abilities.ParseManifest(read(t, filepath.Join(dir, "ability.yaml")), abilities.ZoneProtected, "")
	if err != nil {
		return // reported above
	}
	for _, secret := range manifest.Secrets {
		if !slices.Contains(requested, secret) {
			t.Errorf("%s: its ability names the secret %s, which its secrets.yaml does not ask for", dir, secret)
		}
	}
}
