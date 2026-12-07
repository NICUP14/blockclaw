package abilities

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blockclaw/internal/paths"
	"blockclaw/internal/secrets"
	"blockclaw/internal/store"
)

// protectedMail is a protected ability whose server, the test binary, gets a
// secret in its environment at its start.
func protectedMail(box string) string {
	return `
name: mail
description: Read mail
box: ` + box + `
secrets: [imap_password]
transport:
  kind: stdio
  command: imap-server
  env:
    MAIL_PASSWORD: ${secret:imap_password}
    MAIL_FOLDER: INBOX
effects: {default: read}
`
}

// noSecretInFiles fails when a value is in any file under the layout:
// the kernel's state, root's folders, the workspace.
func noSecretInFiles(t *testing.T, layout paths.Layout, value string) {
	t.Helper()
	for _, root := range []string{layout.Etc, layout.State, layout.Home} {
		filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return nil
			}
			if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), value) {
				t.Errorf("the secret is written in %s", path)
			}
			return nil
		})
	}
}

func TestASecretReachesAServerOnlyAtItsStartInABoxThatAllowsSecrets(t *testing.T) {
	h := newHarness(t, []secrets.Secret{secret("imap_password", "hunter22-long", "start:mail"), secret("other_secret", "do-not-leak-me", "gateway")})
	h.addProtectedBox("protected")
	write(t, filepath.Join(h.layout.ProtectedAbilities(), "mail.yaml"), protectedMail("protected"))
	h.sync()

	// The server received the value, and the model never sees it.
	if result := h.call("mail.read_env", `{"name":"MAIL_PASSWORD"}`); result.IsError || result.Text() != "MAIL_PASSWORD=[secret:imap_password]" {
		t.Fatalf("result = %q, want the value, redacted", result.Text())
	}
	if folder := h.call("mail.read_env", `{"name":"MAIL_FOLDER"}`).Text(); folder != "MAIL_FOLDER=INBOX" {
		t.Errorf("a plain setting = %q", folder)
	}
	// It runs in its box, with the box's state as its home.
	if home := h.call("mail.read_env", `{"name":"HOME"}`).Text(); home != "HOME="+h.layout.BoxState("protected") {
		t.Errorf("home = %q", home)
	}
	if !strings.HasPrefix(h.instances.entries()[len(h.instances.entries())-1], "command protected: sh -c ") {
		t.Errorf("the server was not started through the start script: %v", h.instances.entries())
	}
	// The value went through the process's input: never on a command
	// line, never in the environment Incus is told to set, never a file.
	request := h.instances.lastRequest()
	if strings.Contains(fmt.Sprint(request.Argv, request.Env), "hunter22") {
		t.Errorf("the secret is in what Incus is asked to run: %v %v", request.Argv, request.Env)
	}
	if request.Env["MAIL_FOLDER"] != "INBOX" {
		t.Errorf("a plain setting did not go as an environment variable: %v", request.Env)
	}
	noSecretInFiles(t, h.layout, "hunter22-long")
	// It did not inherit the kernel's environment.
	t.Setenv("KERNEL_ONLY", "private")
	if leaked := h.call("mail.read_env", `{"name":"KERNEL_ONLY"}`).Text(); leaked != "KERNEL_ONLY=" {
		t.Errorf("the server sees the kernel's environment: %q", leaked)
	}
	// The fill was the start's, audited, with no classifier asked.
	filled := false
	for _, use := range h.uses {
		filled = filled || (use.Allowed && use.To.Kind == secrets.TargetStart && use.To.Name == "mail")
	}
	if !filled || h.judge.asked.Load() != 0 {
		t.Errorf("fills = %+v, classifier asked %d times", h.uses, h.judge.asked.Load())
	}
}

func TestAProtectedServerRunsOnlyInRootsBoxesThatAllowSecrets(t *testing.T) {
	h := newHarness(t, []secrets.Secret{secret("imap_password", "hunter22-long", "start:mail")})
	// default is root's but does not allow secrets; sneaky asks for it
	// from the runtime folder, which the agent's installs write.
	write(t, filepath.Join(h.layout.StateBoxes(), "sneaky", BoxFile), "type: container\nimage: images:debian/13\nsecrets: allowed\n")
	for _, box := range []string{"default", "sneaky", "missing"} {
		t.Run(box, func(t *testing.T) {
			write(t, filepath.Join(h.layout.ProtectedAbilities(), "mail.yaml"), protectedMail(box))
			h.sync()
			if _, loaded := h.service.manifest("mail"); loaded {
				t.Fatalf("a protected server was loaded into %s", box)
			}
			if !strings.Contains(fmt.Sprint(h.service.snapshot.Problems), "not one of root's boxes that allow secrets") {
				t.Errorf("problems = %v", h.service.snapshot.Problems)
			}
		})
	}
	if spec := h.service.snapshot.Boxes["sneaky"].Spec; spec.AllowsSecrets() {
		t.Error("a runtime box.yaml allowed secrets")
	}
	noSecretInFiles(t, h.layout, "hunter22-long")
}

func TestOnlyAProtectedManifestNamesSecretsAndItsServerRunsInABox(t *testing.T) {
	boxes := "name: x\ndescription: X\nsecrets: [token]\ntransport: {kind: stdio, command: x, env: {T: '${secret:token}'}}\n"
	if _, err := ParseManifest([]byte(boxes), ZoneBox, "protected"); err == nil || !strings.Contains(err.Error(), "only a protected ability") {
		t.Errorf("a box manifest in a box that allows secrets named one: %v", err)
	}
	hostServer := "name: x\ndescription: X\ntransport: {kind: stdio, command: /usr/bin/x}\n"
	if _, err := ParseManifest([]byte(hostServer), ZoneProtected, ""); err == nil || !strings.Contains(err.Error(), "runs in a box") {
		t.Errorf("a protected stdio server without a box: %v", err)
	}
	remote := "name: x\ndescription: X\nbox: protected\ntransport: {kind: http, url: \"https://example.net/mcp\"}\n"
	if _, err := ParseManifest([]byte(remote), ZoneProtected, ""); err == nil || !strings.Contains(err.Error(), "served by its instance") {
		t.Errorf("a remote server named a box: %v", err)
	}
	moved := "name: x\ndescription: X\nbox: protected\ntransport: {kind: stdio, command: x}\n"
	if _, err := ParseManifest([]byte(moved), ZoneBox, "default"); err == nil || !strings.Contains(err.Error(), "the folder it is in") {
		t.Errorf("a box manifest named another box: %v", err)
	}
}

func TestNoCodeOfTheAgentsRunsInABoxThatAllowsSecrets(t *testing.T) {
	h := newHarness(t, nil)
	h.addProtectedBox("protected")
	// What only root may put there, and what the runtime folder may not.
	write(t, filepath.Join(h.layout.EtcBoxes(), "protected", "tools.yaml"), "name: tools\ndescription: Tools\ntransport: {kind: cli, commands: [python3]}\n")
	write(t, filepath.Join(h.layout.StateBoxes(), "protected", "notes.yaml"), "name: notes\ndescription: Notes\ntransport: {kind: stdio, command: notes-mcp}\n")
	write(t, filepath.Join(h.layout.StateBoxes(), "protected", RecipeSteps, "notes.sh"), "pip install notes-mcp\n")
	write(t, filepath.Join(h.layout.EtcBoxes(), "protected", RecipeSteps, "mail.sh"), "npm ci --prefix /opt/mail\n")
	h.sync()

	box := h.service.snapshot.Boxes["protected"]
	if len(box.Manifests) != 0 || len(box.Steps) != 1 || filepath.Base(box.Steps[0]) != "mail.sh" {
		t.Errorf("manifests %v, steps %v; want only root's step", box.Manifests, box.Steps)
	}
	problems := fmt.Sprint(h.service.snapshot.Problems)
	for _, want := range []string{"nothing installed at runtime is used in it; ignored: notes.yaml, notes.sh", "runs no command-line programs"} {
		if !strings.Contains(problems, want) {
			t.Errorf("problems = %s, want %q", problems, want)
		}
	}
	built := strings.Join(h.instances.scripts, "\n")
	if !strings.Contains(built, "npm ci --prefix /opt/mail") || strings.Contains(built, "notes-mcp") {
		t.Errorf("the build ran %s", built)
	}

	if result, err := h.service.Shell(context.Background(), "protected", "env", "", 1); err != nil || !result.IsError || !strings.Contains(result.Text(), "hold secrets") {
		t.Errorf("shell in protected = %q, %v", result.Text(), err)
	}
	h.config.ShellBox = "protected"
	if result, _ := h.service.Shell(context.Background(), "", "env", "", 1); !result.IsError {
		t.Errorf("shell in the configured box = %q", result.Text())
	}
	h.config.ShellBox = "default"

	for _, by := range []string{store.InstalledByAgent, store.InstalledByOwner} {
		_, err := h.service.Install(context.Background(), InstallRequest{
			Kind: store.CapMCP, Source: "npm:notes-mcp", Box: "protected", By: by,
		})
		if err == nil || !strings.Contains(err.Error(), "nothing is installed into it at runtime") {
			t.Errorf("install by %s into protected: %v", by, err)
		}
	}
	for _, entry := range h.instances.entries() {
		if strings.HasPrefix(entry, "exec protected:") {
			t.Errorf("something ran in protected: %s", entry)
		}
	}
}

func TestASecretWithALineBreakIsNotPassedToAServer(t *testing.T) {
	h := newHarness(t, []secrets.Secret{secret("imap_password", "first-line\nMAIL_FOLDER=Spam", "start:mail")})
	h.addProtectedBox("protected")
	write(t, filepath.Join(h.layout.ProtectedAbilities(), "mail.yaml"), protectedMail("protected"))
	h.sync()
	manifest, ok := h.service.manifest("mail")
	if !ok {
		t.Fatal("the manifest was not loaded")
	}
	err := h.service.probe(context.Background(), manifest)
	if err == nil || !strings.Contains(err.Error(), "line break") || strings.Contains(err.Error(), "first-line") {
		t.Errorf("start = %v, want it refused without the value", err)
	}
	if len(h.instances.requests) != 0 {
		t.Errorf("a server was started: %v", h.instances.requests)
	}
}

// What a block put in /etc/claw is the owner's to remove, on the host
// (sudo claw uninstall): the agent's abilities.remove refuses its
// protected ability, its box's ability and its skill, and deletes nothing.
func TestTheAgentCannotRemoveWhatABlockInstalled(t *testing.T) {
	h := newHarness(t, nil)
	h.addProtectedBox("protected")
	write(t, filepath.Join(h.layout.ProtectedAbilities(), "mail.yaml"), protectedMail("protected"))
	write(t, filepath.Join(h.layout.EtcBoxes(), "atlas", BoxFile), "type: container\nimage: images:debian/13\n")
	write(t, filepath.Join(h.layout.EtcBoxes(), "atlas", "atlas.yaml"), "name: atlas\ndescription: Maps\ntransport: {kind: stdio, command: atlas}\neffects: {default: read}\n")
	write(t, filepath.Join(h.layout.EtcSkills(), "atlas-guide", SkillFile), skillMD("atlas-guide", "The atlas block's guide"))
	h.sync()

	// Each refusal says how the owner removes it: the block's uninstall,
	// or, for what no block installed, the file itself.
	for name, want := range map[string]struct{ file, uninstall, otherwise string }{
		"mail": {filepath.Join(h.layout.ProtectedAbilities(), "mail.yaml"), "sudo claw uninstall mail if the block mail installed it",
			"otherwise deletes " + filepath.Join(h.layout.ProtectedAbilities(), "mail.yaml")},
		"atlas": {filepath.Join(h.layout.EtcBoxes(), "atlas", "atlas.yaml"), "sudo claw uninstall atlas if the block atlas installed it",
			"otherwise deletes " + filepath.Join(h.layout.EtcBoxes(), "atlas", "atlas.yaml")},
		"atlas-guide": {filepath.Join(h.layout.EtcSkills(), "atlas-guide", SkillFile), "sudo claw uninstall <block> for the block that installed it",
			"otherwise deletes its folder: sudo rm -r " + filepath.Join(h.layout.EtcSkills(), "atlas-guide")},
	} {
		file := want.file
		result := h.call("abilities.remove", `{"name":"`+name+`"}`)
		if !result.IsError || !strings.Contains(result.Text(), "cannot be removed from here") {
			t.Errorf("abilities.remove %s = %q, want a refusal", name, result.Text())
		}
		if !strings.Contains(result.Text(), want.uninstall) || !strings.Contains(result.Text(), want.otherwise) {
			t.Errorf("abilities.remove %s = %q, want it to name %q and %q", name, result.Text(), want.uninstall, want.otherwise)
		}
		if _, err := os.Stat(file); err != nil {
			t.Errorf("abilities.remove %s deleted %s", name, file)
		}
	}
}
