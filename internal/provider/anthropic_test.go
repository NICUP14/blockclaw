package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAPI is a stand-in for the Anthropic Messages API. It records every
// request body and answers with whatever the test's handler returns.
type fakeAPI struct {
	server *httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
	// raws holds each request body as it was sent.
	raws []string
	keys []string
	// apiKeys holds the x-api-key header of each request.
	apiKeys []string
}

// reply is either a streamed answer (events) or an error response.
type reply struct {
	status int
	body   string   // for an error status
	events []string // SSE "data:" payloads, for a 200
}

func newFakeAPI(t *testing.T, handler func(call int, body map[string]any) reply) *fakeAPI {
	t.Helper()
	api := &fakeAPI{}
	api.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body is not JSON: %v", err)
		}
		api.mu.Lock()
		api.bodies = append(api.bodies, body)
		api.raws = append(api.raws, string(raw))
		api.keys = append(api.keys, r.Header.Get("Authorization"))
		api.apiKeys = append(api.apiKeys, r.Header.Get("X-Api-Key"))
		call := len(api.bodies)
		api.mu.Unlock()

		answer := handler(call, body)
		if answer.status != 0 && answer.status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(answer.status)
			io.WriteString(w, answer.body)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range answer.events {
			var typed struct{ Type string }
			json.Unmarshal([]byte(event), &typed)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typed.Type, event)
		}
	}))
	t.Cleanup(api.server.Close)
	return api
}

func (api *fakeAPI) client(ttl time.Duration) *Anthropic {
	return NewAnthropic(AnthropicOptions{APIKey: "sk-test", BaseURL: api.server.URL, CacheTTL: ttl, MaxRetries: -1})
}

func (api *fakeAPI) body(t *testing.T, call int) map[string]any {
	t.Helper()
	api.mu.Lock()
	defer api.mu.Unlock()
	if call > len(api.bodies) {
		t.Fatalf("only %d requests were made, wanted number %d", len(api.bodies), call)
	}
	return api.bodies[call-1]
}

// streamed builds the events of an answer: some thinking, a sentence and a
// tool call, the shape of an ordinary agent step.
func streamed(stopReason string) []string {
	return []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"cache_creation_input_tokens":100,"cache_read_input_tokens":200,"cache_creation":{"ephemeral_5m_input_tokens":40,"ephemeral_1h_input_tokens":60},"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"look it up"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-123"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Searching "}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"now."}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"find","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"query\":"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"export pdf\"}"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"message_delta","delta":{"stop_reason":"` + stopReason + `","stop_sequence":null},"usage":{"output_tokens":25}}`,
		`{"type":"message_stop"}`,
	}
}

// at walks a decoded JSON value: at(body, "system", 0, "text").
func at(t *testing.T, value any, path ...any) any {
	t.Helper()
	for _, step := range path {
		switch key := step.(type) {
		case string:
			object, ok := value.(map[string]any)
			if !ok {
				t.Fatalf("path %v: %v is not an object", path, value)
			}
			value = object[key]
		case int:
			list, ok := value.([]any)
			if !ok || key >= len(list) {
				t.Fatalf("path %v: no element %d in %v", path, key, value)
			}
			value = list[key]
		}
	}
	return value
}

func TestCompleteSendsTheRequestInCacheOrder(t *testing.T) {
	api := newFakeAPI(t, func(int, map[string]any) reply { return reply{events: streamed("tool_use")} })

	_, err := api.client(time.Hour).Complete(context.Background(), Request{
		Model:     "claude-sonnet-5-5",
		MaxTokens: 128000,
		System: []SystemBlock{
			{Text: "You are Claw."},
			{Text: "catalog: cad · web", Cache: true},
			{Text: ""}, // empty parts are dropped
		},
		Tools: []ToolDef{{
			Name:        "find",
			Description: "Search the ability index",
			Schema:      json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`),
		}},
		Messages: []Message{{Role: RoleUser, Blocks: []Block{
			{Type: BlockText, Text: "chat summary", Cache: true},
			Text("export the drawing"),
		}}},
		Effort:    "medium",
		CacheTail: true,
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	body := api.body(t, 1)

	if api.keys[0] != "Bearer sk-test" {
		t.Errorf("Authorization = %q", api.keys[0])
	}
	if body["model"] != "claude-sonnet-5-5" || body["stream"] != true || body["max_tokens"] != float64(128000) {
		t.Errorf("model/stream/max_tokens = %v/%v/%v", body["model"], body["stream"], body["max_tokens"])
	}

	// System: two parts, and only the last one closes the cached prefix,
	// with the one-hour lifetime this provider is configured for.
	if system := body["system"].([]any); len(system) != 2 {
		t.Fatalf("system has %d parts, want 2", len(system))
	}
	if at(t, body, "system", 0, "cache_control") != nil {
		t.Error("the first system part must not carry a cache marker")
	}
	if got := at(t, body, "system", 1, "cache_control", "ttl"); got != "1h" {
		t.Errorf("prefix cache ttl = %v, want 1h", got)
	}

	// Tools: the schema must arrive exactly as written.
	schema := at(t, body, "tools", 0, "input_schema").(map[string]any)
	if schema["additionalProperties"] != false || at(t, schema, "required", 0) != "query" ||
		at(t, schema, "properties", "query", "type") != "string" {
		t.Errorf("input_schema = %v", schema)
	}
	if at(t, body, "tools", 0, "description") != "Search the ability index" {
		t.Errorf("tool description = %v", at(t, body, "tools", 0, "description"))
	}

	// Messages: the chat summary is its own cached block.
	if got := at(t, body, "messages", 0, "content", 0, "cache_control", "ttl"); got != "1h" {
		t.Errorf("chat summary cache ttl = %v, want 1h", got)
	}
	if at(t, body, "messages", 0, "content", 1, "cache_control") != nil {
		t.Error("the user's message must not carry its own cache marker")
	}

	// The tail marker is top-level and short-lived.
	if tail := body["cache_control"].(map[string]any); tail["type"] != "ephemeral" || tail["ttl"] != nil {
		t.Errorf("tail cache_control = %v, want a plain ephemeral marker", tail)
	}
	if got := at(t, body, "output_config", "effort"); got != "medium" {
		t.Errorf("effort = %v", got)
	}
}

func TestCompleteUsesTheShortLifetimeWhenConfigured(t *testing.T) {
	api := newFakeAPI(t, func(int, map[string]any) reply { return reply{events: streamed("end_turn")} })
	_, err := api.client(5*time.Minute).Complete(context.Background(), Request{
		Model:     "m",
		MaxTokens: 1000,
		System:    []SystemBlock{{Text: "prefix", Cache: true}},
		Messages:  []Message{UserText("hi")},
	})
	if err != nil {
		t.Fatal(err)
	}
	body := api.body(t, 1)
	marker := at(t, body, "system", 0, "cache_control").(map[string]any)
	if marker["type"] != "ephemeral" || marker["ttl"] != nil {
		t.Errorf("cache_control = %v, want the default five-minute marker", marker)
	}
	if body["cache_control"] != nil || body["output_config"] != nil {
		t.Errorf("unset options leaked into the request: %v / %v", body["cache_control"], body["output_config"])
	}
}

func TestCompleteParsesTheAnswer(t *testing.T) {
	api := newFakeAPI(t, func(int, map[string]any) reply { return reply{events: streamed("tool_use")} })
	response, err := api.client(time.Hour).Complete(context.Background(), Request{Model: "m", MaxTokens: 1000, Messages: []Message{UserText("hi")}})
	if err != nil {
		t.Fatal(err)
	}

	if response.Model != "claude-sonnet-5-5" || response.Stop != StopToolUse {
		t.Errorf("model/stop = %s/%s", response.Model, response.Stop)
	}
	want := Usage{Input: 10, Output: 25, CacheRead: 200, CacheWrite: 100, CacheWriteLong: 60}
	if response.Usage != want {
		t.Errorf("usage = %+v, want %+v", response.Usage, want)
	}
	if got := response.Usage.Fresh(); got != 135 {
		t.Errorf("Fresh() = %d, want 135 (cache reads excluded)", got)
	}

	if len(response.Blocks) != 3 {
		t.Fatalf("got %d blocks, want thinking, text and tool_use", len(response.Blocks))
	}
	thinking, text, call := response.Blocks[0], response.Blocks[1], response.Blocks[2]
	if thinking.Type != BlockThinking || thinking.Origin != KindAnthropic || !strings.Contains(string(thinking.Raw), "sig-123") {
		t.Errorf("thinking block = %+v (raw %s)", thinking, thinking.Raw)
	}
	if text.Type != BlockText || text.Text != "Searching now." {
		t.Errorf("text block = %+v", text)
	}
	if call.Type != BlockToolUse || call.ToolID != "toolu_1" || call.ToolName != "find" || string(call.Input) != `{"query":"export pdf"}` {
		t.Errorf("tool call = %+v (input %s)", call, call.Input)
	}
	if response.Text() != "Searching now." || len(response.Message().ToolUses()) != 1 {
		t.Errorf("helpers: Text() = %q, ToolUses() = %d", response.Text(), len(response.Message().ToolUses()))
	}
}

func TestAToolCallCutOffAtTheOutputLimitIsDropped(t *testing.T) {
	api := newFakeAPI(t, func(int, map[string]any) reply { return reply{events: streamed("max_tokens")} })
	response, err := api.client(time.Hour).Complete(context.Background(), Request{Model: "m", MaxTokens: 1000, Messages: []Message{UserText("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Stop != StopMaxTokens {
		t.Errorf("stop = %s, want max_tokens", response.Stop)
	}
	if len(response.Message().ToolUses()) != 0 || response.Text() != "Searching now." {
		t.Errorf("blocks = %+v, want the thinking and the text without the cut-off call", response.Blocks)
	}
}

func TestAnswersAreReplayedUnchanged(t *testing.T) {
	api := newFakeAPI(t, func(int, map[string]any) reply { return reply{events: streamed("tool_use")} })
	client := api.client(time.Hour)
	ctx := context.Background()

	first, err := client.Complete(ctx, Request{Model: "m", MaxTokens: 1000, Messages: []Message{UserText("export it")}})
	if err != nil {
		t.Fatal(err)
	}

	// The stored form must survive the database: encode and decode it.
	stored, _ := json.Marshal(first.Message())
	var assistant Message
	if err := json.Unmarshal(stored, &assistant); err != nil {
		t.Fatal(err)
	}

	screenshot := Block{Type: BlockImage, MediaType: "image/png", Data: "aGVsbG8="}
	_, err = client.Complete(ctx, Request{Model: "m", MaxTokens: 1000, Messages: []Message{
		UserText("export it"),
		assistant,
		{Role: RoleUser, Blocks: []Block{ToolResult("toolu_1", true, Text("no such tool"), screenshot)}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	body := api.body(t, 2)

	// The assistant turn: thinking with its signature, then text, then the call.
	if got := at(t, body, "messages", 1, "role"); got != "assistant" {
		t.Fatalf("second message role = %v", got)
	}
	replayed := at(t, body, "messages", 1, "content", 0).(map[string]any)
	if replayed["type"] != "thinking" || replayed["thinking"] != "look it up" || replayed["signature"] != "sig-123" {
		t.Errorf("replayed thinking block = %v", replayed)
	}
	if got := at(t, body, "messages", 1, "content", 1, "text"); got != "Searching now." {
		t.Errorf("replayed text = %v", got)
	}
	call := at(t, body, "messages", 1, "content", 2).(map[string]any)
	if call["type"] != "tool_use" || call["id"] != "toolu_1" || at(t, call, "input", "query") != "export pdf" {
		t.Errorf("replayed tool call = %v", call)
	}

	// The tool result: flagged as an error, text and image both present.
	result := at(t, body, "messages", 2, "content", 0).(map[string]any)
	if result["type"] != "tool_result" || result["tool_use_id"] != "toolu_1" || result["is_error"] != true {
		t.Errorf("tool result = %v", result)
	}
	if got := at(t, result, "content", 0, "text"); got != "no such tool" {
		t.Errorf("tool result text = %v", got)
	}
	if got := at(t, result, "content", 1, "source", "data"); got != "aGVsbG8=" {
		t.Errorf("tool result image data = %v", got)
	}
}

func TestWithoutThinkingMakesAHistoryReplayableAnywhere(t *testing.T) {
	api := newFakeAPI(t, func(int, map[string]any) reply { return reply{events: streamed("tool_use")} })
	client := api.client(time.Hour)
	first, _ := client.Complete(context.Background(), Request{Model: "m", MaxTokens: 1000, Messages: []Message{UserText("go")}})

	stripped := WithoutThinking([]Message{UserText("go"), first.Message()})
	if _, err := client.Complete(context.Background(), Request{Model: "m", MaxTokens: 1000, Messages: stripped}); err != nil {
		t.Fatal(err)
	}
	content := at(t, api.body(t, 2), "messages", 1, "content").([]any)
	if len(content) != 2 {
		t.Fatalf("stripped assistant turn has %d blocks, want text and tool_use only", len(content))
	}
	if at(t, content, 0, "type") != "text" || at(t, content, 1, "type") != "tool_use" || at(t, content, 1, "id") != "toolu_1" {
		t.Errorf("stripped turn = %v", content)
	}
}

func TestStructuredOutputAndRefusal(t *testing.T) {
	refusal := []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":5,"output_tokens":0}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"refusal","stop_sequence":null,"stop_details":{"type":"refusal","category":"cyber","explanation":"declined by policy"}},"usage":{"output_tokens":0}}`,
		`{"type":"message_stop"}`,
	}
	api := newFakeAPI(t, func(int, map[string]any) reply { return reply{events: refusal} })

	schema := json.RawMessage(`{"type":"object","properties":{"verdict":{"type":"string"}}}`)
	response, err := api.client(time.Hour).Complete(context.Background(), Request{
		Model: "claude-haiku-5-5", MaxTokens: 1000, Messages: []Message{UserText("judge")}, JSONSchema: schema, Effort: "low",
	})
	if err != nil {
		t.Fatal(err)
	}
	format := at(t, api.body(t, 1), "output_config", "format").(map[string]any)
	if format["type"] != "json_schema" || at(t, format, "schema", "properties", "verdict", "type") != "string" {
		t.Errorf("output_config.format = %v", format)
	}
	if response.Stop != StopRefusal {
		t.Fatalf("stop = %s, want refusal", response.Stop)
	}
	if !strings.Contains(response.Refusal, "cyber") {
		t.Errorf("Refusal = %q, want the category", response.Refusal)
	}
}

// The answer's schema is sent exactly as it was written, its fields in
// the order Ask wrote them, which the SDK's own map would lose.
func TestTheAnswersSchemaIsSentAsWritten(t *testing.T) {
	end := []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":5,"output_tokens":0}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`,
		`{"type":"message_stop"}`,
	}
	api := newFakeAPI(t, func(int, map[string]any) reply { return reply{events: end} })
	schema := `{"type":"object","properties":{"verdict":{"type":"string"},"reason":{"type":"string"},"cites":{"type":"string"}},"required":["verdict","reason","cites"]}`
	if _, err := api.client(time.Hour).Complete(context.Background(), Request{
		Model: "claude-haiku-5-5", MaxTokens: 1000, Messages: []Message{UserText("judge")}, JSONSchema: json.RawMessage(schema), Effort: "low",
	}); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	raw := api.raws[0]
	api.mu.Unlock()
	if !strings.Contains(raw, `"schema":`+schema) {
		t.Errorf("the schema was not sent as written: %s", raw)
	}
	if at(t, api.body(t, 1), "output_config", "format", "type") != "json_schema" || at(t, api.body(t, 1), "output_config", "effort") != "low" {
		t.Errorf("output_config = %v", at(t, api.body(t, 1), "output_config"))
	}
}

func TestErrorsAreClassified(t *testing.T) {
	apiError := func(kind, message string) string {
		return `{"type":"error","error":{"type":"` + kind + `","message":"` + message + `"}}`
	}
	tests := []struct {
		name      string
		reply     reply
		wantKind  ErrorKind
		wantStale bool
	}{
		{"overloaded", reply{status: 529, body: apiError("overloaded_error", "Overloaded")}, ErrTransient, false},
		{"rate limited", reply{status: 429, body: apiError("rate_limit_error", "slow down")}, ErrTransient, false},
		{"server error", reply{status: 500, body: apiError("api_error", "boom")}, ErrTransient, false},
		{"spend cap", reply{status: 429, body: `{"type":"error","error":{"type":"rate_limit_error","message":"cap","details":{"error_code":"enforced_spend_limit_reached"}}}`}, ErrRejected, false},
		{"bad key", reply{status: 401, body: apiError("authentication_error", "invalid x-api-key")}, ErrRejected, false},
		{"bad request", reply{status: 400, body: apiError("invalid_request_error", "max_tokens: too large")}, ErrRejected, false},
		{"stale thinking", reply{status: 400, body: apiError("invalid_request_error", "messages.5.content.0: Invalid `signature` in `thinking` block. The block is bound to a different conversation.")}, ErrStaleThinking, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newFakeAPI(t, func(int, map[string]any) reply { return tt.reply })
			_, err := api.client(time.Hour).Complete(context.Background(), Request{Model: "m", MaxTokens: 1000, Messages: []Message{UserText("hi")}})

			var failure *Error
			if !errors.As(err, &failure) {
				t.Fatalf("err = %v (%T), want *Error", err, err)
			}
			if failure.Kind != tt.wantKind || failure.Status != tt.reply.status {
				t.Errorf("kind/status = %d/%d, want %d/%d", failure.Kind, failure.Status, tt.wantKind, tt.reply.status)
			}
			if IsStaleThinking(err) != tt.wantStale {
				t.Errorf("IsStaleThinking = %v, want %v", IsStaleThinking(err), tt.wantStale)
			}
			if failure.Message == "" || strings.Contains(failure.Error(), "sk-test") {
				t.Errorf("error text = %q", failure.Error())
			}
		})
	}
}

func TestNetworkFailureIsTransientAndCancellationIsNot(t *testing.T) {
	api := newFakeAPI(t, func(int, map[string]any) reply { return reply{events: streamed("end_turn")} })
	client := api.client(time.Hour)
	api.server.Close()

	_, err := client.Complete(context.Background(), Request{Model: "m", MaxTokens: 1000, Messages: []Message{UserText("hi")}})
	var failure *Error
	if !errors.As(err, &failure) || failure.Kind != ErrTransient {
		t.Errorf("unreachable server: err = %v, want a transient *Error", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.Complete(ctx, Request{Model: "m", MaxTokens: 1000, Messages: []Message{UserText("hi")}})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled context: err = %v, want context.Canceled", err)
	}
}

func TestEnvironmentCannotRedirectRequests(t *testing.T) {
	api := newFakeAPI(t, func(int, map[string]any) reply { return reply{events: streamed("end_turn")} })
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1/hijacked")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "token-from-the-environment")
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "X-Injected: yes")

	_, err := api.client(time.Hour).Complete(context.Background(), Request{Model: "m", MaxTokens: 1000, Messages: []Message{UserText("hi")}})
	if err != nil {
		t.Fatalf("Complete: %v (the environment's base URL must be ignored)", err)
	}
	if api.keys[0] != "Bearer sk-test" {
		t.Errorf("Authorization = %q, want only the configured key", api.keys[0])
	}
}

func TestInvalidToolSchemaIsRejectedBeforeAnyRequest(t *testing.T) {
	api := newFakeAPI(t, func(int, map[string]any) reply { return reply{events: streamed("end_turn")} })
	_, err := api.client(time.Hour).Complete(context.Background(), Request{
		Model:     "m",
		MaxTokens: 1000,
		Tools:     []ToolDef{{Name: "broken", Schema: json.RawMessage(`{"type":`)}},
		Messages:  []Message{UserText("hi")},
	})
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("err = %v, want the tool named", err)
	}
	if len(api.bodies) != 0 {
		t.Error("a request was sent despite the invalid schema")
	}
}
