// Package provider is the kernel's only door to language models.
//
// The rest of the kernel speaks the neutral vocabulary in this file and asks
// for a role ("default", "fast"), never a model. A Provider adapter turns a
// Request into one vendor's API call; Roles picks the model, falls back down
// the role's list when one fails, and prices the result.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// Role says who wrote a message.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// BlockType is the kind of content a Block carries.
type BlockType string

const (
	BlockText       BlockType = "text"
	BlockImage      BlockType = "image"
	BlockToolUse    BlockType = "tool_use"
	BlockToolResult BlockType = "tool_result"
	// BlockThinking is a model's reasoning. Its content is opaque: it lives
	// in Raw and must be sent back exactly as it was received.
	BlockThinking BlockType = "thinking"
)

// Block is one piece of a message. Which fields are set depends on Type.
type Block struct {
	Type BlockType `json:"type"`

	// Text is the content of a text block.
	Text string `json:"text,omitempty"`

	// MediaType and Data (base64) are the content of an image block.
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`

	// ToolID, ToolName and Input describe a tool call the model wants made.
	// A tool result repeats the ToolID it answers.
	ToolID   string          `json:"tool_id,omitempty"`
	ToolName string          `json:"tool_name,omitempty"`
	Input    json.RawMessage `json:"input,omitempty"`

	// Content and IsError are the outcome of a tool call.
	Content []Block `json:"content,omitempty"`
	IsError bool    `json:"is_error,omitempty"`

	// Cache marks the end of a stretch of context that stays the same
	// between requests, so the provider may cache everything up to here.
	Cache bool `json:"cache,omitempty"`

	// Raw is the block exactly as the provider named in Origin returned it.
	// When a message goes back to that provider the adapter replays Raw
	// instead of rebuilding the block, which keeps signed content such as
	// thinking blocks valid.
	Raw    json.RawMessage `json:"raw,omitempty"`
	Origin string          `json:"origin,omitempty"`
}

// Text returns a text block.
func Text(text string) Block { return Block{Type: BlockText, Text: text} }

// ToolResult returns the result of the tool call with the given id.
func ToolResult(toolID string, isError bool, content ...Block) Block {
	return Block{Type: BlockToolResult, ToolID: toolID, IsError: isError, Content: content}
}

// Message is one turn of a conversation.
type Message struct {
	Role   Role    `json:"role"`
	Blocks []Block `json:"blocks"`
}

// UserText returns a user message holding one text block.
func UserText(text string) Message {
	return Message{Role: RoleUser, Blocks: []Block{Text(text)}}
}

// Text joins the message's text blocks, one per line.
func (m Message) Text() string {
	text := ""
	for _, block := range m.Blocks {
		if block.Type != BlockText || block.Text == "" {
			continue
		}
		if text != "" {
			text += "\n"
		}
		text += block.Text
	}
	return text
}

// ToolUses returns the tool calls in the message, in order.
func (m Message) ToolUses() []Block {
	var calls []Block
	for _, block := range m.Blocks {
		if block.Type == BlockToolUse {
			calls = append(calls, block)
		}
	}
	return calls
}

// WithoutThinking returns the messages with every thinking block removed and
// the replayable originals of the remaining blocks dropped. It is the
// recovery for a provider that refuses thinking blocks whose conversation
// changed under them.
func WithoutThinking(messages []Message) []Message {
	out := make([]Message, 0, len(messages))
	for _, message := range messages {
		kept := make([]Block, 0, len(message.Blocks))
		for _, block := range message.Blocks {
			if block.Type == BlockThinking {
				continue
			}
			block.Raw, block.Origin = nil, ""
			kept = append(kept, block)
		}
		if len(kept) > 0 {
			out = append(out, Message{Role: message.Role, Blocks: kept})
		}
	}
	return out
}

// SystemBlock is one part of the system prompt.
type SystemBlock struct {
	Text string
	// Cache marks the end of the fixed prefix (see Block.Cache).
	Cache bool
}

// ToolDef describes a tool the model may call.
type ToolDef struct {
	Name        string
	Description string
	// Schema is the JSON Schema of the tool's arguments, an object schema.
	Schema json.RawMessage
}

// Request is one call to a model.
type Request struct {
	// Model is filled in by Roles; callers leave it empty.
	Model    string
	System   []SystemBlock
	Tools    []ToolDef
	Messages []Message
	// MaxTokens bounds the answer; Roles fills in all the model can
	// write when it is zero.
	MaxTokens int
	// Effort is the reasoning effort ("low" … "max"); empty means the
	// provider's default. Roles fills it in from the configuration.
	Effort string
	// JSONSchema, when set, makes the model answer with one JSON document
	// that follows this schema. It is written once, by Ask, with each
	// object's fields in the order the model is to write them
	// (orderedSchema); every provider sends it as it is, so the order is
	// the same whichever answers.
	JSONSchema json.RawMessage
	// CacheTail asks the provider to also cache up to the end of the last
	// message, briefly. A tool loop sets it so each step re-reads the
	// previous ones from the cache.
	CacheTail bool
}

// StopReason says why a model stopped writing.
type StopReason string

const (
	StopEnd       StopReason = "end"        // it finished its answer
	StopToolUse   StopReason = "tool_use"   // it wants tools run
	StopMaxTokens StopReason = "max_tokens" // it hit the output limit
	StopRefusal   StopReason = "refusal"    // a safety system declined
	StopOther     StopReason = "other"
)

// Usage is what a call consumed, as reported by the provider.
type Usage struct {
	Input  int64 // input tokens that were neither read from nor written to the cache
	Output int64
	// CacheRead is input served from the cache.
	CacheRead int64
	// CacheWrite is input written to the cache; CacheWriteLong is the part
	// of it written with the long (one hour) lifetime.
	CacheWrite     int64
	CacheWriteLong int64
}

// Fresh is the number of tokens the model processed for the first time.
// Cache reads are left out: they re-read tokens that were counted when they
// were written, and counting them again would exhaust a task's limit after a
// few steps.
func (u Usage) Fresh() int64 { return u.Input + u.CacheWrite + u.Output }

// Response is a model's answer.
type Response struct {
	// Model is the model that actually answered.
	Model  string
	Blocks []Block
	Stop   StopReason
	// Refusal explains a StopRefusal, when the provider says why.
	Refusal string
	Usage   Usage
}

// Message returns the response as an assistant turn, ready to append to the
// conversation.
func (r Response) Message() Message { return Message{Role: RoleAssistant, Blocks: r.Blocks} }

// Text joins the response's text blocks.
func (r Response) Text() string { return r.Message().Text() }

// Provider is one model vendor's API.
type Provider interface {
	// Kind identifies the API family; it is what Block.Origin is set to.
	Kind() string
	// Complete sends the request and waits for the whole answer.
	Complete(ctx context.Context, req Request) (Response, error)
}

// ErrorKind classifies a failed call by what the caller can do about it.
type ErrorKind int

const (
	// ErrTransient: the provider is overloaded, rate limited or unreachable.
	// Another model, or the same one later, may work.
	ErrTransient ErrorKind = iota
	// ErrRejected: the request itself is wrong, or not allowed.
	ErrRejected
	// ErrStaleThinking: the conversation carries thinking blocks that no
	// longer match it. Retrying with WithoutThinking(messages) works.
	ErrStaleThinking
)

// Error is a failed call to a provider.
type Error struct {
	Kind    ErrorKind
	Status  int // HTTP status, 0 for a network failure
	Message string
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return e.Message
	}
	return fmt.Sprintf("%s (HTTP %d)", e.Message, e.Status)
}

// IsStaleThinking reports whether err asks for the WithoutThinking retry.
func IsStaleThinking(err error) bool {
	var perr *Error
	return errors.As(err, &perr) && perr.Kind == ErrStaleThinking
}

// CharsPerToken is a common average for mixed text, for estimates.
const CharsPerToken = 4

// What EstimateTokens counts beside a block's text.
const (
	imageTokens   = 1200 // a downscaled screenshot or preview
	blockOverhead = 8
)

// TextBytes is the most text one block may hold and still be estimated at
// no more than tokens (EstimateTokens): how a bound in tokens becomes one
// in bytes.
func TextBytes(tokens int) int { return max(tokens-blockOverhead, 0) * CharsPerToken }

// EstimateTokens gives a rough size of some content in tokens. It is used
// for budgeting context, never for billing: providers report real usage.
func EstimateTokens(blocks []Block) int {
	total := 0
	for _, block := range blocks {
		total += blockOverhead
		switch block.Type {
		case BlockImage:
			total += imageTokens
		case BlockToolResult:
			total += EstimateTokens(block.Content)
		case BlockThinking:
			// Reasoning is replayed opaquely; its stored form is a fair proxy.
			total += len(block.Raw) / CharsPerToken
		default:
			total += (len(block.Text) + len(block.Input) + len(block.ToolName)) / CharsPerToken
		}
	}
	return total
}

// EstimateMessages is EstimateTokens over whole messages.
func EstimateMessages(messages []Message) int {
	total := 0
	for _, message := range messages {
		total += EstimateTokens(message.Blocks)
	}
	return total
}
