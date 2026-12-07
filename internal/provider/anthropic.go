package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"
)

// KindAnthropic identifies the Anthropic Messages API.
const KindAnthropic = "anthropic"

const (
	// defaultMaxTokens leaves room for a full answer plus the model's
	// thinking, which counts towards the limit even when it is not shown.
	defaultMaxTokens = 16000
	// requestDeadline bounds one call, so a stalled connection can never
	// hold a task forever.
	requestDeadline = 15 * time.Minute
	// staleThinkingMarker is how the API words a thinking block that no
	// longer belongs to the conversation it is replayed in.
	staleThinkingMarker = "Invalid `signature` in `thinking` block"
	// spendCapCode marks a 429 that no amount of waiting will clear.
	spendCapCode = "enforced_spend_limit_reached"
)

// Anthropic talks to the Anthropic Messages API through the official SDK.
type Anthropic struct {
	client anthropic.Client
	// longCache selects the one-hour cache lifetime for the fixed prefix
	// instead of five minutes.
	longCache bool
}

// AnthropicOptions configures the adapter.
type AnthropicOptions struct {
	APIKey string
	// BaseURL overrides the API address; empty means the public API.
	BaseURL string
	// CacheTTL is the lifetime of the cached prefix: five minutes or an hour.
	CacheTTL time.Duration
	// MaxRetries is how often the SDK retries a transient failure before
	// giving up. Zero keeps the SDK's default; a negative value disables
	// retries, which tests use to fail fast.
	MaxRetries int
}

// NewAnthropic returns an adapter for the given account.
func NewAnthropic(opts AnthropicOptions) *Anthropic {
	clientOptions := []option.RequestOption{
		// The kernel is configured by config.yaml and its secrets alone: no
		// environment variable may redirect requests or add credentials.
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(opts.APIKey),
	}
	if opts.BaseURL != "" {
		clientOptions = append(clientOptions, option.WithBaseURL(opts.BaseURL))
	}
	if opts.MaxRetries != 0 {
		clientOptions = append(clientOptions, option.WithMaxRetries(max(opts.MaxRetries, 0)))
	}
	return &Anthropic{
		client:    anthropic.NewClient(clientOptions...),
		longCache: opts.CacheTTL >= time.Hour,
	}
}

// Kind implements Provider.
func (a *Anthropic) Kind() string { return KindAnthropic }

// Complete implements Provider. The answer is streamed and assembled here,
// because a long answer sent in one piece can outlast an HTTP timeout.
func (a *Anthropic) Complete(ctx context.Context, req Request) (Response, error) {
	params, err := a.params(req)
	if err != nil {
		return Response{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, requestDeadline)
	defer cancel()

	stream := a.client.Messages.NewStreaming(ctx, params)
	defer stream.Close()

	var message anthropic.Message
	for stream.Next() {
		if err := message.Accumulate(stream.Current()); err != nil {
			return Response{}, &Error{Kind: ErrTransient, Message: "reading the model's answer: " + err.Error()}
		}
	}
	if err := stream.Err(); err != nil {
		return Response{}, classify(ctx, err)
	}
	return a.response(message)
}

// params translates a neutral request into the API's.
func (a *Anthropic) params(req Request) (anthropic.MessageNewParams, error) {
	params := anthropic.MessageNewParams{
		Model:     req.Model,
		MaxTokens: int64(req.MaxTokens),
	}
	if params.MaxTokens <= 0 {
		params.MaxTokens = defaultMaxTokens
	}

	for _, block := range req.System {
		if block.Text == "" {
			continue
		}
		text := anthropic.TextBlockParam{Text: block.Text}
		if block.Cache {
			text.CacheControl = a.prefixCache()
		}
		params.System = append(params.System, text)
	}

	for _, tool := range req.Tools {
		if !json.Valid(tool.Schema) {
			return params, &Error{Kind: ErrRejected, Message: fmt.Sprintf("tool %s has an invalid argument schema", tool.Name)}
		}
		params.Tools = append(params.Tools, anthropic.ToolUnionParam{OfTool: &anthropic.ToolParam{
			Name:        tool.Name,
			Description: anthropic.String(tool.Description),
			InputSchema: param.Override[anthropic.ToolInputSchemaParam](tool.Schema),
		}})
	}

	for _, message := range req.Messages {
		blocks, err := a.blocks(message.Blocks)
		if err != nil {
			return params, err
		}
		if len(blocks) == 0 {
			continue
		}
		if message.Role == RoleAssistant {
			params.Messages = append(params.Messages, anthropic.NewAssistantMessage(blocks...))
		} else {
			params.Messages = append(params.Messages, anthropic.NewUserMessage(blocks...))
		}
	}

	if req.Effort != "" {
		params.OutputConfig.Effort = anthropic.OutputConfigEffort(req.Effort)
	}
	if len(req.JSONSchema) > 0 {
		// Sent as written, in the order of its fields, which the SDK's own
		// map would lose.
		params.OutputConfig.Format = param.Override[anthropic.JSONOutputFormatParam](
			json.RawMessage(`{"type":"json_schema","schema":` + string(req.JSONSchema) + `}`))
	}
	if req.CacheTail {
		// A top-level marker caches up to the last block of the request,
		// with the short lifetime: it only has to survive until the next
		// step of the same loop.
		params.CacheControl = anthropic.NewCacheControlEphemeralParam()
	}
	return params, nil
}

// prefixCache is the cache marker for content that outlives a single task.
func (a *Anthropic) prefixCache() anthropic.CacheControlEphemeralParam {
	if a.longCache {
		return anthropic.CacheControlEphemeralParam{TTL: anthropic.CacheControlEphemeralTTLTTL1h}
	}
	return anthropic.NewCacheControlEphemeralParam()
}

func (a *Anthropic) blocks(blocks []Block) ([]anthropic.ContentBlockParamUnion, error) {
	var out []anthropic.ContentBlockParamUnion
	for _, block := range blocks {
		// A block this API produced goes back exactly as it came. That is
		// required for thinking blocks, whose signature covers their content.
		if len(block.Raw) > 0 && block.Origin == KindAnthropic {
			var original anthropic.ContentBlockParamUnion
			if err := json.Unmarshal(block.Raw, &original); err != nil {
				return nil, &Error{Kind: ErrRejected, Message: "a stored model block could not be replayed: " + err.Error()}
			}
			out = append(out, original)
			continue
		}

		switch block.Type {
		case BlockText:
			if block.Text == "" {
				continue
			}
			text := anthropic.TextBlockParam{Text: block.Text}
			if block.Cache {
				text.CacheControl = a.prefixCache()
			}
			out = append(out, anthropic.ContentBlockParamUnion{OfText: &text})
		case BlockImage:
			out = append(out, anthropic.NewImageBlockBase64(block.MediaType, block.Data))
		case BlockToolUse:
			input := block.Input
			if len(input) == 0 {
				input = json.RawMessage("{}")
			}
			out = append(out, anthropic.NewToolUseBlock(block.ToolID, input, block.ToolName))
		case BlockToolResult:
			out = append(out, anthropic.ContentBlockParamUnion{OfToolResult: toolResult(block)})
		case BlockThinking:
			// Reasoning from another provider means nothing here.
		default:
			return nil, &Error{Kind: ErrRejected, Message: fmt.Sprintf("unknown block type %q", block.Type)}
		}
	}
	return out, nil
}

func toolResult(block Block) *anthropic.ToolResultBlockParam {
	result := &anthropic.ToolResultBlockParam{ToolUseID: block.ToolID}
	if block.IsError {
		result.IsError = anthropic.Bool(true)
	}
	for _, part := range block.Content {
		switch part.Type {
		case BlockText:
			if part.Text != "" {
				result.Content = append(result.Content, anthropic.ToolResultBlockParamContentUnion{
					OfText: &anthropic.TextBlockParam{Text: part.Text},
				})
			}
		case BlockImage:
			result.Content = append(result.Content, anthropic.ToolResultBlockParamContentUnion{
				OfImage: &anthropic.ImageBlockParam{Source: anthropic.ImageBlockParamSourceUnion{
					OfBase64: &anthropic.Base64ImageSourceParam{
						MediaType: anthropic.Base64ImageSourceMediaType(part.MediaType),
						Data:      part.Data,
					},
				}},
			})
		}
	}
	return result
}

// response translates the API's answer into the neutral form.
func (a *Anthropic) response(message anthropic.Message) (Response, error) {
	response := Response{
		Model: message.Model,
		Usage: Usage{
			Input:          message.Usage.InputTokens,
			Output:         message.Usage.OutputTokens,
			CacheRead:      message.Usage.CacheReadInputTokens,
			CacheWrite:     message.Usage.CacheCreationInputTokens,
			CacheWriteLong: message.Usage.CacheCreation.Ephemeral1hInputTokens,
		},
	}

	switch message.StopReason {
	case anthropic.StopReasonEndTurn, anthropic.StopReasonStopSequence:
		response.Stop = StopEnd
	case anthropic.StopReasonToolUse:
		response.Stop = StopToolUse
	case anthropic.StopReasonMaxTokens:
		response.Stop = StopMaxTokens
	case anthropic.StopReasonRefusal:
		response.Stop = StopRefusal
		response.Refusal = strings.TrimSpace(string(message.StopDetails.Category) + ": " + message.StopDetails.Explanation)
		response.Refusal = strings.Trim(response.Refusal, ": ")
	default:
		response.Stop = StopOther
	}

	for _, content := range message.Content {
		// The request form of the block is what gets stored and replayed.
		raw, err := json.Marshal(content.ToParam())
		if err != nil {
			return Response{}, &Error{Kind: ErrTransient, Message: "encoding the model's answer: " + err.Error()}
		}
		block := Block{Raw: raw, Origin: KindAnthropic}

		switch variant := content.AsAny().(type) {
		case anthropic.TextBlock:
			block.Type, block.Text = BlockText, variant.Text
		case anthropic.ToolUseBlock:
			block.Type, block.ToolID, block.ToolName = BlockToolUse, variant.ID, variant.Name
			block.Input = json.RawMessage(variant.Input)
			if len(block.Input) == 0 {
				block.Input = json.RawMessage("{}")
			}
		case anthropic.ThinkingBlock, anthropic.RedactedThinkingBlock:
			block.Type = BlockThinking
		default:
			// Blocks from server-side tools, which the kernel does not use,
			// are kept only so the turn can be replayed whole.
			block.Type = BlockThinking
		}
		response.Blocks = append(response.Blocks, block)
	}
	// An answer cut off at the output limit ends wherever the limit fell. A
	// tool call that was being written then has arguments that are missing
	// or incomplete; it is dropped, so no caller can run it by mistake.
	if last := len(response.Blocks) - 1; response.Stop == StopMaxTokens && last >= 0 && response.Blocks[last].Type == BlockToolUse {
		response.Blocks = response.Blocks[:last]
	}
	return response, nil
}

// classify turns an SDK error into one the kernel can act on.
func classify(ctx context.Context, err error) error {
	// A cancelled task is not a provider failure.
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
		return ctxErr
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}

	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) {
		// No response at all: the network, DNS or TLS failed.
		return &Error{Kind: ErrTransient, Message: "the model provider could not be reached: " + err.Error()}
	}

	message := apiErr.Message
	if message == "" {
		message = fmt.Sprintf("the model provider answered with status %d", apiErr.StatusCode)
	}
	failure := &Error{Kind: ErrRejected, Status: apiErr.StatusCode, Message: message}

	switch status := apiErr.StatusCode; {
	case status == 400 && strings.Contains(message, staleThinkingMarker):
		failure.Kind = ErrStaleThinking
	case status == 429 && string(apiErr.ErrorCode()) == spendCapCode:
		// The account's spend cap: waiting or switching model will not help.
	case status == 408, status == 409, status == 429, status >= 500:
		failure.Kind = ErrTransient
	}
	return failure
}
