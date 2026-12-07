package abilities

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"blockclaw/internal/paths"
)

// Every instance gets the helper and its unit with the base setup, and a
// build ends by locking what the recipe protected.
func TestEveryBuildInstallsTheProtectHelperAndEndsWithTheLock(t *testing.T) {
	if strings.Contains(baseSetup, protectSlot) || !strings.Contains(baseSetup, protectScript) {
		t.Fatal("the base setup does not carry protect.sh in place of its slot")
	}
	h := newHarness(t, nil)
	h.service.buildMissing(context.Background())
	scripts := h.instances.scripts
	if len(scripts) < 3 || scripts[0] != baseSetup || scripts[len(scripts)-2] != lockScript {
		t.Fatalf("scripts = %q, want the base setup first and the lock before the built mark", scripts)
	}
	if !strings.Contains(baseSetup, "systemctl enable claw-protect.service") {
		t.Error("the unit that locks at every start is not enabled")
	}
}

// The list comes from root inside the instance, is read once per build,
// and keeps only paths inside the state.
func TestProtectedPathsAreReadFromTheInstanceAsRootOncePerBuild(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()
	if _, err := h.service.ProtectedPaths(ctx, "default"); err == nil {
		t.Error("the list of a box that is not built yet was read")
	}
	h.service.buildMissing(ctx)
	reads := 0
	h.instances.run = func(box string, request ExecRequest) ExecOutput {
		if strings.Join(request.Argv, " ") == paths.InstanceProtectHelper+" list" && request.Root && box == "default" {
			reads++
			return ExecOutput{Stdout: []byte(".config/app/settings.json\n/etc/passwd\n../other/x\n.imap-mcp\n")}
		}
		return ExecOutput{ExitCode: 1, Stderr: []byte("unexpected " + strings.Join(request.Argv, " "))}
	}
	for range 2 {
		list, err := h.service.ProtectedPaths(ctx, "default")
		if err != nil || !slices.Equal(list, []string{".config/app/settings.json", ".imap-mcp"}) {
			t.Fatalf("ProtectedPaths = %q, %v", list, err)
		}
	}
	if reads != 1 {
		t.Errorf("the list was read %d times, want once", reads)
	}
	if err := h.service.Rebuild(ctx, "default", false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.service.ProtectedPaths(ctx, "default"); err != nil || reads != 2 {
		t.Errorf("after a rebuild the list was not read again: %d reads, %v", reads, err)
	}
}

// A write goes through root inside the instance, with the content on its
// input, and the box's servers start again to read it.
func TestWriteProtectedWritesThroughRootAndRestartsTheServers(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()
	h.service.buildMissing(ctx)
	var seen ExecRequest
	var content string
	h.instances.run = func(_ string, request ExecRequest) ExecOutput {
		seen = request
		body, _ := io.ReadAll(request.Stdin)
		content = string(body)
		return ExecOutput{}
	}
	if err := h.service.WriteProtected(ctx, "default", ".imap-mcp/accounts.json", "[]\n"); err != nil {
		t.Fatal(err)
	}
	if !seen.Root || !slices.Equal(seen.Argv, []string{paths.InstanceProtectHelper, "write", ".imap-mcp/accounts.json"}) || content != "[]\n" {
		t.Errorf("request = %+v with %q", seen, content)
	}
	for _, bad := range []string{"../default/x", "/etc/passwd", "a/../../b", ""} {
		if err := h.service.WriteProtected(ctx, "default", bad, "x"); err == nil {
			t.Errorf("%q was written", bad)
		}
	}
	h.instances.run = func(string, ExecRequest) ExecOutput {
		return ExecOutput{ExitCode: 1, Stderr: []byte("claw-protect: x is not protected")}
	}
	if err := h.service.WriteProtected(ctx, "default", "x", "x"); err == nil || !strings.Contains(err.Error(), "is not protected") {
		t.Errorf("a refused write = %v", err)
	}
}

// The helper itself, run here as a script with a scratch state and list:
// what a recipe protects is listed once, a list that is not root's is not
// protected, and paths outside the state are refused. Locking needs root and
// is tested against real instances (internal/kernel).
func TestTheProtectHelperKeepsItsList(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("runs as a user")
	}
	dir := t.TempDir()
	helper := filepath.Join(dir, "claw-protect")
	list := filepath.Join(dir, "protected")
	conf := filepath.Join(dir, "protect.conf")
	script := strings.Replace(protectScript, ". /etc/claw/protect.conf\nlist=/etc/claw/protected", ". "+conf+"\nlist="+list, 1)
	if script == protectScript {
		t.Fatal("the helper's configuration lines changed; update this test")
	}
	write(t, helper, script)
	write(t, conf, "state="+filepath.Join(dir, "state")+"\nuid=1\ngid=1\n")
	write(t, list, ".imap-mcp/accounts.json\n")
	os.Chmod(helper, 0o755)
	run := func(args ...string) (string, error) {
		output, err := exec.Command(helper, args...).CombinedOutput()
		return string(output), err
	}
	// The list is this user's here, not root's, so it is not trusted.
	if out, err := run("list"); err == nil || !strings.Contains(out, "is not root's") {
		t.Errorf("list = %q, %v", out, err)
	}
	for _, bad := range []string{"/etc", "../x", "a/./b", "a//b", "a/"} {
		if out, err := run(bad); err == nil || !strings.Contains(out, "is not a path inside the state") {
			t.Errorf("protecting %q: %q, %v", bad, out, err)
		}
	}
	if out, err := run("write", "../x"); err == nil || !strings.Contains(out, "is not a path inside the state") {
		t.Errorf("write ../x: %q, %v", out, err)
	}
}

// Before a server starts in a box, the kernel locks the box's
// protected configuration as root, whatever the instance's own unit did
// at boot (a virtual machine's shared folders may come after it); a lock
// that fails keeps the server from starting.
func TestServersStartOnlyAfterTheProtectedConfigurationIsLocked(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()
	write(t, filepath.Join(h.layout.EtcBoxes(), "default", "tool.yaml"), manifestYAML("tool", "A tool"))
	h.sync()
	h.service.buildMissing(ctx)
	manifest, ok := h.service.manifest("tool")
	if !ok {
		t.Fatal("the manifest was not loaded")
	}
	if err := h.service.probe(ctx, manifest); err != nil {
		t.Fatal(err)
	}
	h.service.disconnect("tool")
	entries := h.instances.entries()
	lock := slices.Index(entries, "exec default: "+lockScript)
	start := slices.IndexFunc(entries, func(entry string) bool { return strings.HasPrefix(entry, "command default:") })
	if lock < 0 || start < 0 || lock > start {
		t.Fatalf("the lock did not come before the server's start: %q", entries)
	}

	h.instances.run = func(_ string, request ExecRequest) ExecOutput {
		if strings.Join(request.Argv, " ") == lockScript && request.Root {
			return ExecOutput{ExitCode: 1, Stderr: []byte("claw-protect: /state is not mounted")}
		}
		return ExecOutput{}
	}
	before := len(h.instances.entries())
	err := h.service.probe(ctx, manifest)
	if err == nil || !strings.Contains(err.Error(), "could not be locked") || !strings.Contains(err.Error(), "is not mounted") {
		t.Errorf("probe with a failed lock: %v", err)
	}
	for _, entry := range h.instances.entries()[before:] {
		if strings.HasPrefix(entry, "command ") {
			t.Errorf("the server started although the lock failed: %q", entry)
		}
	}
}
