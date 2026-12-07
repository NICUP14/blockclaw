package abilities

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/guard"
)

func TestParseManifest(t *testing.T) {
	manifest, err := ParseManifest([]byte(`
name: cad
description: Draw, edit and export drawings with Open CAD Studio
transport: {kind: http, url: "http://cad:7101/mcp"}
effects: {default: local, list_layers: read}
timeout: 5m
probe: {tool: list_layers}
`), ZoneBox, "cad")
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Name != "cad" || manifest.Zone != ZoneBox || manifest.Box != "cad" {
		t.Errorf("manifest = %+v", manifest)
	}
	if time.Duration(manifest.Timeout) != 5*time.Minute || manifest.Probe.Tool != "list_layers" {
		t.Errorf("timeout/probe = %v/%+v", time.Duration(manifest.Timeout), manifest.Probe)
	}

	// Effects: a listed tool, the manifest's default, then the policy's.
	if got := manifest.Effects.For("list_layers", guard.External); got != guard.Read {
		t.Errorf("list_layers = %s, want read", got)
	}
	if got := manifest.Effects.For("draw_line", guard.External); got != guard.Local {
		t.Errorf("draw_line = %s, want the manifest default local", got)
	}
	if got := (Effects{}).For("anything", guard.External); got != guard.External {
		t.Errorf("an undeclared tool = %s, want the fallback external", got)
	}
}

func TestProtectedManifestWithSecrets(t *testing.T) {
	manifest, err := ParseManifest([]byte(`
name: mail
description: Read mail over IMAP and save draft replies
box: protected
secrets: [imap_user, imap_password]
transport:
  kind: stdio
  command: /opt/imap-mcp/node_modules/.bin/imap-mcp-server
  env:
    IMAP_MCP_ENABLED_TOOLS: imap_search_emails,imap_save_draft
    IMAP_MCP_ACCOUNT_MAIL_IMAP_USERNAME: ${secret:imap_user}
    IMAP_MCP_ACCOUNT_MAIL_IMAP_PASSWORD: ${secret:imap_password}
effects: {default: read, imap_save_draft: local}
`), ZoneProtected, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Secrets) != 2 || manifest.Box != "protected" || manifest.Transport.Env["IMAP_MCP_ACCOUNT_MAIL_IMAP_PASSWORD"] != "${secret:imap_password}" {
		t.Errorf("manifest = %+v", manifest)
	}
}

func TestParseManifestRejectsMistakes(t *testing.T) {
	const head = "name: x\ndescription: d\neffects: {default: read}\n"
	tests := []struct {
		name     string
		zone     Zone
		manifest string
		want     string
	}{
		{"empty", ZoneBox, "", "the manifest is empty"},
		{"unknown key", ZoneBox, head + "transport: {kind: http, url: 'http://a/'}\ntimout: 5s\n", "field timout not found"},
		{"bad name", ZoneBox, "name: My_Cap\ndescription: d\ntransport: {kind: http, url: 'http://a/'}\n", `name "My_Cap" must be`},
		{"no description", ZoneBox, "name: x\ntransport: {kind: http, url: 'http://a/'}\n", "description is required"},
		{"no transport kind", ZoneBox, head, "transport: kind is required"},
		{"unknown kind", ZoneBox, head + "transport: {kind: grpc}\n", `unknown kind "grpc"`},
		{"http without url", ZoneBox, head + "transport: {kind: http}\n", "must be an http or https address"},
		{"http with a file url", ZoneBox, head + "transport: {kind: http, url: 'file:///etc/passwd'}\n", "must be an http or https address"},
		{"stdio without command", ZoneBox, head + "transport: {kind: stdio}\n", "a stdio transport needs command"},
		{"cli without commands", ZoneBox, head + "transport: {kind: cli}\n", "needs commands"},
		{"cli with a path", ZoneBox, head + "transport: {kind: cli, commands: ['/bin/sh']}\n", "must be a plain program name"},
		{"cli with shell syntax", ZoneBox, head + "transport: {kind: cli, commands: ['ls; rm -rf /']}\n", "must be a plain program name"},
		{"cli in the protected zone", ZoneProtected, head + "transport: {kind: cli, commands: [pandoc]}\n", "cannot be used in the protected zone"},
		{"cli with two programs as one tool", ZoneBox, head + "transport: {kind: cli, commands: [make-report, make_report]}\n", "would both be the tool make_report"},
		{"bad effect", ZoneBox, "name: x\ndescription: d\ntransport: {kind: http, url: 'http://a/'}\neffects: {default: harmless}\n", `unknown effect "harmless"`},
		{"bad timeout", ZoneBox, head + "transport: {kind: http, url: 'http://a/'}\ntimeout: soon\n", "is not a positive duration"},
		{"probe without tool", ZoneBox, head + "transport: {kind: http, url: 'http://a/'}\nprobe: {}\n", "probe: tool is required"},
		{
			"secrets in a box manifest", ZoneBox,
			head + "secrets: [api_key]\ntransport: {kind: stdio, command: x, env: {KEY: '${secret:api_key}'}}\n",
			"only a protected ability",
		},
		{
			"placeholder without listing", ZoneProtected,
			head + "box: protected\ntransport: {kind: stdio, command: x, env: {KEY: '${secret:api_key}'}}\n",
			`"api_key" is not listed under secrets`,
		},
		{
			"secret in the arguments", ZoneProtected,
			head + "box: protected\nsecrets: [api_key]\ntransport: {kind: stdio, command: x, args: ['--key=${secret:api_key}']}\n",
			"secrets may only appear in transport.env and transport.headers",
		},
		{
			"secret in the url", ZoneProtected,
			head + "secrets: [api_key]\ntransport: {kind: http, url: 'https://a/?key=${secret:api_key}'}\n",
			"secrets may only appear in transport.env and transport.headers",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tt.manifest), tt.zone, "cat")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestManifestSurvivesEncoding(t *testing.T) {
	original := &Manifest{
		Name:        "joinery",
		Description: "Read cut-list files",
		Transport:   Transport{Kind: TransportStdio, Command: "joinery-mcp", Args: []string{"--stdio"}},
		Effects:     Effects{Default: guard.External, Tools: map[string]guard.Effect{"read_job": guard.Read, "convert": guard.Local}},
		Timeout:     Duration(90 * time.Second),
	}
	encoded, err := original.Encode()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := ParseManifest(encoded, ZoneBox, "cad")
	if err != nil {
		t.Fatalf("the encoded manifest does not parse: %v\n%s", err, encoded)
	}
	if decoded.Transport.Command != "joinery-mcp" || decoded.Effects.Tools["read_job"] != guard.Read ||
		decoded.Effects.Default != guard.External || time.Duration(decoded.Timeout) != 90*time.Second {
		t.Errorf("decoded = %+v\nfrom:\n%s", decoded, encoded)
	}
	if !strings.Contains(string(encoded), "effects:\n  default: external\n  convert: local\n  read_job: read\n") {
		t.Errorf("effects are not written in the flat, sorted form:\n%s", encoded)
	}
}

func TestAnExcludedToolIsNeverOfferedNorCalled(t *testing.T) {
	h := newHarness(t, nil)
	h.addHTTP("notes", "exclude: [read_env, 'save_*']\n")

	listing := h.overview()
	if strings.Contains(listing, "notes.read_env") || strings.Contains(listing, "notes.save_note") || !strings.Contains(listing, "notes.echo") {
		t.Errorf("the catalog shows:\n%s", listing)
	}
	if result := h.call("notes.read_env", `{"name":"HOME"}`); !result.IsError || !strings.Contains(result.Text(), "is not offered") {
		t.Errorf("calling an excluded tool = %q", result.Text())
	}
	if !strings.Contains(h.overview(), "echo") || strings.Contains(h.overview(), "read_env") {
		t.Errorf("catalog:\n%s", h.overview())
	}
}

func TestExcludeIsChecked(t *testing.T) {
	head := "name: x\ndescription: d\ntransport: {kind: http, url: 'http://a/'}\n"
	for yaml, want := range map[string]string{
		head + "exclude: ['[']\n":                              "exclude:",
		head + "exclude: [run_*]\nprobe: {tool: run_checks}\n": "probe: run_checks is excluded",
	} {
		path := filepath.Join(t.TempDir(), "x.yaml")
		os.WriteFile(path, []byte(yaml), 0o644)
		if _, err := LoadManifest(path, ZoneBox, "web"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", yaml, err, want)
		}
	}
}

// The supervisor makes the probe every minute with no task behind it, so
// only a call the guard would let through unchecked may be one.
func TestAProbeMustBeACallThatOnlyLooks(t *testing.T) {
	head := "name: x\ndescription: d\ntransport: {kind: http, url: 'http://a/'}\n"
	for yaml, want := range map[string]string{
		head + "effects: {default: read, save: local}\nprobe: {tool: save}\n":                              "probe: save is not declared read in effects",
		head + "effects: {default: external, status: external}\nprobe: {tool: status}\n":                   "probe: status is not declared read in effects",
		head + "probe: {tool: status}\n":                                                                   "declare status: read if that is all it does",
		head + "effects: {default: read}\nprobe: {tool: open, args: {url: 'https://example.com/'}}\n":      "probe: args carry a web address",
		head + "effects: {default: read}\nprobe: {tool: open, args: {page_url: 'https://example.com/'}}\n": "name no address",
	} {
		if _, err := ParseManifest([]byte(yaml), ZoneBox, "web"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", yaml, err, want)
		}
	}
	for _, yaml := range []string{
		head + "effects: {default: read}\nprobe: {tool: status}\n",
		head + "effects: {default: local, status: read}\nprobe: {tool: status, args: {limit: 1, uri: 'notes://inbox'}}\n",
	} {
		if _, err := ParseManifest([]byte(yaml), ZoneBox, "web"); err != nil {
			t.Errorf("%q: %v", yaml, err)
		}
	}
}

func TestACredentialInAToolsAnswerNeverReachesTheModel(t *testing.T) {
	h := newHarness(t, nil)
	h.addHTTP("notes", "")
	answer := h.call("notes.echo", `{"text":"request 3\nCookie: session=s3cr3t-session\nAccept: text/html"}`).Text()
	if strings.Contains(answer, "s3cr3t-session") || !strings.Contains(answer, "Cookie: [redacted]") || !strings.Contains(answer, "Accept: text/html") {
		t.Errorf("answer = %q", answer)
	}
	// A long answer is spilled to a file: the file is redacted too.
	long := strings.Repeat("filler line\n", 4000) + "Authorization: Bearer s3cr3t-token"
	encoded, _ := json.Marshal(map[string]string{"text": long})
	h.call("notes.echo", string(encoded))
	spilled, _ := filepath.Glob(filepath.Join(h.layout.TaskDir(1), "results", "*"))
	if len(spilled) == 0 {
		t.Fatal("the long answer was not spilled to a file")
	}
	for _, file := range spilled {
		if content, _ := os.ReadFile(file); strings.Contains(string(content), "s3cr3t-token") {
			t.Errorf("the spilled result %s holds the token", file)
		}
	}
}
