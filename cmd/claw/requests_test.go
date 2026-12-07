package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blockclaw/internal/paths"
	"blockclaw/internal/receipt"
	"blockclaw/internal/secrets"
	"blockclaw/internal/setup"
)

// fakeTerminal answers setup's questions in order, and records them.
type fakeTerminal struct {
	answers []string
	asked   []string
}

func (f *fakeTerminal) answer(prompt string) (string, error) {
	f.asked = append(f.asked, prompt)
	if len(f.answers) == 0 {
		return "", nil
	}
	answer := f.answers[0]
	f.answers = f.answers[1:]
	return answer, nil
}

func (f *fakeTerminal) Line(prompt string) (string, error)   { return f.answer(prompt) }
func (f *fakeTerminal) Hidden(prompt string) (string, error) { return f.answer(prompt) }

// fakeSealer stands in for systemd-creds: what it is asked to encrypt is
// written as it is, so a test can read back what was sealed.
func fakeSealer(t *testing.T) *secrets.Sealer {
	dir := t.TempDir()
	return &secrets.Sealer{Dir: dir, TPMDevice: filepath.Join(dir, "no-tpm"),
		Run: func(_ context.Context, stdin []byte, _ string, args ...string) ([]byte, error) {
			if len(args) > 0 && args[0] == "encrypt" {
				return nil, os.WriteFile(args[len(args)-1], stdin, 0o600)
			}
			return nil, nil
		}}
}

func sealedSecret(t *testing.T, sealer *secrets.Sealer, name string) (secrets.Secret, bool) {
	t.Helper()
	data, err := os.ReadFile(sealer.Path(name))
	if err != nil {
		return secrets.Secret{}, false
	}
	secret, ok := secrets.Decode(name, data)
	return secret, ok
}

func TestSetupSealsEachRequestWithItsTargetsAndKeepsASkippedOne(t *testing.T) {
	dir, sealer := t.TempDir(), fakeSealer(t)
	file := func(request secrets.Request) {
		t.Helper()
		if err := secrets.FileRequest(dir, request, false); err != nil {
			t.Fatal(err)
		}
	}
	file(secrets.Request{Name: "admin_token", Kind: secrets.KindSecret, Description: "The admin bot's token",
		Targets: []secrets.Target{{Kind: secrets.TargetStart, Name: "admin"}}})
	file(secrets.Request{Name: "login_portal", Kind: secrets.KindLogin, User: "office", Description: "To sign in to the permit portal",
		Targets: []secrets.Target{{Kind: secrets.TargetTool, Name: "web.browser_type", At: "portal.example.com"}}})
	file(secrets.Request{Name: "portal_link", Kind: secrets.KindSecret, Targets: []secrets.Target{{Kind: secrets.TargetOwner}}})

	// The token typed; the login's user kept with Enter and its password
	// typed; the link skipped.
	terminal := &fakeTerminal{answers: []string{"tok-3141592653", "", "pw-2718281828", ""}}
	var out bytes.Buffer
	sealed, err := setupSecrets(context.Background(), dir, sealer, func(p secrets.Pending) string { return "the example block" }, terminal, &out)
	if err != nil || sealed != 2 {
		t.Fatalf("setup = %d, %v\n%s", sealed, err, out.String())
	}

	token, ok := sealedSecret(t, sealer, "admin_token")
	if !ok || token.Value != "tok-3141592653" || token.TargetList() != "start:admin" || token.About != "The admin bot's token" {
		t.Errorf("admin_token was sealed as %+v", token)
	}
	login, ok := sealedSecret(t, sealer, "login_portal")
	if !ok || login.Kind != secrets.KindLogin || login.User != "office" || login.Password != "pw-2718281828" ||
		login.TargetList() != "tool:web.browser_type at:portal.example.com" {
		t.Errorf("login_portal was sealed as %+v", login)
	}
	if _, ok := sealedSecret(t, sealer, "portal_link"); ok {
		t.Error("a skipped request was sealed")
	}
	pending, _ := secrets.Requests(dir)
	if len(pending) != 1 || pending[0].Name != "portal_link" {
		t.Errorf("after setup the requests are %+v; want only the skipped one", pending)
	}

	text := out.String()
	for _, want := range []string{"the example block asks for admin_token", "It goes to: start:admin", "The admin bot's token",
		"It goes to: tool:web.browser_type at:portal.example.com", "Skipped portal_link", "2 set · 1 skipped"} {
		if !strings.Contains(text, want) {
			t.Errorf("setup did not say %q:\n%s", want, text)
		}
	}
	if !strings.Contains(strings.Join(terminal.asked, "\n"), "[office] (Enter keeps it)") {
		t.Errorf("the login's user was not offered: %q", terminal.asked)
	}
	for _, value := range []string{"tok-3141592653", "pw-2718281828"} {
		if strings.Contains(text, value) || strings.Contains(strings.Join(terminal.asked, "\n"), value) {
			t.Errorf("setup printed the value %s", value)
		}
	}

	out.Reset()
	if sealed, err := setupSecrets(context.Background(), t.TempDir(), sealer, nil, &fakeTerminal{}, &out); sealed != 0 || err != nil ||
		!strings.Contains(out.String(), "No secrets are waiting") {
		t.Errorf("setup without requests = %d, %v: %s", sealed, err, out.String())
	}
}

// Who asked comes from the account that owns the request's file: root is
// the block whose receipt lists the secret, or simply root. Only receipts
// root's alone count, as blocks/uninstall trusts them. (The tests run as
// their own account, which stands in for root here.)
func TestWhoAskedComesFromTheFilesOwner(t *testing.T) {
	layout := paths.Under(t.TempDir())
	os.MkdirAll(layout.BlockReceipts(), 0o700)
	file := filepath.Join(layout.BlockReceipts(), "mail.installed")
	os.WriteFile(file, []byte("# blocks/install mail\nability\t"+layout.Etc+"/abilities/mail.yaml\tabc\nsecret\timap_password\n"), 0o600)
	me := receipt.System()
	me.Root = os.Getuid()
	if got := blockOfSecret(layout, "imap_password", me); got != "mail" {
		t.Errorf("the block of imap_password = %q, want mail", got)
	}
	if got := blockOfSecret(layout, "portal_token", me); got != "" {
		t.Errorf("the block of a secret no receipt lists = %q", got)
	}
	os.Chmod(file, 0o666)
	if got := blockOfSecret(layout, "imap_password", me); got != "" {
		t.Errorf("a receipt others may write was trusted: %q", got)
	}
	os.Chmod(file, 0o600)
	moved := layout.BlockReceipts() + "-real"
	os.Rename(layout.BlockReceipts(), moved)
	os.Symlink(moved, layout.BlockReceipts())
	if got := blockOfSecret(layout, "imap_password", me); got != "" {
		t.Errorf("receipts through a link were trusted: %q", got)
	}

	who := asker(layout)
	for _, tt := range []struct {
		request secrets.Pending
		want    string
	}{
		{secrets.Pending{Request: secrets.Request{Name: "portal_token"}, Owner: 0}, "root"},
		{secrets.Pending{Request: secrets.Request{Name: "imap_password"}, Owner: 4242}, "the account with user id 4242"},
	} {
		if got := who(tt.request); got != tt.want {
			t.Errorf("who asked for %s (owner %d) = %q, want %q", tt.request.Name, tt.request.Owner, got, tt.want)
		}
	}
}

func TestRequestAndSetupNeedRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs as root")
	}
	layout := paths.Under(t.TempDir())
	for _, args := range [][]string{{"request", "portal_token", "--target", "owner"}, {"setup"}} {
		if err := secretCommand(context.Background(), layout, args); err == nil || !strings.Contains(err.Error(), "sudo") {
			t.Errorf("claw secret %s without root = %v, want a refusal that says sudo", strings.Join(args, " "), err)
		}
	}
	if entries, _ := os.ReadDir(layout.SecretRequests()); len(entries) != 0 {
		t.Errorf("a refused request filed something: %v", entries)
	}
}

func TestARequestIsReadFromItsFlagsOrABlocksFile(t *testing.T) {
	requests, err := parseRequest([]string{"login_portal", "--login", "--user", "office", "--target", "tool:web.browser_type at:portal.example.com", "--about", "the portal"})
	if err != nil || len(requests) != 1 || requests[0].Kind != secrets.KindLogin || requests[0].User != "office" || requests[0].Description != "the portal" {
		t.Errorf("parseRequest = %+v, %v", requests, err)
	}
	file := filepath.Join(t.TempDir(), "secrets.yaml")
	os.WriteFile(file, []byte("- name: admin_token\n  target: start:admin\n- name: imap_user\n  target: start:mail\n"), 0o644)
	if requests, err := parseRequest([]string{"--from", file}); err != nil || len(requests) != 2 || requests[1].Name != "imap_user" {
		t.Errorf("parseRequest --from = %+v, %v", requests, err)
	}
	for _, bad := range [][]string{
		{"portal_token"},
		{"portal_token", "--target", "somewhere"},
		{"portal_token", "--target", "owner", "--user", "office"},
		{"--from", file, "--target", "owner"},
	} {
		if _, err := parseRequest(bad); err == nil {
			t.Errorf("parseRequest(%q) was accepted", bad)
		}
	}
}

// A secret set with `claw secret set` no longer waits in setup.
func TestSettingASecretRemovesItsRequest(t *testing.T) {
	layout := paths.Under(t.TempDir())
	os.MkdirAll(layout.SecretRequests(), 0o700)
	secrets.FileRequest(layout.SecretRequests(), secrets.Request{Name: "imap_password", Kind: secrets.KindSecret,
		Targets: []secrets.Target{{Kind: secrets.TargetStart, Name: "mail"}}}, false)
	var out bytes.Buffer
	forgetRequest(layout, "imap_password", &out)
	if pending, _ := secrets.Requests(layout.SecretRequests()); len(pending) != 0 || !strings.Contains(out.String(), "request was removed") {
		t.Errorf("after setting it, the requests are %+v: %s", pending, out.String())
	}
	out.Reset()
	forgetRequest(layout, "imap_user", &out)
	if out.Len() != 0 {
		t.Errorf("a secret without a request: %q", out.String())
	}
}

// doctor and bootstrap put the problems first, each with what it says to
// do, and end with one line counting every check, the running kernel's too.
func TestTheTotalsCountEveryCheckAndListTheProblems(t *testing.T) {
	report := setup.Report{
		{Status: setup.OK, Name: "AppArmor", Detail: "the claw profile is loaded"},
		{Status: setup.Warn, Name: "secrets", Detail: "sealed with the host key"},
		{Status: setup.Fail, Name: "config", Detail: "owner_ids is empty; run: sudoedit /etc/claw/config.yaml"},
		{Status: setup.Skip, Name: "services", Detail: "needs root"},
	}
	health := "ok    chat channel telegram is running\ninfo  the web box is being built\nFAIL  secrets not loaded: litellm_key\nok    jobs: 3 scheduled"
	problems, totals := summarize(report, health)
	if totals != "3 OK · 1 warning · 2 FAIL · 1 skipped · 1 for information" {
		t.Errorf("totals = %q", totals)
	}
	want := []string{"warn  secrets: sealed with the host key", "FAIL  config: owner_ids is empty; run: sudoedit /etc/claw/config.yaml",
		"FAIL  secrets not loaded: litellm_key"}
	if strings.Join(problems, "\n") != strings.Join(want, "\n") {
		t.Errorf("problems = %q, want %q", problems, want)
	}
	if _, totals := summarize(setup.Report{{Status: setup.OK, Name: "a"}}, ""); totals != "1 OK · 0 warnings · 0 FAIL" {
		t.Errorf("totals of a clean report = %q", totals)
	}
}

// `claw secret list` ends with a count.
func TestTheSecretListEndsWithACount(t *testing.T) {
	for _, tt := range []struct {
		total, off, unreadable int
		want                   string
	}{
		{1, 0, 0, "1 secret"},
		{3, 1, 0, "3 secrets · 1 switched off"},
		{4, 0, 2, "4 secrets · 2 cannot be read"},
	} {
		if got := secretCount(tt.total, tt.off, tt.unreadable); got != tt.want {
			t.Errorf("secretCount(%d, %d, %d) = %q, want %q", tt.total, tt.off, tt.unreadable, got, tt.want)
		}
	}
}
