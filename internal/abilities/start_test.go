package abilities

import (
	"blockclaw/internal/secrets"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A server that will not start, such as a start script refusing a setting,
// says why: its last output reaches whoever sees the failure.
func TestAServerThatWillNotStartSaysWhy(t *testing.T) {
	h := newHarness(t, []secrets.Secret{secret("api_token", "s3cr3t-value", "start:broken")})
	script := filepath.Join(t.TempDir(), "run")
	write(t, script, "#!/bin/sh\necho \"starting with $TOKEN\" >&2\n"+
		"echo 'broken: no accounts.json in its home' >&2\nexit 1\n")
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}
	h.addProtectedBox("protected")
	h.instances.realCommands = true
	write(t, filepath.Join(h.layout.ProtectedAbilities(), "broken.yaml"),
		"name: broken\ndescription: Never starts\nbox: protected\nsecrets: [api_token]\n"+
			"transport: {kind: stdio, command: "+script+", env: {TOKEN: '${secret:api_token}'}}\neffects: {default: read}\n")
	h.sync()

	manifest, ok := h.service.manifest("broken")
	if !ok {
		t.Fatal("the manifest was not loaded")
	}
	err := h.service.probe(context.Background(), manifest)
	if err == nil || !strings.Contains(err.Error(), "broken: no accounts.json in its home") {
		t.Fatalf("probe error = %v; want the server's own explanation", err)
	}
	// What the server printed is redacted like everything else.
	if strings.Contains(err.Error(), "s3cr3t-value") {
		t.Errorf("a secret reached the error: %v", err)
	}
}
