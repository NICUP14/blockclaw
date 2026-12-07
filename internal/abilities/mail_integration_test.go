package abilities

import (
	"blockclaw/internal/secrets"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blockclaw/internal/guard"
	"blockclaw/internal/store"
)

// mailServerEnv points at an installed imap-mcp-server executable, to test
// the shipped mail manifest against the real server. The server is run on
// this machine in the protected box's place, through the same start
// script that hands it its secrets in the instance; the lockfile is the
// one the block's step installs from, in its src/:
//
//	mkdir -p /tmp/mail && cp blocks/mail/src/package.json blocks/mail/src/package-lock.json /tmp/mail/
//	npm ci --prefix /tmp/mail --ignore-scripts --omit=dev
//	CLAW_TEST_MAIL_MCP=/tmp/mail/node_modules/.bin/imap-mcp-server go test ./internal/abilities -run TestShippedMailManifest -v
const mailServerEnv = "CLAW_TEST_MAIL_MCP"

func TestShippedMailManifestAgainstTheRealServer(t *testing.T) {
	server := os.Getenv(mailServerEnv)
	if server == "" {
		t.Skipf("set %s to an installed imap-mcp-server to run this test", mailServerEnv)
	}
	shipped, err := os.ReadFile(filepath.Join("..", "..", "blocks", "mail", "ability.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	const installed = "/opt/imap-mcp/node_modules/.bin/imap-mcp-server"
	if !strings.Contains(string(shipped), installed) {
		t.Fatalf("the shipped manifest no longer starts %s", installed)
	}

	h := newHarness(t, []secrets.Secret{secret("imap_user", "owner@example.org", "start:mail"), secret("imap_password", "not-a-real-password", "start:mail")})
	h.addProtectedBox("protected")
	h.instances.realCommands = true
	// The server's own configuration, in its home, the box's state,
	// as blocks/mail/docs/setup.md tells the owner
	// to write it: the account, without credentials.
	state := h.layout.BoxState("protected")
	write(t, filepath.Join(state, ".imap-mcp", "accounts.json"),
		`[{"id": "mail", "name": "mail", "host": "imap.example.org", "port": 993, "tls": true, "user": "", "password": ""}]`)
	// Everything in the manifest is used exactly as shipped, except where
	// the server is installed.
	write(t, filepath.Join(h.layout.ProtectedAbilities(), "mail.yaml"), strings.Replace(string(shipped), installed, server, 1))
	h.sync()

	listing := h.overview()
	if !strings.Contains(listing, "mail.imap_save_draft") || !strings.Contains(listing, "mail.imap_search_emails") {
		t.Fatalf("the server did not list the allowed tools:\n%s", listing)
	}
	// With the allowlist, tools that send, delete or edit accounts do not
	// exist for the agent at all.
	for _, forbidden := range []string{"imap_send_email", "imap_reply_to_email", "imap_forward_email", "imap_delete_email",
		"imap_bulk_delete", "imap_move_email", "imap_add_account", "imap_update_account", "imap_remove_account"} {
		// Looked for as a tool line: another tool's description may
		// mention the name.
		if strings.Contains(listing, "mail."+forbidden+" ") {
			t.Errorf("the forbidden tool %s is offered", forbidden)
		}
		if result := h.call("mail."+forbidden, `{}`); !result.IsError || !strings.Contains(result.Text(), "has no tool named") {
			t.Errorf("calling mail.%s = %q, want it not to exist", forbidden, result.Text())
		}
	}

	// Effects as shipped: reading is read, saving a draft is local.
	for tool, want := range map[string]guard.Effect{"imap_search_emails": guard.Read, "imap_get_email": guard.Read, "imap_save_draft": guard.Local} {
		hit, found, err := h.service.index.Tool("mail", tool)
		if err != nil || !found || hit.Effect != want {
			t.Errorf("mail.%s: effect %q (found %v, %v), want %q", tool, hit.Effect, found, err, want)
		}
	}

	// A harmless real call goes through, and is audited as a read. The one
	// account is the one in the server's own file.
	listed := h.call("mail.imap_list_accounts", `{}`)
	if listed.IsError || !strings.Contains(listed.Text(), "imap.example.org") || !strings.Contains(listed.Text(), `"mail"`) {
		t.Errorf("mail.imap_list_accounts = %q", listed.Text())
	}
	if strings.Contains(listed.Text(), "not-a-real-password") {
		t.Error("the password appeared in a tool result")
	}
	// A login attempt finds the credentials in the server's environment,
	// from the secrets. It fails all the same: the host does not exist.
	tested := h.call("mail.imap_test_account", `{"accountId":"mail"}`)
	if strings.Contains(tested.Text(), "environment-managed") || strings.Contains(tested.Text(), "not-a-real-password") {
		t.Errorf("mail.imap_test_account = %q", tested.Text())
	}
	t.Logf("login attempt: %s", tested.Text())
	calls, _ := h.audit.Calls(store.CallFilter{Tool: "mail.imap_list_accounts"})
	if len(calls) != 1 || calls[0].Effect != "read" || calls[0].Verdict != store.VerdictAllow {
		t.Errorf("audit = %+v", calls)
	}

	// The password reached the server through its input, never its
	// command line or the environment Incus is given.
	if request := h.instances.lastRequest(); strings.Contains(fmt.Sprint(request), "not-a-real-password") {
		t.Errorf("the password is in what Incus is asked to run: %v", request)
	}
	// What the server keeps is in its home, the box's state.
	if _, err := os.Stat(filepath.Join(state, ".imap-mcp")); err != nil {
		t.Errorf("the server did not use its home %s: %v", state, err)
	}
	noSecretInFiles(t, h.layout, "not-a-real-password")
	t.Logf("tools offered:\n%s", listing)
}
