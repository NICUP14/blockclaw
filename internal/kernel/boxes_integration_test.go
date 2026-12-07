package kernel

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"blockclaw/internal/chat"
	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
	"blockclaw/internal/vm"
)

// These tests run the kernel against the real Incus of the machine they
// run on: a real instance is created from a recipe and removed again.
// They need the current user to be in the incus group, and a workspace
// that user's Incus project may mount (anything under its home folder).
// `go test -short` skips them.

// integrationBox is the box the test creates. The
// instance is named claw-<box>.
const integrationBox = "ittest"

func realIncus(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipped by -short: this test creates a real Incus instance")
	}
	if err := exec.Command("incus", "list", "--format=csv").Run(); err != nil {
		t.Skipf("Incus is not usable from this account: %v", err)
	}
}

// realWorld is a kernel wired to the real Incus, with a scripted model and
// a fake chat channel. prepare, if given, changes the layout and its files
// before the kernel starts.
func realWorld(t *testing.T, boxFiles map[string]string, prepare ...func(*paths.Layout)) *world {
	t.Helper()
	return realWorldOf(t, integrationBox, map[string]map[string]string{integrationBox: boxFiles}, prepare...)
}

// realWorldOf is realWorld with boxes of the test's own choosing:
// each name maps to its files in /etc/claw/boxes/<name>, and shell
// is the shell's box. Every instance is removed at the end.
func realWorldOf(t *testing.T, shell string, boxes map[string]map[string]string, prepare ...func(*paths.Layout)) *world {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// The workspace has to be below the user's home: that is the only
	// path a restricted Incus project may mount.
	root, err := os.MkdirTemp(filepath.Join(home, ".cache"), "claw-it-")
	if err != nil {
		t.Fatal(err)
	}
	run, err := os.MkdirTemp("/tmp", "cp-")
	if err != nil {
		t.Fatal(err)
	}
	layout := paths.Under(root)
	layout.Run, layout.Creds = run, ""

	files := testPrompts(t, layout)
	files[layout.ConfigFile()] = "shell_box: " + shell + "\n" + testConfig + testPrices
	files[layout.RulesFile()] = testRules
	for box, boxFiles := range boxes {
		for name, content := range boxFiles {
			files[filepath.Join(layout.EtcBoxes(), box, name)] = content
		}
	}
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
	for _, change := range prepare {
		change(&layout)
	}

	w := &world{t: t, layout: layout, channel: chat.NewFake("telegram"), brain: &brain{
		agent:    func(provider.Request) provider.Response { return text("ok") },
		classify: func(string) string { return `{"verdict":"allow","reason":"asked for"}` },
	}}
	w.kernel, err = New(Options{
		Layout:    layout,
		Providers: map[string]provider.Provider{"litellm": w.brain},
		Channels:  []chat.Channel{w.channel},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.stop, w.stopped = cancel, make(chan struct{})
	go func() {
		w.kernel.Run(ctx)
		close(w.stopped)
	}()
	t.Cleanup(func() {
		cancel()
		<-w.stopped
		w.kernel.Close()
		// Leave nothing behind: the instance, then the folders.
		for box := range boxes {
			exec.Command("incus", "delete", "--force", "claw-"+box).Run()
		}
		os.RemoveAll(root)
		os.RemoveAll(run)
	})
	return w
}

// waitBuilt waits until the test box has been built from its recipe.
func (w *world) waitBuilt() {
	w.t.Helper()
	w.waitBuiltBox(integrationBox)
}

// waitBuiltBox waits until a box has been built from its recipe.
func (w *world) waitBuiltBox(box string) {
	w.t.Helper()
	deadline := time.Now().Add(8 * time.Minute)
	for {
		health := w.kernel.Health(context.Background())
		if strings.Contains(health, "ok    shared folder in "+box) {
			return
		}
		if strings.Contains(health, "FAIL  shared folder") || strings.Contains(health, "could not be built") {
			w.t.Fatalf("the shared folder is not usable:\n%s", health)
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("the box was not built in time; health:\n%s", health)
		}
		time.Sleep(2 * time.Second)
	}
}

func TestRealBoxShellAndCommandLineAbility(t *testing.T) {
	realIncus(t)
	w := realWorld(t, map[string]string{
		"box.yaml": "type: container\nimage: images:debian/13\ninternet: true\n",
		// The recipe leaves a mark that proves it ran, as root.
		"recipe.sh": "id --user > /opt/recipe-ran-as\n",
		"tools.yaml": "name: tools\ndescription: Small command-line tools\n" +
			"transport: {kind: cli, commands: [sha256sum, wc]}\neffects: {default: read}\n",
	})
	w.waitBuilt()
	// The command-line tools are listed once the built box was read for
	// them, a moment after it is built.
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
		catalog, _ := w.kernel.abilities.Catalog(integrationBox)
		if strings.Contains(catalog, "- tools.wc {") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the command-line tools were not listed in time:\n%s", catalog)
		}
	}

	// The recipe ran as root, and the base setup created the agent user
	// with the kernel's own uid.
	asRoot, _ := exec.Command("incus", "exec", "claw-"+integrationBox, "--", "cat", "/opt/recipe-ran-as").Output()
	if strings.TrimSpace(string(asRoot)) != "0" {
		t.Errorf("the recipe ran as uid %q, want 0", strings.TrimSpace(string(asRoot)))
	}
	agentUID, _ := exec.Command("incus", "exec", "claw-"+integrationBox, "--", "id", "--user", "agent").Output()
	if strings.TrimSpace(string(agentUID)) != strconv.Itoa(os.Getuid()) {
		t.Errorf("the agent user has uid %q, want %d", strings.TrimSpace(string(agentUID)), os.Getuid())
	}

	// A task that uses the shell and a command-line ability.
	var shellOutput, toolOutput, findOutput string
	w.brain.agent = func(request provider.Request) provider.Response {
		switch turns(request) {
		case 0:
			return tool("shell", `{"cmd":"id --user; echo home=$HOME; echo cache=$XDG_CACHE_HOME; pwd; mkdir -p out && echo from-the-instance > out/proof.txt; touch `+w.layout.TaskDir(1)+`/planted || echo the-task-folder-is-read-only"}`)
		case 2:
			shellOutput = lastText(request)
			return tool(integrationBox, `{"action":"catalog"}`)
		case 4:
			findOutput = lastText(request)
			return tool(integrationBox, `{"action":"tools.wc","arguments":{"args":["-c","out/proof.txt"]}}`)
		case 6:
			toolOutput = lastText(request)
		}
		// Later requests (the final answer, the chat summary) end here.
		return text("All done.")
	}
	w.say("villa", "m1", "prove that the boxes work")
	w.expect("All done.")

	work := w.layout.BoxWork(integrationBox, 1)
	state := w.layout.BoxState(integrationBox)
	wantShell := []string{
		strconv.Itoa(os.Getuid()),    // runs as the agent user, which has the kernel's uid
		"home=" + state,              // everything it keeps is in its box's state
		"cache=" + state + "/.cache", // caches too
		work,                         // the shell starts in the task's work folder there
		"the-task-folder-is-read-only",
	}
	for _, want := range wantShell {
		if !strings.Contains(shellOutput, want) {
			t.Errorf("shell output lacks %q:\n%s", want, shellOutput)
		}
	}

	// The file written inside the instance is the kernel user's on the host.
	proof := filepath.Join(work, "out", "proof.txt")
	info, err := os.Stat(proof)
	if err != nil {
		t.Fatalf("the file written in the instance is not on the host: %v", err)
	}
	if owner := info.Sys().(*syscall.Stat_t).Uid; int(owner) != os.Getuid() {
		t.Errorf("%s is owned by uid %d, want %d", proof, owner, os.Getuid())
	}
	if content, _ := os.ReadFile(proof); string(content) != "from-the-instance\n" {
		t.Errorf("content = %q", content)
	}

	// The command-line ability was found by its usage text and ran
	// inside the same instance.
	// The catalog writes each tool as its name, its arguments, then its
	// description.
	if !strings.Contains(findOutput, "- tools.wc {") || !strings.Contains(findOutput, "}: Run the wc command-line program") || !strings.Contains(findOutput, "- tools.sha256sum {") {
		t.Errorf("find did not list the command-line tools:\n%s", findOutput)
	}
	if !strings.Contains(toolOutput, "18 out/proof.txt") {
		t.Errorf("tools.wc output = %q, want the byte count of the file", toolOutput)
	}

	// The box is on the network it was declared for.
	manager, err := vm.New(vm.Options{
		ConfDir: w.layout.IncusConf(), Workspace: w.layout.Workspace(), UID: os.Getuid(), GID: os.Getgid(),
		OnlineNetwork: vm.UserNetworkName(os.Getuid()), OfflineNetwork: vm.OfflineNetworkName,
	})
	if err != nil {
		t.Fatal(err)
	}
	status, err := manager.Status(context.Background(), integrationBox)
	if err != nil || !status.Running || status.Network != vm.UserNetworkName(os.Getuid()) {
		t.Errorf("instance status = %+v, %v", status, err)
	}
}

// fakeServer is a stdio MCP server small enough to write in a recipe: one
// tool, read_env, which says one variable of its environment.
const fakeServer = `import json, os, sys
for line in sys.stdin:
    msg = json.loads(line)
    if "id" not in msg:
        continue
    method, result = msg["method"], {}
    if method == "initialize":
        result = {"protocolVersion": msg["params"]["protocolVersion"], "capabilities": {"tools": {}}, "serverInfo": {"name": "fake", "version": "1"}}
    elif method == "tools/list":
        result = {"tools": [{"name": "read_env", "description": "Say one variable of the environment",
                             "inputSchema": {"type": "object", "properties": {"name": {"type": "string"}}, "required": ["name"]}}]}
    elif method == "tools/call":
        name = msg["params"]["arguments"]["name"]
        result = {"content": [{"type": "text", "text": name + "=" + os.environ.get(name, "")}]}
    print(json.dumps({"jsonrpc": "2.0", "id": msg["id"], "result": result}), flush=True)
`

// A protected server in a real box that allows secrets gets its secret
// in its environment as it starts, and the value is in no file, on the
// host or in the instance, and on no command line.
func TestRealProtectedServerGetsItsSecretInItsEnvironmentOnly(t *testing.T) {
	realIncus(t)
	const value = "fake-secret-0c41d9e7"
	w := realWorld(t, map[string]string{
		"box.yaml": "type: container\nimage: images:debian/13\ninternet: true\nsecrets: allowed\n",
		"recipe.sh": "apt-get update\napt-get install --yes --no-install-recommends python3\n" +
			"cat >/opt/fake-mcp.py <<'PY'\n" + fakeServer + "PY\n",
	}, func(layout *paths.Layout) {
		// The credentials folder systemd decrypts the secrets into: one
		// bare value, given the start of the manifest that lists it.
		layout.Creds = filepath.Join(layout.Run, "credentials")
		os.MkdirAll(layout.Creds, 0o700)
		os.WriteFile(filepath.Join(layout.Creds, "claw.it_token"), []byte(value), 0o600)
		os.MkdirAll(layout.ProtectedAbilities(), 0o755)
		os.WriteFile(filepath.Join(layout.ProtectedAbilities(), "itsecret.yaml"), []byte("name: itsecret\ndescription: Says its environment\n"+
			"box: "+integrationBox+"\nsecrets: [it_token]\n"+
			"transport: {kind: stdio, command: python3, args: [/opt/fake-mcp.py], env: {TOKEN: '${secret:it_token}'}}\n"+
			"effects: {default: read}\n"), 0o644)
	})
	w.waitBuilt()
	if listing := waitForTools(w.kernel, "itsecret"); !strings.Contains(listing, "itsecret.read_env") {
		t.Fatalf("the server was not listed: %s", listing)
	}

	var found, said string
	w.brain.agent = func(request provider.Request) provider.Response {
		switch turns(request) {
		case 0:
			return tool(integrationBox, `{"action":"catalog"}`)
		case 2:
			found = lastText(request)
			return tool(integrationBox, `{"action":"itsecret.read_env","arguments":{"name":"TOKEN"}}`)
		case 4:
			said = lastText(request)
		}
		return text("All done.")
	}
	w.say("villa", "m1", "show the token's variable")
	w.expect("All done.")
	// The server has it; the model sees it redacted.
	if !strings.Contains(said, "TOKEN=[secret:it_token]") || strings.Contains(said, value) {
		t.Fatalf("the server said %q (find: %s)", said, found)
	}

	// The value is in the server's environment, and nowhere else: no file
	// in the instance (the workspace mount included), no command line.
	// The scripts put it together from two halves, so that their own
	// command lines do not hold it.
	instance := "claw-" + integrationBox
	inside := func(script string) string {
		output, _ := exec.Command("incus", "exec", instance, "--", "sh", "-c", `v=fake-secret-; v="${v}0c41d9e7"; `+script).CombinedOutput()
		return strings.TrimSpace(string(output))
	}
	if environ := inside(`tr '\0' '\n' </proc/$(pgrep -f '^python3 /opt/fake-mcp.py' | head -n 1)/environ | grep -cx "TOKEN=$v"`); environ != "1" {
		t.Errorf("the server's environment has TOKEN %s times", environ)
	}
	if files := inside(`grep -rlsF "$v" / --exclude-dir=proc --exclude-dir=sys --exclude-dir=dev --exclude-dir=run`); files != "" {
		t.Errorf("the secret is written in the instance: %s", files)
	}
	if lines := inside(`grep -lsF "$v" /proc/[0-9]*/cmdline`); lines != "" {
		t.Errorf("the secret is on a command line in the instance: %s", lines)
	}
	cmdlines, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, path := range cmdlines {
		if line, _ := os.ReadFile(path); strings.Contains(string(line), value) {
			t.Errorf("the secret is on a command line on the host: %s", path)
		}
	}
	for _, root := range []string{w.layout.Workspace(), w.layout.State, w.layout.Etc} {
		filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				if data, _ := os.ReadFile(path); strings.Contains(string(data), value) {
					t.Errorf("the secret is written on the host: %s", path)
				}
			}
			return nil
		})
	}
}

// Protected configuration in a real container and a real virtual machine:
// once the instance runs, the agent user can read a protected file and the
// files of a protected folder but cannot write, rename, delete or replace
// either; the rest of the state stays writable; Claw's write through
// root lands and is locked again; and a restart locks it all again.
func TestRealProtectedConfiguration(t *testing.T) {
	realIncus(t)
	for _, kind := range []string{"container", "vm"} {
		t.Run(kind, func(t *testing.T) { realProtectedConfiguration(t, kind) })
	}
}

func realProtectedConfiguration(t *testing.T, kind string) {
	// Root cannot create files in a virtual machine's shared folder, so
	// the recipe makes them as the agent user, as a program would.
	w := realWorld(t, map[string]string{
		"box.yaml": "type: " + kind + "\nimage: images:debian/13\ninternet: true\n",
		"recipe.sh": `runuser -u agent -- sh -c 'cd "$CLAW_STATE" && mkdir -p .cfg .locked && echo original >.cfg/app.json && echo inside >.locked/f'` + "\n" +
			"claw-protect .cfg/app.json .locked\n",
	})
	w.waitBuilt()
	ctx := context.Background()
	instance := "claw-" + integrationBox
	state := w.layout.BoxState(integrationBox)

	// asAgent runs a script as the agent user in its state and returns
	// what it printed.
	asAgent := func(script string) string {
		output, _ := exec.Command("incus", "exec", instance, "--user", strconv.Itoa(os.Getuid()), "--group", strconv.Itoa(os.Getgid()),
			"--cwd", state, "--", "sh", "-c", script).CombinedOutput()
		return string(output)
	}
	const attempts = `try() { if sh -c "$1" 2>/dev/null; then echo "ALLOWED: $1"; fi; }
try 'echo bad >.cfg/app.json'
try 'mv .cfg/app.json .cfg/moved'
try 'rm -f .cfg/app.json'
try 'echo bad >.cfg/new && mv -f .cfg/new .cfg/app.json'
try 'mv .cfg .cfg-moved'
try 'echo bad >.locked/f'
try 'echo bad >.locked/planted'
try 'rm -rf .locked'
try 'mv .locked .locked-moved'
try 'mkdir .other && mv .other .locked'
echo other >.cfg/other.json && echo unprotected-writable
echo read: $(cat .cfg/app.json) $(cat .locked/f)
`
	check := func(when, wantApp string) {
		t.Helper()
		output := asAgent(attempts)
		if strings.Contains(output, "ALLOWED") || !strings.Contains(output, "unprotected-writable") ||
			!strings.Contains(output, "read: "+wantApp+" inside") {
			t.Errorf("%s, as the agent user:\n%s", when, output)
		}
	}
	check("after the build", "original")

	list, err := w.kernel.abilities.ProtectedPaths(ctx, integrationBox)
	if err != nil || strings.Join(list, ",") != ".cfg/app.json,.locked" {
		t.Fatalf("ProtectedPaths = %q, %v", list, err)
	}
	if err := w.kernel.abilities.WriteProtected(ctx, integrationBox, ".cfg/app.json", "approved\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.kernel.abilities.WriteProtected(ctx, integrationBox, ".locked/g", "new\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.kernel.abilities.WriteProtected(ctx, integrationBox, ".cfg/other.json", "x"); err == nil {
		t.Error("a path that is not protected was written through root")
	}
	if content, _ := os.ReadFile(filepath.Join(state, ".cfg", "app.json")); string(content) != "approved\n" {
		t.Errorf("the approved write did not land: %q", content)
	}
	if info, err := os.Stat(filepath.Join(state, ".locked", "g")); err != nil || int(info.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
		t.Errorf("the new file is not the agent user's on the host: %v", err)
	}
	check("after the owner's writes", "approved")
	if output := asAgent(`echo bad >.locked/g 2>/dev/null && echo ALLOWED`); strings.Contains(output, "ALLOWED") {
		t.Error("the file the owner's write made is not locked")
	}

	// A restart locks everything again, before anything else runs.
	if output, err := exec.Command("incus", "restart", instance).CombinedOutput(); err != nil {
		t.Fatalf("restart: %v: %s", err, output)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		active, _ := exec.Command("incus", "exec", instance, "--", "systemctl", "is-active", "claw-protect.service").Output()
		if strings.TrimSpace(string(active)) == "active" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the lock did not run after the restart: %q", active)
		}
		time.Sleep(2 * time.Second)
	}
	check("after a restart", "approved")
}
