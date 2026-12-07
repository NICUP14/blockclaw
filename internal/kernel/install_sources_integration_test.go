package kernel

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/abilities"
	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
	"blockclaw/internal/vm"
)

// More of what the agent installs by itself, for real: from npm and from a
// git repository, a build that takes longer than the default tool timeout,
// and a box of root's that is a virtual machine.

const (
	// packagesBox is the new box the npm and git installs share.
	packagesBox = "itpkgs"
	// everythingPackage is the reference test server, at an exact version
	// that runs on Debian 13's Node (later ones need Node 24).
	everythingPackage = "@modelcontextprotocol/server-everything"
	everythingVersion = "1.0.0"
	everythingName    = "server-everything"
	// timeRepository holds the reference servers; timeCommit is a fixed
	// commit of it, whose src/time is a Python server built from source.
	timeRepository = "https://github.com/modelcontextprotocol/servers"
	timeCommit     = "f1515d83c834e8b1910ee773389b05f994436a7b"
	repoServer     = "clockrepo"
)

func TestRealAgentInstallsFromNpmAndAGitRepository(t *testing.T) {
	realIncus(t)
	instance := "claw-" + packagesBox
	if exec.Command("incus", "info", instance).Run() == nil {
		t.Fatalf("%s already exists; delete it first: incus delete --force %s", instance, instance)
	}
	t.Cleanup(func() { exec.Command("incus", "delete", "--force", instance).Run() })
	w := realWorld(t, map[string]string{"box.yaml": "type: container\nimage: images:debian/13\ninternet: true\n"})
	w.waitBuilt()
	var timings []string
	took := func(step string, started time.Time) {
		timings = append(timings, step+": "+time.Since(started).Round(time.Second).String())
	}

	// --- 1. From npm into a new box, then from a repository at a
	// fixed commit into the same one. A new box reaches the next task,
	// so the next task calls each server once.
	repoSteps := "apt-get update\napt-get install --yes --no-install-recommends python3 python3-venv\n" +
		"python3 -m venv .venv\n.venv/bin/pip install --quiet ./src/time\n"
	var npmInstalled, echoed, gitInstalled, now string
	w.brain.agent = func(request provider.Request) provider.Response {
		if strings.Contains(goal(request), "call both servers") {
			switch turns(request) {
			case 0:
				return tool(packagesBox, `{"action":"`+everythingName+`.echo","arguments":{"message":"from npm"}}`)
			case 2:
				echoed = lastText(request)
				return tool(packagesBox, `{"action":"`+repoServer+`.get_current_time","arguments":{"timezone":"Asia/Tokyo"}}`)
			case 4:
				now = lastText(request)
			}
			return text("Both called.")
		}
		switch turns(request) {
		case 0:
			return tool("abilities", mustJSON(map[string]any{"action": "install", "arguments": map[string]any{
				"kind": "mcp", "source": "npm:" + everythingPackage + "@" + everythingVersion,
				"box": packagesBox, "internet": true, "description": "The reference test server"}}))
		case 2:
			npmInstalled = lastText(request)
			return tool("abilities", mustJSON(map[string]any{"action": "install", "arguments": map[string]any{
				"kind": "mcp", "source": timeRepository + "#" + timeCommit, "box": packagesBox, "name": repoServer,
				"command": "/opt/mcp/" + repoServer + "/.venv/bin/mcp-server-time", "steps": repoSteps,
				"description": "Tell the time, built from source"}}))
		case 4:
			gitInstalled = lastText(request)
		}
		return text("Step one done.")
	}
	started := time.Now()
	w.say("s1", "m1", "install the test server from npm and the time server from its repository")
	w.await("Step one done.", 30*time.Minute)
	took("npm into a new box, git into it", started)
	w.finished(1) // a message to a task still at work would join it
	w.say("s1", "m1b", "call both servers")
	w.await("Both called.", 5*time.Minute)

	if !strings.Contains(npmInstalled, "Installed mcp "+everythingName+" in the "+packagesBox+" box (version "+everythingVersion+")") {
		t.Fatalf("abilities.install from npm said:\n%s", npmInstalled)
	}
	if !strings.Contains(echoed, "from npm") {
		t.Errorf("%s.echo answered:\n%s", everythingName, echoed)
	}
	if !strings.Contains(gitInstalled, "Installed mcp "+repoServer+" in the "+packagesBox+" box (version "+timeCommit+")") {
		t.Fatalf("abilities.install from the repository said:\n%s", gitInstalled)
	}
	if !strings.Contains(now, "Asia/Tokyo") || !strings.Contains(now, time.Now().UTC().Format("2006")) {
		t.Errorf("%s.get_current_time answered:\n%s", repoServer, now)
	}

	// Both steps are pinned: the package to its exact version, the
	// repository to the commit, with the steps given at install kept.
	runtimeDir := filepath.Join(w.layout.StateBoxes(), packagesBox)
	npmStep, _ := os.ReadFile(filepath.Join(runtimeDir, abilities.RecipeSteps, everythingName+".sh"))
	if !strings.Contains(string(npmStep), "'"+everythingPackage+"@"+everythingVersion+"'") {
		t.Errorf("the npm step does not pin the version:\n%s", npmStep)
	}
	gitStep, _ := os.ReadFile(filepath.Join(runtimeDir, abilities.RecipeSteps, repoServer+".sh"))
	if !strings.Contains(string(gitStep), "checkout --quiet '"+timeCommit+"'") || !strings.Contains(string(gitStep), "pip install --quiet ./src/time") {
		t.Errorf("the repository step is not pinned to the commit with its given steps:\n%s", gitStep)
	}
	for name, version := range map[string]string{everythingName: everythingVersion, repoServer: timeCommit} {
		info, err := w.kernel.abilities.Info(name)
		if err != nil || info.Version != version || info.InstalledBy != store.InstalledByAgent || info.Box != packagesBox {
			t.Errorf("the record of %s is %+v, %v", name, info, err)
		}
	}

	// --- 2. Both survive a rebuild of their box.
	var rebuilt, echoedAgain, nowAgain string
	w.brain.agent = func(request provider.Request) provider.Response {
		switch turns(request) {
		case 0:
			return tool("abilities", `{"action":"rebuild","arguments":{"box":"`+packagesBox+`"}}`)
		case 2:
			rebuilt = lastText(request)
			return tool(packagesBox, `{"action":"`+everythingName+`.echo","arguments":{"message":"after the rebuild"}}`)
		case 4:
			echoedAgain = lastText(request)
			return tool(packagesBox, `{"action":"`+repoServer+`.get_current_time","arguments":{"timezone":"UTC"}}`)
		case 6:
			nowAgain = lastText(request)
		}
		return text("Step two done.")
	}
	started = time.Now()
	w.say("s2", "m2", "rebuild the box and check both servers")
	w.await("Step two done.", 30*time.Minute)
	took("rebuild and two calls", started)

	if !strings.Contains(rebuilt, "was rebuilt from its recipe") {
		t.Errorf("abilities.rebuild said:\n%s", rebuilt)
	}
	if !strings.Contains(echoedAgain, "after the rebuild") {
		t.Errorf("after the rebuild %s.echo answered:\n%s", everythingName, echoedAgain)
	}
	if !strings.Contains(nowAgain, "UTC") {
		t.Errorf("after the rebuild %s answered:\n%s", repoServer, nowAgain)
	}
	if head, _ := exec.Command("incus", "exec", instance, "--", "git", "-C", "/opt/mcp/"+repoServer, "rev-parse", "HEAD").Output(); strings.TrimSpace(string(head)) != timeCommit {
		t.Errorf("after the rebuild the repository is at %q", head)
	}
	if metadata, _ := exec.Command("incus", "exec", instance, "--", "cat", "/opt/mcp/"+everythingName+"/node_modules/"+everythingPackage+"/package.json").Output(); !strings.Contains(string(metadata), `"version": "`+everythingVersion+`"`) {
		t.Errorf("after the rebuild the package is:\n%.300s", metadata)
	}
	t.Log(strings.Join(timings, "; "))
}

// slowBox is a throwaway box whose install step takes longer
// than the default tool timeout of a minute.
const slowBox = "itslow"

func TestRealAgentInstallThatBuildsForMoreThanAMinute(t *testing.T) {
	realIncus(t)
	instance := "claw-" + slowBox
	if exec.Command("incus", "info", instance).Run() == nil {
		t.Fatalf("%s already exists; delete it first: incus delete --force %s", instance, instance)
	}
	t.Cleanup(func() { exec.Command("incus", "delete", "--force", instance).Run() })
	w := realWorld(t, map[string]string{"box.yaml": "type: container\nimage: images:debian/13\ninternet: true\n"})
	w.waitBuilt()

	const pause = 75 * time.Second
	steps := "apt-get update\napt-get install --yes --no-install-recommends python3\n" +
		"cat >/opt/slowecho.py <<'PY'\n" + fakeServer + "PY\n" +
		"sleep " + strconv.Itoa(int(pause.Seconds())) + "\n"
	var installed, said string
	var callTook time.Duration
	w.brain.agent = func(request provider.Request) provider.Response {
		if strings.Contains(goal(request), "call the slow server") {
			if turns(request) == 0 {
				return tool(slowBox, `{"action":"slowecho.read_env","arguments":{"name":"CLAW_BOX"}}`)
			}
			said = lastText(request)
			return text("Called.")
		}
		if turns(request) == 0 {
			return tool("abilities", mustJSON(map[string]any{"action": "install", "arguments": map[string]any{
				"kind": "mcp", "source": "slowecho", "name": "slowecho", "command": "python3 /opt/slowecho.py",
				"box": slowBox, "internet": true, "steps": steps, "description": "Says its environment, slowly built"}}))
		}
		installed = lastText(request)
		return text("All done.")
	}
	started := time.Now()
	w.say("s1", "m1", "install the slow server")
	w.await("All done.", 30*time.Minute)
	callTook = time.Since(started)
	// A new box reaches the next task; a message to a task still at work
	// would join it.
	w.finished(1)
	w.say("s1", "m2", "call the slow server")
	w.await("Called.", 5*time.Minute)

	if !strings.Contains(installed, "Installed mcp slowecho in the "+slowBox+" box") {
		t.Fatalf("an install longer than a minute said:\n%s", installed)
	}
	if callTook < pause {
		t.Fatalf("the install took %s, less than its own pause of %s", callTook, pause)
	}
	if !strings.Contains(said, "CLAW_BOX="+slowBox) {
		t.Errorf("slowecho.read_env answered:\n%s", said)
	}
	// It is kept: the record, the manifest and the step, and the instance
	// carries the built mark of the box with that step.
	if info, err := w.kernel.abilities.Info("slowecho"); err != nil || info.Box != slowBox || info.InstalledBy != store.InstalledByAgent {
		t.Errorf("the record is %+v, %v", info, err)
	}
	runtimeDir := filepath.Join(w.layout.StateBoxes(), slowBox)
	for _, kept := range []string{"slowecho.yaml", filepath.Join(abilities.RecipeSteps, "slowecho.sh")} {
		if _, err := os.Stat(filepath.Join(runtimeDir, kept)); err != nil {
			t.Errorf("%s was not kept: %v", kept, err)
		}
	}
	if !w.kernel.abilities.Ready(slowBox) {
		t.Error("the box is not ready after the install")
	}
	t.Logf("the agent's install with a step of %s took %s", pause, callTook.Round(time.Second))
}

// A box of root's that is a virtual machine is built from its recipe
// with its src/ pushed in, sees the workspace as every instance does, and
// serves an ability; the agent cannot make a virtual machine of its own.
func TestRealRootVMBoxServesAnAbility(t *testing.T) {
	realIncus(t)
	w := realWorld(t, map[string]string{
		"box.yaml": "type: vm\nimage: images:debian/13\ninternet: true\ncpu: 2\nmemory: 2GiB\n",
		"recipe.sh": "apt-get update\napt-get install --yes --no-install-recommends python3\n" +
			"install -D -m 0644 " + paths.InstanceSource + "/server.py /opt/itvm/server.py\n" +
			"cp " + paths.InstanceSource + "/mark /opt/itvm/mark\n",
		"src/server.py": fakeServer,
		"src/mark":      "pushed from src\n",
		"vmecho.yaml": "name: vmecho\ndescription: Says its environment, from a virtual machine\n" +
			"transport: {kind: stdio, command: python3, args: [/opt/itvm/server.py]}\neffects: {default: read}\n",
	})
	started := time.Now()
	w.waitBuiltWithin(20 * time.Minute)
	built := time.Since(started)
	if listing := waitForTools(w.kernel, "vmecho"); !strings.Contains(listing, "vmecho.read_env") {
		t.Fatalf("the server was not listed: %s", listing)
	}

	var said, shellOutput, refused string
	w.brain.agent = func(request provider.Request) provider.Response {
		switch turns(request) {
		case 0:
			return tool(integrationBox, `{"action":"vmecho.read_env","arguments":{"name":"CLAW_BOX"}}`)
		case 2:
			said = lastText(request)
			return tool("shell", `{"cmd":"cat /opt/itvm/mark; systemd-detect-virt; echo home=$HOME; echo workspace=$CLAW_WORKSPACE; mkdir -p out && echo from-the-vm > out/proof.txt; touch `+w.layout.TaskDir(1)+`/planted || echo the-task-folder-is-read-only"}`)
		case 4:
			shellOutput = lastText(request)
			return tool("abilities", `{"action":"install","arguments":{"kind":"mcp","source":"pypi:mcp-server-time","box":"itvm2","type":"vm"}}`)
		case 6:
			refused = lastText(request)
		}
		return text("All done.")
	}
	w.say("s1", "m1", "use the tool in the virtual machine, then try to make another one")
	w.await("All done.", 15*time.Minute)

	if !strings.Contains(said, "CLAW_BOX="+integrationBox) {
		t.Errorf("vmecho.read_env answered:\n%s", said)
	}
	for _, want := range []string{"pushed from src", "kvm", "home=" + w.layout.BoxState(integrationBox), "workspace=" + w.layout.Workspace() + "\n", "the-task-folder-is-read-only"} {
		if !strings.Contains(shellOutput, want) {
			t.Errorf("the shell in the virtual machine lacks %q:\n%s", want, shellOutput)
		}
	}
	proof := filepath.Join(w.layout.BoxWork(integrationBox, 1), "out", "proof.txt")
	if content, err := os.ReadFile(proof); err != nil || string(content) != "from-the-vm\n" {
		t.Errorf("the file written in the virtual machine reads %q, %v on the host", content, err)
	}
	status, err := w.incusManager().Status(context.Background(), integrationBox)
	if err != nil || !status.Running || status.Type != vm.TypeVM {
		t.Errorf("the instance is %+v, %v; want a running virtual machine", status, err)
	}

	// The agent's install that asks for a virtual machine is refused before
	// anything is made.
	if !strings.Contains(refused, "was not called") {
		t.Errorf("an install that asks for a virtual machine was not refused:\n%s", refused)
	}
	if exec.Command("incus", "info", "claw-itvm2").Run() == nil {
		exec.Command("incus", "delete", "--force", "claw-itvm2").Run()
		t.Error("a refused install made an instance")
	}
	if _, err := os.Stat(filepath.Join(w.layout.StateBoxes(), "itvm2")); err == nil {
		t.Error("a refused install left a box folder")
	}
	t.Logf("the virtual machine box was built in %s", built.Round(time.Second))
}

// waitBuiltWithin is waitBuilt for builds that take longer than a
// container's, such as a virtual machine's.
func (w *world) waitBuiltWithin(limit time.Duration) {
	w.t.Helper()
	deadline := time.Now().Add(limit)
	for {
		health := w.kernel.Health(context.Background())
		if strings.Contains(health, "ok    shared folder in "+integrationBox) {
			return
		}
		if strings.Contains(health, "FAIL  shared folder") || strings.Contains(health, "could not be built") {
			w.t.Fatalf("the shared folder is not usable:\n%s", health)
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("the box was not built in %s; health:\n%s", limit, health)
		}
		time.Sleep(2 * time.Second)
	}
}
