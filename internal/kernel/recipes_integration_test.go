package kernel

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blockclaw"
	"blockclaw/internal/abilities"
	"blockclaw/internal/chat"
	"blockclaw/internal/guard"
	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
)

// recipesEnv names the boxes (Claw's own or blocks') whose real recipes this test
// builds, comma separated: CLAW_TEST_RECIPES=default,doc
//
// It is opt-in because a real recipe downloads and installs software for
// several minutes. Run it after changing a recipe:
//
//	CLAW_TEST_RECIPES=default go test ./internal/kernel -run TestShippedRecipes -timeout 60m -v
//
// Boxes that are offline in production are built online here, since a
// developer's Incus project has no offline network. What is checked is the
// recipe and the abilities it installs, not the network switch.
const recipesEnv = "CLAW_TEST_RECIPES"

func TestShippedRecipes(t *testing.T) {
	names := strings.FieldsFunc(os.Getenv(recipesEnv), func(r rune) bool { return r == ',' || r == ' ' })
	if len(names) == 0 {
		t.Skipf("set %s to a list of boxes to build their shipped recipes", recipesEnv)
	}
	realIncus(t)
	for _, name := range names {
		t.Run(name, func(t *testing.T) { buildShippedBox(t, name) })
	}
}

func buildShippedBox(t *testing.T, name string) {
	if output, _ := exec.Command("incus", "list", "^claw-"+name+"$", "--format=csv", "--columns=n").Output(); strings.TrimSpace(string(output)) != "" {
		t.Fatalf("an instance named claw-%s already exists; this test would replace it", name)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(filepath.Join(home, ".cache"), "claw-recipe-")
	if err != nil {
		t.Fatal(err)
	}
	run, err := os.MkdirTemp("/tmp", "cp-")
	if err != nil {
		t.Fatal(err)
	}
	layout := paths.Under(root)
	layout.Run, layout.Creds = run, ""

	// The box folder, with outside access switched on: the one that
	// ships with Claw, or a block's (blocks/<name>/box).
	var shipped fs.FS = os.DirFS(filepath.Join("..", "..", "blocks", name, "box"))
	if _, err := fs.Stat(blockclaw.Files, "boxes/"+name); err == nil {
		shipped, _ = fs.Sub(blockclaw.Files, "boxes/"+name)
	}
	target := filepath.Join(layout.EtcBoxes(), name)
	if err := os.CopyFS(target, shipped); err != nil {
		t.Fatalf("there is no %s box, in Claw or in blocks/: %v", name, err)
	}
	addBlockSteps(t, name, target)
	definition := filepath.Join(target, abilities.BoxFile)
	original, err := os.ReadFile(definition)
	if err != nil {
		t.Fatal(err)
	}
	online := strings.Replace(string(original), "internet: false", "internet: true", 1)
	if err := os.WriteFile(definition, []byte(online), 0o644); err != nil {
		t.Fatal(err)
	}

	files := testPrompts(t, layout)
	files[layout.ConfigFile()] = "shell_box: " + name + "\n" + testPrices
	files[layout.RulesFile()] = testRules
	for path, content := range files {
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(layout.Workspace(), 0o755)
	os.MkdirAll(layout.State, 0o700)
	// Bootstrap makes the skill folders every instance mounts read-only,
	// and installs the modules' skills.
	os.MkdirAll(layout.EtcSkills(), 0o755)
	installModuleSkills(t, layout)
	os.MkdirAll(layout.StateSkills(), 0o700)

	kernel, err := New(Options{
		Layout:    layout,
		Providers: map[string]provider.Provider{"litellm": &brain{}},
		Channels:  []chat.Channel{chat.NewFake("telegram")},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		kernel.Run(ctx)
		close(stopped)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
		kernel.Close()
		exec.Command("incus", "delete", "--force", "claw-"+name).Run()
		os.RemoveAll(root)
		os.RemoveAll(run)
	})

	// Build: the base setup, then the shipped recipe.
	started := time.Now()
	deadline := started.Add(45 * time.Minute)
	for !kernel.abilities.Ready(name) {
		for _, unit := range kernel.abilities.HealthReport() {
			if unit.Degraded {
				t.Fatalf("the %s box failed: %s", name, unit.Error)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the %s box was not built within 45 minutes", name)
		}
		if !kernel.abilities.Ready(name) && time.Since(started) > 20*time.Second && !building(kernel, name) {
			t.Fatalf("building the %s box stopped without finishing; see the log above", name)
		}
		time.Sleep(3 * time.Second)
	}
	t.Logf("the %s box was built from its shipped recipe in %s", name, time.Since(started).Round(time.Second))

	if health := kernel.Health(ctx); !strings.Contains(health, "ok    shared folder in "+name) {
		t.Errorf("the shared folder check failed:\n%s", health)
	}

	// Every ability the box ships must answer and list its tools.
	manifests, _ := filepath.Glob(filepath.Join(target, "*.yaml"))
	for _, path := range manifests {
		if filepath.Base(path) == abilities.BoxFile {
			continue
		}
		manifest, err := abilities.LoadManifest(path, abilities.ZoneBox, name)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		listing := waitForTools(kernel, manifest.Name)
		if !strings.Contains(listing, manifest.Name+".") {
			t.Errorf("the %s ability listed no tools:\n%s", manifest.Name, listing)
			continue
		}
		t.Logf("ability %s:\n%s", manifest.Name, listing)
	}
	if check, ok := afterBuild[name]; ok {
		check(t, kernel, layout)
	}
}

// afterBuild holds what a box's build is checked for beyond its
// tools answering, by box; the names are sample data.
var afterBuild = map[string]func(t *testing.T, kernel *Kernel, layout paths.Layout){
	"aggregator": checkAggregatorSettingsPath,
}

// checkAggregatorSettingsPath checks the aggregator's background work in
// its real instance: its timer and settings watch are on, the scorer runs,
// and an owner's change to its protected settings, written as Claw
// writes it, restarts Miniflux with the new polling settings while the
// ability goes on answering.
func checkAggregatorSettingsPath(t *testing.T, kernel *Kernel, layout paths.Layout) {
	const name = "aggregator"
	instance := "claw-" + name
	inside := func(script string) (string, error) {
		output, err := exec.Command("incus", "exec", instance, "--", "sh", "-c", script).CombinedOutput()
		return strings.TrimSpace(string(output)), err
	}
	for _, unit := range []string{"aggregator-score.timer", "aggregator-config.path", "miniflux.service", "mcp-aggregator.service"} {
		if state, _ := inside("systemctl is-active " + unit); state != "active" {
			t.Errorf("%s is %q after the build", unit, state)
		}
	}
	if output, err := inside("systemctl start aggregator-score.service && systemctl show -P Result aggregator-score.service"); err != nil || output != "success" {
		t.Errorf("a scorer run: %v: %s", err, output)
	}
	polling := func() string {
		value, _ := inside(`tr '\0' '\n' </proc/$(systemctl show -P MainPID miniflux.service)/environ | sed -n 's/^POLLING_FREQUENCY=//p'`)
		return value
	}
	if got := polling(); got != "30" {
		t.Errorf("Miniflux polls every %q minutes after the build, want the default 30", got)
	}

	settings := filepath.Join(layout.BoxState(name), "config.yaml")
	original, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(original), "feeds_every_minutes: 30", "feeds_every_minutes: 45", 1)
	if changed == string(original) {
		t.Fatalf("the settings file has no feeds_every_minutes: 30:\n%s", original)
	}
	if err := kernel.abilities.WriteProtected(context.Background(), name, "config.yaml", changed); err != nil {
		t.Fatalf("the owner's write: %v", err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for polling() != "45" {
		if time.Now().After(deadline) {
			log, _ := inside("journalctl -u aggregator-config.path -u aggregator-config.service -u miniflux.service --no-pager -n 30")
			t.Fatalf("Miniflux did not restart with the new settings; it polls every %q minutes:\n%s", polling(), log)
		}
		time.Sleep(2 * time.Second)
	}
	// The server reads the file again: its config tool shows the value in
	// force.
	owner := guard.WithOrigin(context.Background(), guard.Origin{Intent: []string{"show the aggregator's settings"}})
	if shown, err := kernel.abilities.Call(owner, name+".config", json.RawMessage(`{}`)); err != nil || !strings.Contains(shown.Text(), "feeds_every_minutes: 45 (default 30)") {
		t.Errorf("the config tool after the change: %v\n%s", err, shown.Text())
	}
	if output, err := inside("systemctl start aggregator-score.service && systemctl show -P Result aggregator-score.service"); err != nil || output != "success" {
		t.Errorf("a scorer run after the change: %v: %s", err, output)
	}
	if listing := waitForTools(kernel, name); !strings.Contains(listing, name+".") {
		t.Errorf("the ability stopped answering after the owner's write:\n%s", listing)
	}
}

// addBlockSteps adds to one of Claw's boxes every block
// step that goes into it, as blocks/install does: install.sh as
// recipe.d/<block>.sh and src/ as recipe.d/<block>/.
func addBlockSteps(t *testing.T, box, target string) {
	t.Helper()
	steps, _ := filepath.Glob(filepath.Join("..", "..", "blocks", "*", "install.sh"))
	for _, step := range steps {
		dir := filepath.Dir(step)
		content, err := os.ReadFile(filepath.Join(dir, "ability.yaml"))
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		manifest, err := abilities.ParseManifest(content, abilities.ZoneProtected, "")
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		if manifest.Box != box {
			continue
		}
		block := filepath.Base(dir)
		into := filepath.Join(target, abilities.RecipeSteps)
		script, err := os.ReadFile(step)
		if err == nil {
			err = os.MkdirAll(into, 0o755)
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(into, block+".sh"), script, 0o644)
		}
		if src := filepath.Join(dir, abilities.SourceFolder); err == nil && exists(src) {
			err = os.CopyFS(filepath.Join(into, block), os.DirFS(src))
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("with the %s block's step", block)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func building(kernel *Kernel, box string) bool {
	for _, unit := range kernel.abilities.HealthReport() {
		if unit.Unit == box && unit.Building {
			return true
		}
	}
	return false
}

// waitForTools waits until an ability has been indexed and returns what
// find shows for it.
func waitForTools(kernel *Kernel, ability string) string {
	listing := ""
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(3 * time.Second) {
		listing = allCatalogs(kernel)
		if strings.Contains(listing, ability+".") {
			break
		}
	}
	return listing
}

// allCatalogs is every offered box's catalog, one after another.
func allCatalogs(kernel *Kernel) string {
	var b strings.Builder
	for _, box := range kernel.abilities.Boxes() {
		if catalog, err := kernel.abilities.Catalog(box.Name); err == nil {
			b.WriteString(catalog + "\n")
		}
	}
	return b.String()
}
