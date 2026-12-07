package provider

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gatewayEnv names the litellm program of a pinned gateway install, such as
// /usr/local/lib/claw/litellm/bin/litellm. The test starts it in front
// of a fake Anthropic API and talks to it through the real adapter:
// Claw, the gateway and the upstream format are checked together,
// without a key or a cent spent.
//
//	CLAW_TEST_LITELLM=/usr/local/lib/claw/litellm/bin/litellm go test ./internal/provider -run TestTheGateway -v
const gatewayEnv = "CLAW_TEST_LITELLM"

func TestTheGatewayPassesTheAnthropicFormatThrough(t *testing.T) {
	program := os.Getenv(gatewayEnv)
	if program == "" {
		t.Skipf("set %s to a litellm program to test against a real gateway", gatewayEnv)
	}
	upstream := newFakeAPI(t, func(int, map[string]any) reply { return reply{events: streamed("tool_use")} })
	port := freePort(t)
	config := filepath.Join(t.TempDir(), "litellm.yaml")
	os.WriteFile(config, []byte(`model_list:
  - model_name: claude-sonnet-5-5
    litellm_params:
      model: anthropic/claude-sonnet-5-5
      api_base: `+upstream.server.URL+`
      api_key: sk-ant-the-real-key
general_settings:
  master_key: sk-test-master
`), 0o600)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gateway := exec.CommandContext(ctx, program, "--config", config, "--host", "127.0.0.1", "--port", fmt.Sprint(port))
	gateway.Env = append(os.Environ(), "LITELLM_LOG=ERROR", "LITELLM_TELEMETRY=False")
	logs, _ := os.Create(filepath.Join(t.TempDir(), "gateway.log"))
	gateway.Stdout, gateway.Stderr = logs, logs
	if err := gateway.Start(); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	waitFor(t, base+"/health/liveliness", logs.Name())

	request := Request{
		Model:     "claude-sonnet-5-5",
		System:    []SystemBlock{{Text: "You are a test."}, {Text: "# Abilities", Cache: true}},
		Messages:  []Message{UserText("export the drawing")},
		Effort:    "medium",
		CacheTail: true,
	}
	answer, err := NewAnthropic(AnthropicOptions{APIKey: "sk-test-master", BaseURL: base, CacheTTL: time.Hour, MaxRetries: -1}).Complete(ctx, request)
	if err != nil {
		log, _ := os.ReadFile(logs.Name())
		t.Fatalf("Complete through the gateway: %v\n%s", err, log)
	}

	// The answer arrives whole: reasoning with its signature, text, and
	// the tool call.
	if text := (Message{Blocks: answer.Blocks}).Text(); !strings.Contains(text, "Searching now.") {
		t.Errorf("answer = %q", text)
	}
	var signed, called bool
	for _, block := range answer.Blocks {
		signed = signed || (block.Type == BlockThinking && strings.Contains(string(block.Raw), "sig-123"))
		called = called || (block.Type == BlockToolUse && block.ToolName == "find")
	}
	if !signed || !called || answer.Stop != StopToolUse {
		t.Errorf("answer = %+v", answer)
	}

	// Upstream sees the real key, never the gateway's, and the cache
	// markers Claw set, with their one-hour lifetime.
	if len(upstream.apiKeys) != 1 || upstream.apiKeys[0] != "sk-ant-the-real-key" || strings.Contains(upstream.keys[0], "sk-test-master") {
		t.Errorf("upstream keys = %q, %q", upstream.apiKeys, upstream.keys)
	}
	forwarded := upstream.body(t, 1)
	if marker := at(t, forwarded, "system", 1, "cache_control"); fmt.Sprint(marker) != "map[ttl:1h type:ephemeral]" {
		t.Errorf("forwarded cache marker = %v\nbody: %v", marker, forwarded)
	}

	// Without the master key the gateway refuses, so nothing else on the
	// machine can spend through it.
	if _, err := NewAnthropic(AnthropicOptions{APIKey: "wrong", BaseURL: base, MaxRetries: -1}).Complete(ctx, request); err == nil {
		t.Error("the gateway answered a caller without its key")
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// waitFor waits until the gateway answers its liveness check.
func waitFor(t *testing.T, url, logFile string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if response, err := http.Get(url); err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	log, _ := os.ReadFile(logFile)
	t.Fatalf("the gateway never came up:\n%s", log)
}
