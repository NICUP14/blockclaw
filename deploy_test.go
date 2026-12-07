package blockclaw

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The scripts in tools/deploy/, rehearsed as root in a user namespace.
// tools/deploy/host-update.sh gets its own mount of a scratch folder over
// /etc/claw, and stand-ins for systemctl, runuser, the claw binary
// and blocks/install that write down how they were called, and one over
// /var/lib/claw for the blocks' receipts. -short
// skips these, like the other tests that need more of the machine than
// temporary folders.

// rehearseHostUpdate runs the script in a copy of the repository's layout
// and returns the log of the stand-ins, what it printed and whether it
// succeeded, and again, which runs it once more on the same host.
// installed names the blocks whose box is in /etc/claw/boxes, receipts
// those with a receipt in /var/lib/claw/blocks; bootstrapFails makes
// bootstrap report a FAIL. The stand-in for blocks/install writes a
// receipt, as the real one does.
func rehearseHostUpdate(t *testing.T, flag string, installed, receipts []string, bootstrapFails bool) (calls, output string, ok bool, etc string,
	again func() (calls, output string, ok bool)) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipped by -short: it needs a user namespace and a mount over /etc/claw")
	}
	if err := exec.Command("unshare", "-rm", "true").Run(); err != nil {
		t.Skipf("user namespaces are not available: %v", err)
	}
	for _, dir := range []string{"/etc/claw", "/var/lib/claw"} {
		if _, err := os.Stat(dir); err != nil {
			t.Skipf("%s does not exist to mount over", dir)
		}
	}
	root := t.TempDir()
	repo, etc, state, shims := filepath.Join(root, "repo"), filepath.Join(root, "etc"), filepath.Join(root, "state"), filepath.Join(root, "shims")
	log := filepath.Join(root, "calls.log")
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	script, err := os.ReadFile(filepath.Join("tools", "deploy", "host-update.sh"))
	if err != nil {
		t.Fatal(err)
	}
	logging, err := os.ReadFile(filepath.Join("tools", "log.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shipped, err := os.ReadFile(filepath.Join("etc", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(repo, "tools", "deploy", "host-update.sh"), string(script), 0o755)
	write(filepath.Join(repo, "tools", "log.sh"), string(logging), 0o644)
	write(filepath.Join(repo, "etc", "config.yaml"), string(shipped), 0o644)
	stand := func(name string) string {
		return "#!/bin/bash\necho \"" + name + " $*\" >>" + log + "\n"
	}
	// Bootstrap puts the shipped config.yaml in place under --force, as
	// the real one does, and fails when told to.
	clawShim := stand("claw") + `case "$1" in
bootstrap) [[ "$2" == --force ]] && cp ` + filepath.Join(repo, "etc", "config.yaml") + ` /etc/claw/config.yaml
    exit ` + map[bool]string{true: "1", false: "0"}[bootstrapFails] + ` ;;
version) echo test-version ;;
esac
`
	write(filepath.Join(repo, "bin", "claw"), clawShim, 0o755)
	write(filepath.Join(repo, "blocks", "install"), stand("blocks/install")+
		"mkdir -p /var/lib/claw/blocks && echo \"skill\t/etc/claw/skills/$1-guide\" >/var/lib/claw/blocks/\"$1\".installed\n", 0o755)
	for _, name := range []string{"alpha", "beta", "gamma", "delta", "epsilon"} {
		write(filepath.Join(repo, "blocks", name, "README.md"), "x", 0o644)
	}
	// delta's protected ability is on the host as the block ships it;
	// epsilon's is the owner's, which differs (one blocks/uninstall kept).
	for _, name := range []string{"delta", "epsilon"} {
		write(filepath.Join(repo, "blocks", name, "ability.yaml"), "name: "+name+"\n", 0o644)
	}
	write(filepath.Join(etc, "abilities", "delta.yaml"), "name: delta\n", 0o644)
	write(filepath.Join(etc, "abilities", "epsilon.yaml"), "name: epsilon\n# mine\n", 0o644)
	// Claw counts as stopped, so the script's way out starts it.
	write(filepath.Join(shims, "systemctl"), stand("systemctl")+"[[ \"$1\" == is-active ]] && exit 3\nexit 0\n", 0o755)
	write(filepath.Join(shims, "runuser"), stand("runuser"), 0o755)

	os.MkdirAll(filepath.Join(etc, "boxes"), 0o755)
	for _, name := range installed {
		os.MkdirAll(filepath.Join(etc, "boxes", name), 0o755)
	}
	os.MkdirAll(filepath.Join(state, "blocks"), 0o700)
	for _, name := range receipts {
		write(filepath.Join(state, "blocks", name+".installed"), "skill\t/etc/claw/skills/"+name+"-guide\n", 0o600)
	}
	owner := strings.Replace(string(shipped), "owner_ids: [123456789]", "owner_ids: [42]", 1)
	write(filepath.Join(etc, "config.yaml"), owner, 0o644)

	again = func() (string, string, bool) {
		os.Remove(log)
		command := exec.Command("unshare", "-rm", "bash", "-c", `mount --bind "$1" /etc/claw && mount --bind "$2" /var/lib/claw && exec bash "$3" $4`,
			"rehearsal", etc, state, filepath.Join(repo, "tools", "deploy", "host-update.sh"), flag)
		command.Env = append(os.Environ(), "PATH="+shims+":"+os.Getenv("PATH"), "SUDO_USER=tester")
		printed, err := command.CombinedOutput()
		logged, _ := os.ReadFile(log)
		return string(logged), string(printed), err == nil
	}
	calls, output, ok = again()
	return calls, output, ok, etc, again
}

func TestHostUpdateRunsItsStepsInOrderAndReinstallsOnlyInstalledBlocks(t *testing.T) {
	calls, output, ok, _, _ := rehearseHostUpdate(t, "", []string{"beta"}, nil, false)
	if !ok {
		t.Fatalf("the script failed:\n%s", output)
	}
	want := []string{
		"runuser -u tester -- make -C",
		"systemctl stop claw",
		"claw bootstrap --update",
		"systemctl restart claw-offline-net",
		"blocks/install beta",
		"systemctl restart claw-litellm claw",
		"claw status",
		"claw doctor",
		"claw version",
	}
	at := 0
	for _, step := range want {
		found := strings.Index(calls[at:], step)
		if found < 0 {
			t.Fatalf("%q missing or out of order in:\n%s\n%s", step, calls, output)
		}
		at += found + len(step)
	}
	if !strings.HasSuffix(strings.TrimSpace(output), "host-update: done, every step ok") {
		t.Errorf("the update does not end with its summary:\n%s", output)
	}
	if strings.Contains(calls, "blocks/install alpha") {
		t.Errorf("a block that is not installed was installed:\n%s", calls)
	}
}

// Receipts decide which blocks are installed again. A block installed
// before receipts existed is found by its box, its step or its protected
// ability as the block ships it, and installed once, which writes its
// receipt; the next update goes by receipts alone. A receipt of a block no
// longer in the repository is reported, never installed.
func TestHostUpdateReinstallsTheBlocksThatHaveAReceiptAndWritesTheMissingOnesOnce(t *testing.T) {
	calls, output, ok, _, again := rehearseHostUpdate(t, "", []string{"beta"}, []string{"gamma", "gone"}, false)
	if !ok {
		t.Fatalf("the script failed:\n%s", output)
	}
	if !strings.Contains(calls, "blocks/install beta\nblocks/install delta\nblocks/install gamma\n") {
		t.Errorf("the blocks with a box, a shipped ability or a receipt were not installed again, in order:\n%s", calls)
	}
	for _, line := range []string{"-- beta: no receipt yet: installed once to write one", "-- delta: no receipt yet: installed once to write one",
		"-- gamma\n", "-- gone: installed, but no longer in blocks/, so not installed again; to remove it: sudo bin/claw uninstall gone"} {
		if !strings.Contains(output, line) {
			t.Errorf("the output lacks %q:\n%s", line, output)
		}
	}
	for _, name := range []string{"alpha", "epsilon", "gone"} {
		if strings.Contains(calls, "blocks/install "+name) {
			t.Errorf("%s was installed:\n%s", name, calls)
		}
	}

	// The second update: every block found has its receipt now.
	calls, output, ok = again()
	if !ok || !strings.Contains(calls, "blocks/install beta\nblocks/install delta\nblocks/install gamma\n") {
		t.Fatalf("the second update: ok=%v\n%s\n%s", ok, calls, output)
	}
	if strings.Contains(output, "no receipt yet") {
		t.Errorf("the second update still found a block without a receipt:\n%s", output)
	}
}

func TestHostUpdateKeepsWhatItPrintsInLogsForTheOwnerOnly(t *testing.T) {
	_, output, ok, _, _ := rehearseHostUpdate(t, "", nil, nil, false)
	if !ok {
		t.Fatalf("the script failed:\n%s", output)
	}
	if !strings.Contains(output, "== 6. Doctor") {
		t.Errorf("the steps no longer reach the screen:\n%s", output)
	}
	_, logs, _ := strings.Cut(output, "(this run is logged in ")
	path, _, _ := strings.Cut(logs, ")")
	if !regexp.MustCompile(`/logs/host-update-\d{4}-\d\d-\d\d-\d{4}\.log$`).MatchString(path) {
		t.Fatalf("the log is named %q:\n%s", path, output)
	}
	logged, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(logged), "== 6. Doctor") {
		t.Errorf("the log lacks the steps (%v):\n%s", err, logged)
	}
	for file, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		info, err := os.Stat(file)
		if err != nil {
			t.Error(err)
		} else if info.Mode().Perm() != want {
			t.Errorf("%s has mode %o, want %o: it holds task texts", file, info.Mode().Perm(), want)
		}
	}
}

func TestHostUpdateForceKeepsTheOwnersIDsEvenWhenBootstrapFails(t *testing.T) {
	for _, fails := range []bool{false, true} {
		calls, output, ok, etc, _ := rehearseHostUpdate(t, "--force", nil, nil, fails)
		if ok == fails {
			t.Errorf("bootstrap failing = %v, but the script succeeded = %v:\n%s", fails, ok, output)
		}
		if !strings.Contains(calls, "claw bootstrap --force") {
			t.Errorf("bootstrap --force was not run:\n%s", calls)
		}
		config, _ := os.ReadFile(filepath.Join(etc, "config.yaml"))
		if !strings.Contains(string(config), "owner_ids: [42]") {
			t.Errorf("bootstrap failing = %v: the owner's ids are lost:\n%s\n%s", fails, output, config)
		}
		if fails && strings.Contains(calls, "systemctl restart claw-litellm") {
			t.Errorf("services were restarted after bootstrap failed:\n%s", calls)
		}
		if stop := strings.Index(calls, "systemctl stop claw\n"); stop < 0 || stop > strings.Index(calls, "claw bootstrap") {
			t.Errorf("Claw was not stopped before bootstrap replaced its files:\n%s", calls)
		}
		if fails && !strings.Contains(calls, "systemctl start claw\n") {
			t.Errorf("Claw was left stopped after bootstrap failed:\n%s", calls)
		}
	}
}

func TestHostUpdateRefusesAnUnknownFlag(t *testing.T) {
	calls, output, ok, _, _ := rehearseHostUpdate(t, "--fast", nil, nil, false)
	if ok || !strings.Contains(output, "usage:") || calls != "" {
		t.Errorf("ok %v, calls %q:\n%s", ok, calls, output)
	}
}

// The cloud-init file that sets a VPS up from a release: the two values
// to set come first, it names no secret, user or key, it fetches over
// HTTPS only and installs nothing its SHA256SUMS does not match, and its
// script is valid sh.
func TestTheCloudInitFileHoldsNoSecretAndInstallsOnlyACheckedPackage(t *testing.T) {
	data, err := os.ReadFile("tools/cloud-init/blockclaw.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "#cloud-config\n") {
		t.Error("cloud-init reads the file only when its first line is #cloud-config")
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	for key := range doc {
		if key != "write_files" && key != "runcmd" {
			t.Errorf("the file sets %s; it sets up BlockClaw and nothing of the server's own (users, keys, passwords)", key)
		}
	}
	var files struct {
		WriteFiles []struct{ Path, Content string } `yaml:"write_files"`
	}
	if err := yaml.Unmarshal(data, &files); err != nil || len(files.WriteFiles) != 2 {
		t.Fatalf("want two files, the release and the script: %v", err)
	}
	release, script := files.WriteFiles[0].Content, files.WriteFiles[1].Content
	if release != "BLOCKCLAW_VERSION=X.Y.Z\nBLOCKCLAW_RELEASES=https://github.com/OWNER/blockclaw/releases/download\n" {
		t.Errorf("the first entry is the release to set, with placeholders the script refuses:\n%s", release)
	}
	for _, want := range []string{"--proto '=https' --proto-redir '=https'", "sha256sum --check --strict", "claw bootstrap", "X.Y.Z", "OWNER"} {
		if !strings.Contains(script, want) && !strings.Contains(release+script, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	scriptFile := filepath.Join(t.TempDir(), "install")
	if err := os.WriteFile(scriptFile, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("sh", "-n", scriptFile).CombinedOutput(); err != nil {
		t.Errorf("sh -n: %v: %s", err, output)
	}
	if regexp.MustCompile(`(?i)ssh-(rsa|ed25519)|BEGIN .*PRIVATE|password:|token:`).Match(data) {
		t.Error("the file holds a key, password or token")
	}
}
