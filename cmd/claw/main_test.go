package main

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"blockclaw/internal/kernel"
	"blockclaw/internal/paths"
)

// fakeKernel answers the control socket and records what it was asked.
type fakeKernel struct {
	mu       sync.Mutex
	requests []kernel.ControlRequest
	reply    kernel.ControlResponse
}

func (f *fakeKernel) asked() []kernel.ControlRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]kernel.ControlRequest(nil), f.requests...)
}

// last returns the only request the command line sent.
func (f *fakeKernel) last(t *testing.T) kernel.ControlRequest {
	t.Helper()
	asked := f.asked()
	if len(asked) != 1 {
		t.Fatalf("the kernel was asked %d times, want once: %+v", len(asked), asked)
	}
	return asked[0]
}

// withKernel points the command line at a temporary layout whose control
// socket is answered by a fake kernel.
func withKernel(t *testing.T) *fakeKernel {
	t.Helper()
	// A socket path has to be short; t.TempDir can be too long.
	run, err := os.MkdirTemp("", "cp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	root := t.TempDir()
	t.Setenv("CLAW_RUN", run)
	t.Setenv("CLAW_ETC", filepath.Join(root, "etc"))
	t.Setenv("CLAW_STATE", filepath.Join(root, "state"))
	t.Setenv("CLAW_HOME", filepath.Join(root, "home"))

	listener, err := net.Listen("unix", paths.Default().ControlSocket())
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeKernel{reply: kernel.ControlResponse{Text: "done"}}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request kernel.ControlRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fake.mu.Lock()
		fake.requests = append(fake.requests, request)
		reply := fake.reply
		fake.mu.Unlock()
		json.NewEncoder(w).Encode(reply)
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return fake
}

func TestCommandsReachTheKernel(t *testing.T) {
	cases := []struct {
		line    string
		command string
		args    map[string]string
	}{
		{"status", "status", nil},
		{"abilities list", "abilities.list", nil},
		{"abilities info browser", "abilities.info", map[string]string{"name": "browser"}},
		{"abilities remove browser", "abilities.remove", map[string]string{"name": "browser"}},
		{"abilities enable browser", "abilities.enable", map[string]string{"name": "browser"}},
		{"abilities disable browser", "abilities.disable", map[string]string{"name": "browser"}},
		{"abilities update browser", "abilities.update", map[string]string{"name": "browser"}},
		{"abilities pin browser", "abilities.pin", map[string]string{"name": "browser", "pinned": "true"}},
		{"abilities unpin browser", "abilities.pin", map[string]string{"name": "browser", "pinned": "false"}},
		{"abilities rebuild web", "abilities.rebuild", map[string]string{"box": "web", "reset_state": "false"}},
		// The flag is accepted on either side of the box.
		{"abilities rebuild web --reset-state", "abilities.rebuild", map[string]string{"box": "web", "reset_state": "true"}},
		{"abilities rebuild --reset-state web", "abilities.rebuild", map[string]string{"box": "web", "reset_state": "true"}},
	}
	for _, test := range cases {
		t.Run(test.line, func(t *testing.T) {
			fake := withKernel(t)
			if err := run(strings.Fields(test.line)); err != nil {
				t.Fatal(err)
			}
			request := fake.last(t)
			if request.Command != test.command {
				t.Errorf("command = %q, want %q", request.Command, test.command)
			}
			for name, want := range test.args {
				if request.Args[name] != want {
					t.Errorf("argument %s = %q, want %q", name, request.Args[name], want)
				}
			}
			if len(request.Args) != len(test.args) {
				t.Errorf("arguments = %v, want %v", request.Args, test.args)
			}
		})
	}
}

// Any other command is a module's: the command line names none, and
// sends the words along with the named arguments read out of them, for the
// kernel to find the module's command.
func TestAModulesCommandGoesToTheKernelWithItsWords(t *testing.T) {
	cases := []struct {
		line    string
		command string
		words   []string
		args    map[string]string
	}{
		{"issues", "issues", nil, map[string]string{}},
		{"issues export --status open", "issues", []string{"export"}, map[string]string{"status": "open"}},
		{"issues export --status=fixed", "issues", []string{"export"}, map[string]string{"status": "fixed"}},
		{"issues fix 12", "issues", []string{"fix", "12"}, map[string]string{}},
		{"jobs run --now digest", "jobs", []string{"run"}, map[string]string{"now": "digest"}},
		{"jobs run digest --now", "jobs", []string{"run", "digest"}, map[string]string{"now": "true"}},
	}
	for _, test := range cases {
		t.Run(test.line, func(t *testing.T) {
			fake := withKernel(t)
			if err := run(strings.Fields(test.line)); err != nil {
				t.Fatal(err)
			}
			request := fake.last(t)
			if request.Command != test.command || strings.Join(request.Words, " ") != strings.Join(test.words, " ") {
				t.Errorf("request = %q %q, want %q %q", request.Command, request.Words, test.command, test.words)
			}
			if len(request.Args) != len(test.args) {
				t.Errorf("arguments = %v, want %v", request.Args, test.args)
			}
			for name, want := range test.args {
				if request.Args[name] != want {
					t.Errorf("argument %s = %q, want %q", name, request.Args[name], want)
				}
			}
		})
	}
}

func TestCapsAddSendsALocalSourceAlong(t *testing.T) {
	fake := withKernel(t)
	skill := filepath.Join(t.TempDir(), "hello")
	os.MkdirAll(skill, 0o755)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: hello\ndescription: Say hello\n---\n"), 0o644)

	if err := run([]string{"abilities", "add", "skill", skill}); err != nil {
		t.Fatal(err)
	}
	request := fake.last(t)
	if request.Command != "abilities.add" || request.Args["kind"] != "skill" || request.Args["source"] != skill {
		t.Errorf("request = %q %v", request.Command, request.Args)
	}
	// The kernel runs as another user and cannot read the caller's files.
	if len(request.Archive) == 0 {
		t.Error("the folder was not sent along")
	}
}

func TestCapsAddPassesARemoteSourceAndItsOptions(t *testing.T) {
	fake := withKernel(t)
	steps := filepath.Join(t.TempDir(), "steps.sh")
	os.WriteFile(steps, []byte("apt-get install --yes gdal-bin\n"), 0o644)

	err := run([]string{"abilities", "add", "mcp", "npm:@acme/gis-server@1.4.0",
		"--box", "gis", "--internet", "--name", "gis", "--description", "Maps", "--steps", steps})
	if err != nil {
		t.Fatal(err)
	}
	request := fake.last(t)
	want := map[string]string{
		"kind": "mcp", "source": "npm:@acme/gis-server@1.4.0", "box": "gis", "internet": "true",
		"name": "gis", "description": "Maps", "steps": "apt-get install --yes gdal-bin\n",
	}
	for name, value := range want {
		if request.Args[name] != value {
			t.Errorf("argument %s = %q, want %q", name, request.Args[name], value)
		}
	}
	if len(request.Archive) != 0 {
		t.Error("an archive was sent for a source that is not a local file")
	}
}

func TestTheKernelsRefusalBecomesTheCommandsError(t *testing.T) {
	fake := withKernel(t)
	fake.reply = kernel.ControlResponse{Error: `nothing named "nope" is installed`}
	err := run([]string{"abilities", "info", "nope"})
	if err == nil || !strings.Contains(err.Error(), `nothing named "nope" is installed`) {
		t.Errorf("err = %v", err)
	}
}

func TestWithoutAKernelTheCommandSaysHowToStartIt(t *testing.T) {
	t.Setenv("CLAW_RUN", t.TempDir())
	err := run([]string{"status"})
	if err == nil || !strings.Contains(err.Error(), "sudo systemctl start claw") {
		t.Errorf("err = %v", err)
	}
}

func TestMistypedCommandsAreRefusedBeforeAnythingIsSent(t *testing.T) {
	for line, want := range map[string]string{
		"--frobnicate":                 `unknown option "--frobnicate"`,
		"abilities":                    "abilities needs a subcommand",
		"abilities frobnicate":         `unknown abilities subcommand "frobnicate"`,
		"abilities info":               "usage: claw abilities info <name>",
		"abilities pin":                "usage: claw abilities pin <name>",
		"abilities rebuild":            "usage: claw abilities rebuild <box>",
		"abilities rebuild web cad":    "usage: claw abilities rebuild <box>",
		"abilities add skill":          "usage: claw abilities add",
		"secret":                       "secret needs a subcommand",
		"secret set":                   "usage: claw secret set <name>",
		"secret target x":              "usage: claw secret target <name> <target>...",
		"secret frobnicate":            `unknown secret subcommand "frobnicate"`,
		"abilities add skill x --nope": "flag provided but not defined",
	} {
		t.Run(line, func(t *testing.T) {
			fake := withKernel(t)
			err := run(strings.Fields(line))
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to contain %q", err, want)
			}
			if asked := fake.asked(); len(asked) != 0 {
				t.Errorf("the kernel was asked anyway: %+v", asked)
			}
		})
	}
}

func TestHelpAndVersionNeedNoKernel(t *testing.T) {
	t.Setenv("CLAW_RUN", t.TempDir())
	for _, line := range [][]string{nil, {"help"}, {"--help"}, {"version"}} {
		if err := run(line); err != nil {
			t.Errorf("claw %v: %v", line, err)
		}
	}
}

func TestOnlyRootChangesTheHostOrTheProtectedZone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("this test checks what an ordinary user is refused")
	}
	fake := withKernel(t)
	manifest := filepath.Join(t.TempDir(), "mail.yaml")
	os.WriteFile(manifest, []byte("name: mail\ndescription: Mail\ntransport: {kind: stdio, command: /bin/true}\neffects: {default: read}\n"), 0o644)

	for line, want := range map[string]string{
		"bootstrap":                    "run it with sudo",
		"secret set anthropic_api_key": "run this with sudo",
		"abilities add mcp " + manifest + " --protected": "the protected zone belongs to root",
	} {
		err := run(strings.Fields(line))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("claw %s: err = %v, want it to contain %q", line, err, want)
		}
	}
	// A protected install never goes through the kernel.
	if asked := fake.asked(); len(asked) != 0 {
		t.Errorf("the kernel was asked: %+v", asked)
	}
	if err := run([]string{"abilities", "add", "skill", manifest, "--protected"}); err == nil || !strings.Contains(err.Error(), "only an mcp can be protected") {
		t.Errorf("err = %v", err)
	}
}

func TestASecretIsReadFromAPipeWithoutItsLineEnd(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdin
	os.Stdin = reader
	t.Cleanup(func() { os.Stdin = original })

	go func() {
		writer.WriteString("ana@example.org\r\ns3cret value\r\n")
		writer.Close()
	}()
	// A login's two parts come one line each.
	input := bufio.NewReader(os.Stdin)
	user, err := readSecret(input, "User name for login_portal")
	if err != nil || user != "ana@example.org" {
		t.Errorf("user = %q, %v", user, err)
	}
	value, err := readSecret(input, "Password for login_portal")
	if err != nil || value != "s3cret value" {
		t.Errorf("value = %q, %v", value, err)
	}

	// Nothing on the pipe is an error, not an empty secret.
	empty, emptyWriter, _ := os.Pipe()
	emptyWriter.Close()
	os.Stdin = empty
	if _, err := readSecret(bufio.NewReader(empty), "Value for anthropic_api_key"); err == nil {
		t.Error("an empty input was accepted as a secret")
	}
}

// A manifest goes into the folder the kernel watches in one step: the
// kernel never sees half a file, nor a temporary one it would load.
func TestAProtectedManifestIsWrittenInOneStep(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "notes.yaml")
	os.WriteFile(target, []byte("old"), 0o600)
	if err := writeAtomically(target, []byte("name: notes\n")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if content, _ := os.ReadFile(target); string(content) != "name: notes\n" || info.Mode().Perm() != 0o644 {
		t.Errorf("the manifest = %q, mode %v", content, info.Mode().Perm())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("files left beside it: %v", entries)
	}
}

// doctor --deep refuses at once without root, saying how to run it, and
// doctor takes no other flag or argument.
func TestDoctorDeepRefusesWithoutRootAndDoctorTakesNothingElse(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs as root, where doctor --deep would check this machine")
	}
	if err := run([]string{"doctor", "--deep"}); err == nil || !strings.Contains(err.Error(), "run: sudo claw doctor --deep") {
		t.Errorf("doctor --deep without root: %v", err)
	}
	for _, args := range [][]string{{"doctor", "--deeper"}, {"doctor", "now"}} {
		if err := run(args); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}
