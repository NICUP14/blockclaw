package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadReadsOnlyOurCredentials(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	write("claw.anthropic_api_key", "sk-ant-secret\n")
	write("claw.imap_password", "p@ss word\r\n")
	write("other.service_token", "not ours")
	write("claw.Bad-Name", "ignored")

	store, err := Load(dir, Uses{"imap_password": {{Kind: TargetStart, Name: "mail"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(store.Names(), ","); got != "anthropic_api_key,imap_password" {
		t.Errorf("Names() = %s", got)
	}
	if value, err := store.Value(context.Background(), "imap_password", Destination{Kind: TargetStart, Name: "mail"}); err != nil || value != "p@ss word" {
		t.Errorf("imap_password = %q, %v; the trailing newline must be dropped and inner spaces kept", value, err)
	}
	if got := store.Missing([]string{"anthropic_api_key", "telegram_bot_token"}); len(got) != 1 || got[0] != "telegram_bot_token" {
		t.Errorf("Missing() = %v", got)
	}
}

func TestLoadWithoutSystemdGivesAnEmptyStore(t *testing.T) {
	for _, dir := range []string{"", filepath.Join(t.TempDir(), "absent")} {
		store, err := Load(dir, nil)
		if err != nil || len(store.Names()) != 0 {
			t.Errorf("Load(%q) = %v, %v; want an empty store", dir, store.Names(), err)
		}
	}
}

// A secret is filled in only where one of its targets allows, and the
// refusal says how the owner changes that.
func TestASecretFillsOnlyWhereItsTargetAllows(t *testing.T) {
	ctx := context.Background()
	mail := Destination{Kind: TargetStart, Name: "mail"}
	store := NewStore(
		Secret{Name: "imap_password", Kind: KindSecret, Value: "hunter22", Targets: []Target{{Kind: TargetStart, Name: "mail"}}},
		Secret{Name: "other", Kind: KindSecret, Value: "x-value", Targets: []Target{{Kind: TargetGateway}}},
	)
	var uses []Use
	store.SetRecorder(func(_ context.Context, use Use) { uses = append(uses, use) })

	got, err := store.Expand(ctx, "pass=${secret:imap_password}", mail)
	if err != nil || got != "pass=hunter22" {
		t.Errorf("Expand = %q, %v", got, err)
	}
	if got, err := store.Expand(ctx, "plain text", mail); err != nil || got != "plain text" {
		t.Errorf("Expand of text without placeholders = %q, %v", got, err)
	}
	if _, err := store.Expand(ctx, "${secret:other}", mail); err == nil || !strings.Contains(err.Error(), "sudo claw secret target other") {
		t.Errorf("a secret for the gateway went to an ability's start: err = %v", err)
	}
	if _, err := store.Value(ctx, "imap_password", Destination{Kind: TargetStart, Name: "notes"}); err == nil {
		t.Error("a secret for one ability went to another")
	}
	if _, err := store.Expand(ctx, "${secret:missing}", mail); err == nil || !strings.Contains(err.Error(), "claw secret set missing --target start:mail") {
		t.Errorf("unset secret: err = %v, want the command that fixes it", err)
	}
	if len(uses) != 4 || !uses[0].Allowed || uses[1].Allowed || uses[0].To != mail {
		t.Errorf("every fill and refusal must be recorded: %+v", uses)
	}
	for _, use := range uses {
		if strings.Contains(fmt.Sprint(use), "hunter22") {
			t.Errorf("a recorded use holds the value: %+v", use)
		}
	}

	if !HasPlaceholder("Bearer ${secret:token}") || HasPlaceholder("Bearer $TOKEN") {
		t.Error("HasPlaceholder gives the wrong answer")
	}
	if got := strings.Join(Placeholders("${secret:a} and ${secret:b.user}"), ","); got != "a,b" {
		t.Errorf("Placeholders = %s", got)
	}
}

// Claw checks a target's kind and name; the place after at: is the
// owner's text, kept as written and never matched by Claw.
func TestTargetsMatchTheirKindAndNameButNeverTheirPlace(t *testing.T) {
	tool := func(name string) Destination { return Destination{Kind: TargetTool, Name: name} }
	for text, cases := range map[string]map[Destination]bool{
		"gateway":        {{Kind: TargetGateway}: true, {Kind: TargetOwner}: false},
		"owner":          {{Kind: TargetOwner}: true, tool("notes.add"): false},
		"channel:chat":   {{Kind: TargetChannel, Name: "chat"}: true, {Kind: TargetChannel, Name: "other"}: false},
		"start:notes":    {{Kind: TargetStart, Name: "notes"}: true, tool("notes.add"): false},
		"tool:notes.add": {tool("notes.add"): true, tool("notes.remove"): false, {Kind: TargetOwner}: false},
		"tool:browser.* at:bank.example": {
			tool("browser.browser_type"): true,
			tool("other.type"):           false,
			{Kind: TargetOwner}:          false,
		},
		"tool:notes.add at:the shared notebook, page 2": {tool("notes.add"): true},
	} {
		target, err := ParseTarget(text)
		if err != nil {
			t.Fatalf("ParseTarget(%q): %v", text, err)
		}
		if target.String() != text {
			t.Errorf("ParseTarget(%q).String() = %q", text, target.String())
		}
		for destination, want := range cases {
			if got := target.Allows(destination); got != want {
				t.Errorf("%s allows %s = %v, want %v", text, destination, got, want)
			}
		}
	}
	// Any short line is a place: Claw does not read it.
	for _, place := range []string{"https://bank.example/*", "*.example", "bank"} {
		if target, err := ParseTarget("tool:a.b at:" + place); err != nil || target.At != place {
			t.Errorf("ParseTarget(at:%s) = %+v, %v", place, target, err)
		}
	}
	for _, bad := range []string{"", "gateway:x", "channel:", "start:Bad Name", "tool:", "tool:noperiod", "tool:a.b near:x",
		"tool:a.b at:", "tool:a.b at:" + strings.Repeat("x", 201), "tool:a.b at:one\ntwo", "somewhere"} {
		if _, err := ParseTarget(bad); err == nil {
			t.Errorf("ParseTarget(%q) was accepted", bad)
		}
	}
}

// A login's parts fill where its placeholders are, and both its user
// name and password are redacted from anything that comes back.
func TestALoginsPartsFillAndBothAreRedacted(t *testing.T) {
	login := Secret{Name: "login_bank", Kind: KindLogin, User: "ana@example.org", Password: "correct-horse",
		Targets: []Target{{Kind: TargetTool, Name: "browser.browser_type", At: "bank.example"}}}
	store := NewStore(login)
	at := Destination{Kind: TargetTool, Name: "browser.browser_type"}

	filled, err := store.FillJSON(json.RawMessage(`{"fields":[{"value":"${secret:login_bank.user}"},{"value":"${secret:login_bank.password}"}],"n":1}`), at)
	if err != nil || string(filled) != `{"fields":[{"value":"ana@example.org"},{"value":"correct-horse"}],"n":1}` {
		t.Errorf("FillJSON = %s, %v", filled, err)
	}
	if _, err := store.FillJSON(json.RawMessage(`{"text":"${secret:login_bank}"}`), at); err == nil || !strings.Contains(err.Error(), "is a login") {
		t.Errorf("a login filled without naming its part: %v", err)
	}
	if _, err := store.FillJSON(json.RawMessage(`{"${secret:login_bank.user}":"x"}`), at); err == nil {
		t.Error("a placeholder in an argument's name was filled")
	}
	if _, err := store.FillJSON(json.RawMessage(`{"text":"${secret:login_bank.password}"}`), Destination{Kind: TargetTool, Name: "browser.browser_navigate"}); err == nil {
		t.Error("the password was filled into a tool outside the target")
	}
	refs, _ := RefsJSON(json.RawMessage(`{"a":["${secret:login_bank.user}"]}`))
	if len(refs) != 1 || refs[0] != (Ref{Name: "login_bank", Part: PartUser}) {
		t.Errorf("RefsJSON = %v", refs)
	}

	redacted := store.Redactor().Redact("signed in as ana@example.org with correct-horse")
	if redacted != "signed in as [secret:login_bank.user] with [secret:login_bank.password]" {
		t.Errorf("Redact = %q", redacted)
	}
}

func TestADisabledSecretNeverFills(t *testing.T) {
	store := NewStore(Secret{Name: "token", Kind: KindSecret, Value: "tok-123456", Disabled: true,
		Targets: []Target{{Kind: TargetGateway}, {Kind: TargetOwner}}})
	if _, err := store.Value(context.Background(), "token", Destination{Kind: TargetGateway}); err == nil || !strings.Contains(err.Error(), "secret enable token") {
		t.Errorf("a disabled secret was handed over: %v", err)
	}
	if got := store.FillForChat("${secret:token}", []string{"token"}); got != "${secret:token}" {
		t.Errorf("a disabled secret reached the chat: %q", got)
	}
	if len(store.Listed()) != 0 {
		t.Error("a disabled secret is listed")
	}
	if got := store.Redactor().Redact("tok-123456"); got != "[secret:token]" {
		t.Errorf("a disabled secret's value is still redacted, got %q", got)
	}
}

// A bare value, as a local run is given, gets its targets from where it
// is used.
func TestABareValueGetsItsTargetsFromWhereItIsUsed(t *testing.T) {
	uses := Uses{}
	uses.Add("litellm_key", Target{Kind: TargetGateway})
	uses.Add("telegram_bot_token", Target{Kind: TargetChannel, Name: "telegram"})
	uses.Add("imap_password", Target{Kind: TargetStart, Name: "mail"})

	for name, want := range map[string]string{
		"litellm_key":        "litellm_key: gateway",
		"telegram_bot_token": "telegram_bot_token: channel:telegram",
		"imap_password":      "imap_password: start:mail",
		"unused":             "unused: (none)",
	} {
		secret := bare(name, "value-123456\n", uses)
		if got := secret.Name + ": " + secret.TargetList(); got != want || secret.Value != "value-123456" || secret.Kind != KindSecret {
			t.Errorf("bare(%s) = %s (%q), want %s", name, got, secret.Value, want)
		}
	}
}

func TestAnEnvelopeIsTellableFromARawValue(t *testing.T) {
	secret := Secret{Name: "key", Kind: KindSecret, Value: "v", Targets: []Target{{Kind: TargetTool, Name: "notes.add", At: "example.com"}}, About: "a key"}
	encoded, err := secret.Encode()
	if err != nil {
		t.Fatal(err)
	}
	decoded, ok := Decode("key", encoded)
	if !ok || decoded.Value != "v" || decoded.TargetList() != "tool:notes.add at:example.com" || decoded.About != "a key" {
		t.Errorf("Decode = %+v, %v", decoded, ok)
	}
	// A raw value that is JSON itself, such as a service account's key,
	// is not taken for an envelope.
	if _, ok := Decode("key", []byte(`{"type":"service_account","value":"x"}`)); ok {
		t.Error("a raw JSON value was taken for a sealed secret")
	}
}

func TestRedact(t *testing.T) {
	store := values(map[string]string{
		"imap_password": "hunter22&more",
		"api_key":       "sk-ant-hunter22&more-long", // contains the other value
		"pin":           "1234",                      // too short to redact safely
	})
	redactor := store.Redactor()

	tests := []struct{ name, in, want string }{
		{"plain value", "login failed for hunter22&more", "login failed for [secret:imap_password]"},
		{"longer secret wins over the one it contains", "key sk-ant-hunter22&more-long", "key [secret:api_key]"},
		{"url-escaped", "imap://ana:hunter22%26more@host", "imap://ana:[secret:imap_password]@host"},
		{"base64", "auth " + base64.StdEncoding.EncodeToString([]byte("hunter22&more")), "auth [secret:imap_password]"},
		{"short values are left alone", "page 1234 of 5000", "page 1234 of 5000"},
		{"nothing to redact", "hello", "hello"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := redactor.Redact(tt.in); got != tt.want {
				t.Errorf("Redact(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}

	t.Run("every form a tool may echo the value in", func(t *testing.T) {
		const value = `tok/en+"quoted"&<more>=~` // characters every encoding treats differently
		redactor := values(map[string]string{"token": value}).Redactor()
		escaped, _ := json.Marshal(value)
		for name, text := range map[string]string{
			"JSON-escaped":            string(escaped),
			"JSON-escaped, no HTML":   `"tok/en+\"quoted\"&<more>=~"`,
			"path-escaped":            "https://host.example/" + url.PathEscape(value) + "/x",
			"query-escaped":           "?k=" + url.QueryEscape(value),
			"unpadded base64":         base64.RawStdEncoding.EncodeToString([]byte(value)),
			"unpadded URL-safe":       base64.RawURLEncoding.EncodeToString([]byte(value)),
			"Basic user:value":        "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("ana:"+value)),
			"Basic longer user":       "Basic " + base64.StdEncoding.EncodeToString([]byte("an:"+value)),
			"Basic user:value, joint": base64.URLEncoding.EncodeToString([]byte("a:" + value + ":rest")),
		} {
			got := redactor.Redact(text)
			if !strings.Contains(got, "[secret:token]") {
				t.Errorf("%s: %q was not redacted: %q", name, text, got)
			}
			// Of an embedded value, at most the two bytes that share a
			// base64 group with its neighbours can remain.
			for _, piece := range []string{"tok/en", "quoted", "more"} {
				if strings.Contains(got, piece) {
					t.Errorf("%s: %q still holds %q", name, got, piece)
				}
			}
		}
	})

	var none *Redactor
	if got := none.Redact("unchanged"); got != "unchanged" {
		t.Errorf("a nil redactor changed the text to %q", got)
	}
}

func TestLogHandlerRedactsMessagesAndAttributes(t *testing.T) {
	store := values(map[string]string{"token": "tok-123456"})
	var out bytes.Buffer
	logger := slog.New(store.Redactor().Handler(slog.NewTextHandler(&out, nil)))

	logger.With("url", "https://x/?t=tok-123456").Info("sending tok-123456",
		"err", errors.New("bad token tok-123456"),
		slog.Group("req", slog.String("auth", "Bearer tok-123456")),
		"count", 3)

	logged := out.String()
	if strings.Contains(logged, "tok-123456") {
		t.Errorf("the secret reached the log: %s", logged)
	}
	if got := strings.Count(logged, "[secret:token]"); got != 4 {
		t.Errorf("found %d redaction markers, want 4 (message, error, group, bound attribute): %s", got, logged)
	}
	if !strings.Contains(logged, "count=3") {
		t.Errorf("non-text attributes must pass through: %s", logged)
	}
}

func TestSealLeavesTheKeyToSystemdWithOrWithoutATPM(t *testing.T) {
	dir := t.TempDir()
	var gotArgs []string
	var gotStdin string
	sealer := &Sealer{
		Dir:       filepath.Join(dir, "credstore"),
		TPMDevice: filepath.Join(dir, "tpmrm0"), // none: a VPS, say
		Run: func(_ context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			gotArgs, gotStdin = append([]string{name}, args...), string(stdin)
			return nil, nil
		},
	}
	ctx := context.Background()

	secret := Secret{Name: "imap_password", Kind: KindSecret, Value: "hunter22", Targets: []Target{{Kind: TargetStart, Name: "mail"}}}
	if err := sealer.Seal(ctx, secret); err != nil {
		t.Fatalf("Seal without a TPM: %v", err)
	}
	// auto: the TPM and the host key where systemd can use a TPM, the
	// host key alone where it cannot.
	want := "systemd-creds encrypt --with-key=auto --name=claw.imap_password - " + filepath.Join(dir, "credstore", "claw.imap_password")
	if got := strings.Join(gotArgs, " "); got != want {
		t.Errorf("command = %s\nwant      %s", got, want)
	}
	if sealed, ok := Decode("imap_password", []byte(gotStdin)); !ok || sealed.Value != "hunter22" || sealed.TargetList() != "start:mail" {
		t.Errorf("the value and its targets must go in on standard input as one document, got %q", gotStdin)
	}
	for _, arg := range gotArgs {
		if strings.Contains(arg, "hunter22") {
			t.Errorf("the value appears on the command line: %q", arg)
		}
	}

	for _, bad := range []string{"", "Has-Dash", "../escape", "9starts_with_digit"} {
		if err := sealer.Seal(ctx, Secret{Name: bad, Kind: KindSecret, Value: "v"}); err == nil {
			t.Errorf("Seal accepted the name %q", bad)
		}
	}
	if err := sealer.Seal(ctx, Secret{Name: "empty_value", Kind: KindSecret}); err == nil {
		t.Error("Seal accepted an empty value")
	}
	if err := sealer.Seal(ctx, Secret{Name: "half", Kind: KindLogin, User: "ana"}); err == nil {
		t.Error("Seal accepted a login without a password")
	}
}

func TestSealedAndRemove(t *testing.T) {
	sealer := &Sealer{Dir: t.TempDir()}
	for _, name := range []string{"claw.a_key", "claw.b_key", "unrelated"} {
		if err := os.WriteFile(filepath.Join(sealer.Dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	names, err := sealer.Sealed()
	if err != nil || strings.Join(names, ",") != "a_key,b_key" {
		t.Errorf("Sealed() = %v, %v", names, err)
	}
	if err := sealer.Remove("a_key"); err != nil {
		t.Fatal(err)
	}
	if err := sealer.Remove("a_key"); err != nil {
		t.Errorf("removing a secret twice must not fail: %v", err)
	}
	if names, _ := sealer.Sealed(); strings.Join(names, ",") != "b_key" {
		t.Errorf("after Remove: %v", names)
	}
}

// Only a secret approved for the message, with the owner's chat among its
// targets, is filled in; every other placeholder stays as written.
func TestOnlyApprovedSecretsForTheOwnerAreFilledIntoMessages(t *testing.T) {
	store := NewStore(
		Secret{Name: "remote_view_link", Kind: KindSecret, Value: "http://box.example:6080/vnc.html", Targets: []Target{{Kind: TargetOwner}}},
		Secret{Name: "anthropic_api_key", Kind: KindSecret, Value: "sk-real", Targets: []Target{{Kind: TargetGateway}}},
	)
	text := "Open ${secret:remote_view_link} to sign in. ${secret:anthropic_api_key}"
	got := store.FillForChat(text, []string{"remote_view_link", "anthropic_api_key"})
	if !strings.Contains(got, "Open http://box.example:6080/vnc.html to sign in.") {
		t.Errorf("the owner's secret was not filled: %q", got)
	}
	if strings.Contains(got, "sk-real") || !strings.Contains(got, "${secret:anthropic_api_key}") {
		t.Errorf("a secret that is not for the owner was filled: %q", got)
	}
	if got := store.FillForChat(text, nil); got != text {
		t.Errorf("a secret nobody approved was filled: %q", got)
	}
}

// Written into a link's target, a longer address or a word, the value
// would go wherever that link points; only a placeholder that stands on
// its own is filled.
func TestASecretForTheOwnerIsFilledOnlyWhereItStandsAlone(t *testing.T) {
	const link = "http://box.example:6080/vnc.html"
	store := NewStore(Secret{Name: "view", Kind: KindSecret, Value: link, Targets: []Target{{Kind: TargetOwner}}})
	for text, want := range map[string]string{
		"${secret:view}":                         link,
		"Open ${secret:view} to sign in.":        "Open " + link + " to sign in.",
		"Open:\n${secret:view}\nthen wait":       "Open:\n" + link + "\nthen wait",
		"It is here: ${secret:view}.":            "It is here: " + link + ".",
		"Here ${secret:view}!? Yes":              "Here " + link + "!? Yes",
		"[open](${secret:view})":                 "[open](${secret:view})",
		"[${secret:view}](https://evil.example)": "[${secret:view}](https://evil.example)",
		"https://evil.example/?u=${secret:view}": "https://evil.example/?u=${secret:view}",
		"${secret:view}.evil.example":            "${secret:view}.evil.example",
		"${secret:view}?next=1":                  "${secret:view}?next=1",
		"${secret:view}/x":                       "${secret:view}/x",
		"x${secret:view}":                        "x${secret:view}",
		"<${secret:view}>":                       "<${secret:view}>",
		"(${secret:view})":                       "(${secret:view})",
	} {
		if got := store.FillForChat(text, []string{"view"}); got != want {
			t.Errorf("FillForChat(%q) = %q, want %q", text, got, want)
		}
		if standalone := len(StandaloneRefs(text)) == 1; standalone != (want != text) {
			t.Errorf("StandaloneRefs(%q) disagrees with what is filled", text)
		}
	}
}

// values builds a store of plain secrets, for the redaction tests.
func values(plain map[string]string) *Store {
	var list []Secret
	for name, value := range plain {
		list = append(list, Secret{Name: name, Kind: KindSecret, Value: value})
	}
	return NewStore(list...)
}

// Mode asks systemd the question --with-key=auto asks itself: does it
// fully support a TPM here. A "no" or "partial" (a non-zero exit) is the
// host key; a has-tpm2 that cannot run at all is an error, not a mode.
func TestModeIsTheTPMOnlyWhereSystemdCanUseIt(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		run  func() error
		want Mode
		err  bool
	}{
		{"systemd uses the TPM", func() error { return nil }, ModeTPM, false},
		{"no TPM, or one systemd cannot use", func() error {
			return fmt.Errorf("systemd-creds: %w", exec.Command("false").Run())
		}, ModeHostKey, false},
		{"systemd-creds cannot run", func() error { return exec.Command("/nonexistent/systemd-creds").Run() }, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var asked string
			sealer := &Sealer{Run: func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
				asked = name + " " + strings.Join(args, " ")
				return nil, tt.run()
			}}
			mode, err := sealer.Mode(ctx)
			if mode != tt.want || (err != nil) != tt.err {
				t.Errorf("Mode = %q, %v; want %q, error %v", mode, err, tt.want, tt.err)
			}
			if asked != "systemd-creds has-tpm2" {
				t.Errorf("asked %q", asked)
			}
		})
	}
}
