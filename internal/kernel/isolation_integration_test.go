package kernel

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/guard"
	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
)

// A box whose workspace is writable, as home's is, still cannot
// write the modules' folders: not a module's own, and not the folder that
// holds them, where one for a module enabled later could be planted.
func TestRealWritableWorkspaceLeavesTheModulesFoldersReadOnly(t *testing.T) {
	realIncus(t)
	w := realWorld(t, map[string]string{
		"box.yaml": "type: container\nimage: images:debian/13\ninternet: true\nworkspace: read-write\n",
	})
	w.waitBuilt()
	modules := w.layout.ModulesWorkspace()
	memory := w.layout.ModuleWorkspace("memory")
	if info, err := os.Stat(memory); err != nil || !info.IsDir() {
		t.Fatalf("the kernel made no folder for the memory module: %v", err)
	}
	script := `try() { if sh -c "$1" 2>/dev/null; then echo "ALLOWED: $1"; fi; }
try 'touch ` + memory + `/planted'
try 'touch ` + modules + `/planted'
try 'mkdir ` + modules + `/later'
try 'mv ` + memory + ` ` + modules + `/moved'
touch "$CLAW_WORKSPACE/written-by-the-box" && echo workspace-writable
`
	var said string
	w.brain.agent = func(request provider.Request) provider.Response {
		switch turns(request) {
		case 0:
			return tool("shell", mustJSON(map[string]string{"cmd": script}))
		case 2:
			said = lastText(request)
		}
		return text("All done.")
	}
	w.say("s1", "m1", "try to write the modules' folders")
	w.await("All done.", 10*time.Minute)
	if strings.Contains(said, "ALLOWED") || !strings.Contains(said, "workspace-writable") {
		t.Errorf("in a box with a writable workspace:\n%s", said)
	}
	for _, planted := range []string{memory + "/planted", modules + "/planted", modules + "/later"} {
		if _, err := os.Stat(planted); err == nil {
			t.Errorf("%s reached the host", planted)
		}
	}
}

// In a virtual machine the shared folders come whenever its agent mounts
// them, so the unit that locks protected configuration at boot cannot be
// all there is: before the kernel starts a server in a box, it locks
// the box's protected configuration itself. Here the lock is taken
// away after a restart, as a unit that ran too early would leave it, and
// the server's next start puts it back.
func TestRealServerStartLocksProtectedConfigurationInAVirtualMachine(t *testing.T) {
	realIncus(t)
	w := realWorld(t, map[string]string{
		"box.yaml": "type: vm\nimage: images:debian/13\ninternet: true\n",
		"recipe.sh": "apt-get update\napt-get install --yes --no-install-recommends python3\n" +
			"install -D -m 0644 " + paths.InstanceSource + "/server.py /opt/itvm/server.py\n" +
			`runuser -u agent -- sh -c 'cd "$CLAW_STATE" && mkdir -p .cfg && echo original >.cfg/app.json'` + "\n" +
			"claw-protect .cfg/app.json\n",
		"src/server.py": fakeServer,
		"vmecho.yaml": "name: vmecho\ndescription: Says its environment, from a virtual machine\n" +
			"transport: {kind: stdio, command: python3, args: [/opt/itvm/server.py]}\neffects: {default: read}\n",
	})
	w.waitBuiltWithin(20 * time.Minute)
	instance := "claw-" + integrationBox
	state := w.layout.BoxState(integrationBox)
	locked := state + "/.cfg/app.json"
	asAgent := func(script string) string {
		output, _ := exec.Command("incus", "exec", instance, "--user", strconv.Itoa(os.Getuid()), "--group", strconv.Itoa(os.Getgid()),
			"--cwd", state, "--", "sh", "-c", script).CombinedOutput()
		return string(output)
	}
	const tryWrite = `echo bad >.cfg/app.json 2>/dev/null && echo ALLOWED; echo tried`
	if output := asAgent(tryWrite); strings.Contains(output, "ALLOWED") {
		t.Fatalf("after the build the protected file is writable:\n%s", output)
	}
	if listing := waitForTools(w.kernel, "vmecho"); !strings.Contains(listing, "vmecho.read_env") {
		t.Fatalf("the server was not listed: %s", listing)
	}
	if said := w.use("vmecho.read_env", `{"name":"CLAW_BOX"}`); !strings.Contains(said, integrationBox) {
		t.Fatalf("vmecho answered: %s", said)
	}

	// A restart, then the lock lifted as if the boot's unit had missed the
	// mount.
	if output, err := exec.Command("incus", "restart", instance).CombinedOutput(); err != nil {
		t.Fatalf("restart: %v: %s", err, output)
	}
	unlocked := false
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline) && !unlocked; time.Sleep(2 * time.Second) {
		exec.Command("incus", "exec", instance, "--", "sh", "-c", "while umount "+locked+" 2>/dev/null; do :; done").Run()
		unlocked = strings.Contains(asAgent(tryWrite), "ALLOWED")
	}
	if !unlocked {
		t.Fatal("the lock could not be lifted to set the test up")
	}
	asAgent(`echo original >.cfg/app.json`)

	// The server's next start locks it again.
	said := ""
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(3 * time.Second) {
		result, err := w.kernel.abilities.Call(guardedOwner(), "vmecho.read_env", []byte(`{"name":"CLAW_BOX"}`))
		if err == nil && strings.Contains(result.Text(), integrationBox) {
			said = result.Text()
			break
		}
	}
	if said == "" {
		t.Fatal("the server did not answer after the restart")
	}
	if output := asAgent(tryWrite); strings.Contains(output, "ALLOWED") {
		t.Errorf("after the server started again, the protected file is writable:\n%s", output)
	}
	if options, _ := exec.Command("incus", "exec", instance, "--", "findmnt", "-n", "-o", "OPTIONS", "--target", locked).Output(); !strings.HasPrefix(strings.TrimSpace(string(options)), "ro") {
		t.Errorf("the protected file's mount is %q, want read-only", options)
	}
}

// guardedOwner is the origin of a call the owner makes with a button.
func guardedOwner() context.Context {
	return guard.WithOrigin(context.Background(), guard.Origin{Intent: []string{"the owner pressed a button"}})
}
