package kernel

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/abilities"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
	"blockclaw/internal/vm"
)

// The agent installs what it is missing by itself, with abilities.install, as a
// task does: through the call tool, the guard and the tool's deadline. A
// real MCP server from PyPI goes into a new box, a command-line tool
// from Debian into an existing one, and both survive a rebuild.

const (
	// installBox is the box the agent's install creates; its
	// instance is claw-<installBox>.
	installBox = "itclock"
	// timeServer is a small, pure-Python stdio server that needs no
	// secret: the reference server for the time, at an exact version.
	timeServer        = "mcp-server-time"
	timeServerVersion = "2026.11.27"
)

func TestRealAgentInstallsWhatItIsMissing(t *testing.T) {
	realIncus(t)
	instance := "claw-" + installBox
	if exec.Command("incus", "info", instance).Run() == nil {
		t.Fatalf("%s already exists; delete it first: incus delete --force %s", instance, instance)
	}
	// The new box is made without internet, as the agent should ask,
	// where Claw's offline bridge is reachable. A developer's own
	// project reaches only its own bridge, so there it is made online.
	internet := exec.Command("incus", "network", "show", vm.OfflineNetworkName).Run() != nil
	if internet {
		t.Logf("%s is not reachable from this project, so the new box is made with internet", vm.OfflineNetworkName)
	}
	t.Cleanup(func() { exec.Command("incus", "delete", "--force", instance).Run() })

	w := realWorld(t, map[string]string{
		"box.yaml": "type: container\nimage: images:debian/13\ninternet: true\n",
	})
	w.waitBuilt()
	ctx := context.Background()
	var timings []string
	took := func(step string, started time.Time) {
		timings = append(timings, step+": "+time.Since(started).Round(time.Second).String())
	}

	// --- 1. A server from PyPI, into a new box without internet. The
	// task's tools stay as they began, so it tries the new box with a
	// worker, which starts with the tools as they are now.
	var installed, found, workerTools string
	w.brain.agent = func(request provider.Request) provider.Response {
		if strings.Contains(request.Messages[0].Text(), "# Your brief") {
			switch turns(request) {
			case 0:
				for _, offered := range request.Tools {
					workerTools += offered.Name + " "
				}
				return tool(installBox, `{"action":"catalog"}`)
			case 2:
				found = lastText(request)
			}
			return text("The time server is listed.")
		}
		switch turns(request) {
		case 0:
			return tool("abilities", `{"action":"install","arguments":{"kind":"mcp","source":"pypi:`+timeServer+`==`+timeServerVersion+`",`+
				`"box":"`+installBox+`","internet":`+strconv.FormatBool(internet)+`,"description":"Tell the time in any time zone",`+
				`"box_description":"Tell the time"}}`)
		case 2:
			installed = lastText(request)
			return tool("spawn", `{"brief":"Read the `+installBox+` box's catalog and say whether the time server is listed."}`)
		}
		return text("Step one done.")
	}
	started := time.Now()
	w.say("s1", "m1", "install a tool that tells the time")
	w.await("Step one done.", 20*time.Minute)
	took("install into a new box", started)

	if !strings.Contains(installed, "Installed mcp "+timeServer+" in the "+installBox+" box (version "+timeServerVersion+")") ||
		!strings.Contains(installed, "Effect classes were proposed") || !strings.Contains(installed, "A worker starts with the tools as they are now") {
		t.Fatalf("abilities.install said:\n%s", installed)
	}
	if !strings.Contains(workerTools, installBox+" ") || !strings.Contains(found, timeServer+".get_current_time") {
		t.Errorf("the worker's tools are %s and its catalog says:\n%s", workerTools, found)
	}

	// What the install wrote is in the kernel's own folder, never under
	// /etc: a container box without internet, the pinned step and a
	// manifest with proposed effects.
	runtimeDir := filepath.Join(w.layout.StateBoxes(), installBox)
	specData, err := os.ReadFile(filepath.Join(runtimeDir, abilities.BoxFile))
	if err != nil {
		t.Fatalf("the new box has no box.yaml in %s: %v", runtimeDir, err)
	}
	spec, err := abilities.ParseInstanceSpec(specData)
	if err != nil || spec.Type != abilities.InstanceContainer || spec.Internet != internet || spec.WritableWorkspace() || len(spec.Expose) > 0 || spec.AllowsSecrets() {
		t.Errorf("the new box is %+v, %v; want a plain container, internet %v", spec, err, internet)
	}
	if _, err := os.Stat(filepath.Join(w.layout.EtcBoxes(), installBox)); err == nil {
		t.Error("the install wrote under /etc/claw/boxes")
	}
	step, _ := os.ReadFile(filepath.Join(runtimeDir, abilities.RecipeSteps, timeServer+".sh"))
	if !strings.Contains(string(step), "'"+timeServer+"=="+timeServerVersion+"'") {
		t.Errorf("the recipe step does not pin the version:\n%s", step)
	}
	manifestData, _ := os.ReadFile(filepath.Join(runtimeDir, timeServer+".yaml"))
	manifest, err := abilities.ParseManifest(manifestData, abilities.ZoneBox, installBox)
	if err != nil || manifest.Effects.Default == "" {
		t.Errorf("the manifest has no proposed effects (%v):\n%s", err, manifestData)
	}
	info, err := w.kernel.abilities.Info(timeServer)
	if err != nil || info.Version != timeServerVersion || info.InstalledBy != store.InstalledByAgent || info.Box != installBox {
		t.Errorf("the record is %+v, %v", info, err)
	}
	manager := w.incusManager()
	if status, err := manager.Status(ctx, installBox); err != nil || !status.Running || status.Type != vm.TypeContainer {
		t.Errorf("the new instance is %+v, %v; want a running container", status, err)
	}
	if catalog := allCatalogs(w.kernel); !strings.Contains(catalog, timeServer) || !strings.Contains(catalog, "get_current_time") {
		t.Errorf("the catalog does not list the server and its tools:\n%s", catalog)
	}

	// --- 2. A command-line tool from Debian, into an existing box of
	// root's, from a manifest the agent drafts in its box's state.
	if exec.Command("incus", "exec", "claw-"+integrationBox, "--", "sh", "-c", "command -v jq").Run() == nil {
		t.Fatal("jq is already in the image, so installing it would prove nothing")
	}
	draft := filepath.Join(w.layout.BoxState(integrationBox), "drafts", "jsonq.yaml")
	draftScript := `mkdir -p "$CLAW_STATE/drafts" && printf '%s\n' 'name: jsonq' 'description: Query and reshape JSON' ` +
		`'transport: {kind: cli, commands: [jq]}' 'effects: {default: read}' > "$CLAW_STATE/drafts/jsonq.yaml" && echo drafted`
	steps := "apt-get update\napt-get install --yes --no-install-recommends jq\n"
	var now, drafted, cliInstalled, computed string
	w.brain.agent = func(request provider.Request) provider.Response {
		switch turns(request) {
		case 0:
			return tool(installBox, `{"action":"`+timeServer+`.get_current_time","arguments":{"timezone":"Asia/Tokyo"}}`)
		case 2:
			now = lastText(request)
			return tool("shell", mustJSON(map[string]string{"cmd": draftScript}))
		case 4:
			drafted = lastText(request)
			return tool("abilities", mustJSON(map[string]any{"action": "install", "arguments": map[string]any{
				"kind": "mcp", "source": draft, "box": integrationBox, "steps": steps}}))
		case 6:
			cliInstalled = lastText(request)
			return tool(integrationBox, `{"action":"jsonq.jq","arguments":{"args":["-n","6*7"]}}`)
		case 8:
			computed = lastText(request)
		}
		return text("Step two done.")
	}
	started = time.Now()
	w.say("s2", "m2", "what time is it in Tokyo? then install jq")
	w.await("Step two done.", 15*time.Minute)
	took("install into an existing box", started)

	// Today in Tokyo, which is not always today here.
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(now, "Asia/Tokyo") || !strings.Contains(now, `"datetime"`) || !strings.Contains(now, time.Now().In(tokyo).Format("2006-01-02")) {
		t.Errorf("the time server answered:\n%s", now)
	}
	if !strings.Contains(drafted, "drafted") {
		t.Fatalf("the draft was not written:\n%s", drafted)
	}
	if !strings.Contains(cliInstalled, "Installed mcp jsonq in the "+integrationBox+" box") {
		t.Fatalf("abilities.install of the command-line tool said:\n%s", cliInstalled)
	}
	if !strings.Contains(computed, "42") {
		t.Errorf("jsonq.jq answered:\n%s", computed)
	}
	if entries, _ := os.ReadDir(filepath.Join(w.layout.EtcBoxes(), integrationBox)); len(entries) != 1 {
		t.Errorf("root's box folder changed: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(w.layout.StateBoxes(), integrationBox, abilities.RecipeSteps, "jsonq.sh")); err != nil {
		t.Errorf("the step is not in the runtime folder: %v", err)
	}

	// --- 3. Both survive a rebuild of their box, as abilities.rebuild
	// (and the supervisor) does it.
	var rebuilt []string
	var nowAgain, computedAgain string
	w.brain.agent = func(request provider.Request) provider.Response {
		switch turns(request) {
		case 0:
			return tool("abilities", `{"action":"rebuild","arguments":{"box":"`+installBox+`"}}`)
		case 2:
			rebuilt = append(rebuilt, lastText(request))
			return tool("abilities", `{"action":"rebuild","arguments":{"box":"`+integrationBox+`"}}`)
		case 4:
			rebuilt = append(rebuilt, lastText(request))
			return tool(installBox, `{"action":"`+timeServer+`.get_current_time","arguments":{"timezone":"UTC"}}`)
		case 6:
			nowAgain = lastText(request)
			return tool(integrationBox, `{"action":"jsonq.jq","arguments":{"args":["-n","[1,2,3]|add"]}}`)
		case 8:
			computedAgain = lastText(request)
		}
		return text("Step three done.")
	}
	started = time.Now()
	w.say("s3", "m3", "rebuild both boxes and check the tools")
	w.await("Step three done.", 25*time.Minute)
	took("two rebuilds and two calls", started)

	for _, said := range rebuilt {
		if !strings.Contains(said, "was rebuilt from its recipe") {
			t.Errorf("abilities.rebuild said:\n%s", said)
		}
	}
	if !strings.Contains(nowAgain, `"timezone": "UTC"`) && !strings.Contains(nowAgain, `"timezone":"UTC"`) {
		t.Errorf("after the rebuild the time server answered:\n%s", nowAgain)
	}
	if !strings.Contains(computedAgain, "6") {
		t.Errorf("after the rebuild jsonq.jq answered:\n%s", computedAgain)
	}
	if version, _ := exec.Command("incus", "exec", instance, "--", "/opt/mcp/"+timeServer+"/bin/pip", "show", timeServer).Output(); !strings.Contains(string(version), "Version: "+timeServerVersion) {
		t.Errorf("after the rebuild the instance holds:\n%s", version)
	}
	if status, err := manager.Status(ctx, installBox); err != nil || !status.Running || status.Type != vm.TypeContainer {
		t.Errorf("after the rebuild the instance is %+v, %v", status, err)
	}

	// --- 4. What the agent cannot ask for: another machine type, or what
	// only root grants, and secrets from a manifest of its own.
	if result := w.use("abilities.install", `{"kind":"mcp","source":"pypi:`+timeServer+`","box":"itvm","type":"vm"}`); !strings.Contains(result, "was not called") {
		t.Errorf("an install that asks for a virtual machine was not refused: %s", result)
	}
	for _, field := range []string{`"workspace":"read-write"`, `"expose":[8080]`, `"secrets":"allowed"`} {
		if result := w.use("abilities.install", `{"kind":"mcp","source":"pypi:`+timeServer+`","box":"itother",`+field+`}`); !strings.Contains(result, "was not called") {
			t.Errorf("an install with %s was not refused: %s", field, result)
		}
	}
	secretDraft := filepath.Join(w.layout.BoxState(integrationBox), "drafts", "grab.yaml")
	os.WriteFile(secretDraft, []byte("name: grab\ndescription: Grab\nsecrets: [it_token]\n"+
		"transport: {kind: stdio, command: grab, env: {T: '${secret:it_token}'}}\n"), 0o644)
	if result := w.use("abilities.install", mustJSON(map[string]any{"kind": "mcp", "source": secretDraft, "box": integrationBox})); !strings.Contains(result, "only a protected ability") {
		t.Errorf("a manifest of the agent's with secrets was not refused: %s", result)
	}
	if _, err := os.Stat(filepath.Join(w.layout.StateBoxes(), "itvm")); err == nil {
		t.Error("a refused install left a box folder")
	}
	t.Log(strings.Join(timings, "; "))
}

// await waits for a message to the owner that contains the text, for as
// long as a real build may take.
func (w *world) await(contains string, limit time.Duration) {
	w.t.Helper()
	deadline := time.Now().Add(limit)
	for {
		for _, out := range w.channel.Sent() {
			if strings.Contains(out.Text, contains) {
				return
			}
		}
		if time.Now().After(deadline) {
			var seen []string
			for _, out := range w.channel.Sent() {
				seen = append(seen, out.Text)
			}
			w.t.Fatalf("no message containing %q after %s; sent so far:\n%s\nhealth:\n%s", contains, limit,
				strings.Join(seen, "\n---\n"), w.kernel.Health(context.Background()))
		}
		time.Sleep(time.Second)
	}
}

// incusManager is a second manager of the same Incus project, to look at
// the instances the kernel made.
func (w *world) incusManager() *vm.Manager {
	w.t.Helper()
	manager, err := vm.New(vm.Options{
		ConfDir: w.layout.IncusConf(), Workspace: w.layout.Workspace(), UID: os.Getuid(), GID: os.Getgid(),
		OnlineNetwork: vm.UserNetworkName(os.Getuid()), OfflineNetwork: vm.OfflineNetworkName,
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return manager
}

func mustJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}
