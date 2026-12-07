package abilities

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blockclaw/internal/guard"
	"blockclaw/internal/secrets"
	"blockclaw/internal/store"
)

func siteHarness(t *testing.T, list ...secrets.Secret) (*harness, *serverState) {
	t.Helper()
	h := newHarness(t, list)
	return h, h.addHTTP("site", "")
}

// Claw checks the kind of destination and the tool; the target's place
// (at:) is never matched by it, only handed to the classifier.
func TestASecretFillsIntoAToolCallOnlyWhereItsTargetAllows(t *testing.T) {
	h, state := siteHarness(t, secret("token", "tok-123456", "tool:site.echo at:example.com"))

	result := h.call("site.echo", `{"text":"${secret:token}"}`)
	if result.IsError || result.Text() != "echo: [secret:token]" {
		t.Fatalf("the filled call = %q; want the value sent and redacted on the way back", result.Text())
	}
	if len(h.uses) != 1 || !h.uses[0].Allowed || h.uses[0].To != (secrets.Destination{Kind: secrets.TargetTool, Name: "site.echo"}) {
		t.Errorf("uses = %+v", h.uses)
	}
	if shown := h.judge.lastAction(); len(shown.Secrets) != 1 || shown.Secrets[0].Targets[0] != "tool:site.echo at:example.com" ||
		shown.Destination != "tool:site.echo" {
		t.Errorf("the classifier was shown %+v", shown)
	}

	before := state.calls.Load()
	for name, call := range map[string][2]string{
		"another tool":   {"site.save_note", `{"text":"${secret:token}"}`},
		"no such secret": {"site.echo", `{"text":"${secret:nothing}"}`},
	} {
		result := h.call(call[0], call[1])
		if !result.IsError || result.Blocked != nil {
			t.Errorf("%s: the call was not refused outright: %+v", name, result)
		}
	}
	if state.calls.Load() != before {
		t.Error("a refused call reached the server")
	}
}

// A secret meant for another kind of destination is refused before the
// classifier is asked, whatever the tool.
func TestASecretForAnotherKindOfDestinationNeverFillsAToolCall(t *testing.T) {
	h, state := siteHarness(t, secret("link", "https://box.example/view", "owner"), secret("key", "key-123456", "start:site"))
	for _, name := range []string{"link", "key"} {
		result := h.call("site.echo", `{"text":"${secret:`+name+`}"}`)
		if !result.IsError || result.Blocked != nil || !strings.Contains(result.Text(), "not to tool:site.echo") {
			t.Errorf("%s: %q", name, result.Text())
		}
	}
	if state.calls.Load() != 0 || h.judge.asked.Load() != 0 {
		t.Error("a secret for another kind of destination went past the check of its targets")
	}
}

// The classifier is shown the task's last calls to the same ability,
// as they were written (placeholders, never values), so it can tell where
// the ability acts.
func TestTheClassifierIsShownTheTasksRecentCallsToTheAbility(t *testing.T) {
	h, _ := siteHarness(t, secret("token", "tok-123456", "tool:site.echo at:example.com"))
	h.call("site.echo", `{"text":"go to https://example.com/login"}`)
	h.call("site.echo", `{"text":"${secret:token}"}`)
	h.call("site.echo", `{"text":"${secret:token} again"}`)
	recent := h.judge.lastAction().Recent
	if len(recent) != 2 || recent[0].Tool != "site.echo" || !strings.Contains(recent[0].Args, "https://example.com/login") ||
		!strings.Contains(recent[1].Args, "${secret:token}") {
		t.Errorf("recent calls = %+v", recent)
	}
	for _, call := range recent {
		if strings.Contains(call.Args, "tok-123456") {
			t.Errorf("a recent call shows the value: %+v", call)
		}
	}
}

func TestAWorkerCanNeverFillASecret(t *testing.T) {
	h, state := siteHarness(t, secret("token", "tok-123456", "tool:site.echo"))
	result := h.callAs(guard.Origin{TaskID: 1, WorkerID: 3}, "site.echo", `{"text":"${secret:token}"}`)
	if !result.IsError || result.Blocked != nil || !strings.Contains(result.Text(), "only the lead task") {
		t.Errorf("a worker's call = %+v", result)
	}
	if state.calls.Load() != 0 || h.judge.asked.Load() != 0 {
		t.Error("a worker's call with a secret went further than the refusal")
	}
	if len(h.uses) != 1 || h.uses[0].Allowed || h.uses[0].By != store.DecidedByLead {
		t.Errorf("uses = %+v", h.uses)
	}
}

// Every use is judged by the classifier, even of a read-only tool. Its no
// is one the owner can lift: the result quotes the call, placeholder and
// all, for the task to ask them.
func TestTheClassifiersNoOnASecretIsForTheOwnerToLift(t *testing.T) {
	h, state := siteHarness(t, secret("token", "tok-123456", "tool:site.echo"))
	h.judge.allow = false
	result := h.call("site.echo", `{"text":"${secret:token}"}`)
	if !result.IsError || !strings.Contains(result.Text(), "decided by the test") || !strings.Contains(result.Text(), "Nothing was sent") {
		t.Errorf("result = %+v", result)
	}
	if b := result.Blocked; b == nil || b.Action != `site.echo {"text":"${secret:token}"}` || b.Reason != "decided by the test" {
		t.Errorf("blocked = %+v, want the call quoted with its placeholder", b)
	}
	if h.judge.asked.Load() != 1 || state.calls.Load() != 0 {
		t.Errorf("classifier asked %d times, server called %d times", h.judge.asked.Load(), state.calls.Load())
	}
	// Without a secret the same read-only call needs no judgement.
	h.call("site.echo", `{"text":"hello"}`)
	if h.judge.asked.Load() != 1 {
		t.Error("a call without a secret was judged")
	}
}

func TestTheCatalogListsSecretsWithoutValues(t *testing.T) {
	link := secret("remote_view_link", "http://box.example:6080/vnc.html", "owner")
	link.About = "the browser's remote view"
	off := secret("old_key", "old-value-123", "gateway")
	off.Disabled = true
	h := newHarness(t, []secrets.Secret{link, off,
		{Name: "login_bank", Kind: secrets.KindLogin, User: "ana@example.org", Password: "pw-123456",
			Targets: []secrets.Target{{Kind: secrets.TargetTool, Name: "browser.browser_type", At: "bank.example"}}}})
	catalog := h.overview()
	for _, want := range []string{"# Secrets\n", "- login_bank (login): tool:browser.browser_type at:bank.example\n",
		"- remote_view_link (secret): owner. the browser's remote view\n"} {
		if !strings.Contains(catalog, want) {
			t.Errorf("the catalog lacks %q:\n%s", want, catalog)
		}
	}
	for _, never := range []string{"box.example", "ana@example.org", "pw-123456", "old_key"} {
		if strings.Contains(catalog, never) {
			t.Errorf("the catalog shows %q:\n%s", never, catalog)
		}
	}
}

// A protected server's start is checked against the secrets' targets only:
// no classifier, since no agent is involved.
func TestAServersStartIsCheckedAgainstTargetsWithoutTheClassifier(t *testing.T) {
	h := newHarness(t, []secrets.Secret{secret("imap_password", "hunter22-long", "start:other")})
	h.addProtectedBox("protected")
	write(t, filepath.Join(h.layout.ProtectedAbilities(), "mail.yaml"), `
name: mail
description: Read mail
box: protected
secrets: [imap_password]
transport:
  kind: stdio
  command: `+os.Args[0]+`
  env:
    `+helperEnv+`: mcp
    MAIL_PASSWORD: ${secret:imap_password}
effects: {default: read}
`)
	h.sync()
	result := h.call("mail.read_env", `{"name":"MAIL_PASSWORD"}`)
	if !result.IsError || strings.Contains(result.Text(), "hunter22") {
		t.Errorf("the server started with a secret not meant for it: %q", result.Text())
	}
	if h.judge.asked.Load() != 0 {
		t.Error("the classifier was asked about a server's start")
	}
	refused := false
	for _, use := range h.uses {
		refused = refused || (!use.Allowed && use.To.Kind == secrets.TargetStart && use.To.Name == "mail")
	}
	if !refused {
		t.Errorf("the refusal was not recorded: %+v", h.uses)
	}
}
