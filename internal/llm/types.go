// Package llm defines the provider-neutral conversation model and the
// Provider interface that the agent loop talks to.
package llm

import (
	"context"
	"encoding/json"
	"fmt"
)

// Role identifies who authored a message.
type Role string

// Message roles. Tool results travel in user messages, as blocks.
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// BlockType identifies the kind of content a Block carries.
type BlockType string

// Block types.
const (
	BlockText       BlockType = "text"
	BlockToolUse    BlockType = "tool_use"
	BlockToolResult BlockType = "tool_result"
)

// Block is one piece of message content. Which fields are meaningful depends
// on Type: Text for text, ID/Name/Input for tool_use, ID/Text/IsError for
// tool_result (ID then names the tool_use it answers).
type Block struct {
	Type    BlockType       `json:"type"`
	Text    string          `json:"text,omitempty"`
	ID      string          `json:"id,omitempty"`
	Name    string          `json:"name,omitempty"`
	Input   json.RawMessage `json:"input,omitempty"`
	IsError bool            `json:"is_error,omitempty"`
}

// Message is one conversation turn.
type Message struct {
	Role    Role    `json:"role"`
	Content []Block `json:"content"`
}

// Validate reports whether the message is well formed.
func (m Message) Validate() error {
	switch m.Role {
	case RoleUser, RoleAssistant:
	default:
		return fmt.Errorf("unknown role %q", m.Role)
	}
	for i, b := range m.Content {
		switch b.Type {
		case BlockText, BlockToolUse, BlockToolResult:
		default:
			return fmt.Errorf("block %d: unknown type %q", i, b.Type)
		}
	}
	return nil
}

// Text joins the message's text blocks.
func (m Message) Text() string {
	var s string
	for _, b := range m.Content {
		if b.Type == BlockText {
			s += b.Text
		}
	}
	return s
}

// ToolUses returns the tool_use blocks of the message in order.
func (m Message) ToolUses() []Block {
	var out []Block
	for _, b := range m.Content {
		if b.Type == BlockToolUse {
			out = append(out, b)
		}
	}
	return out
}

// TextMessage builds a single-text-block message.
func TextMessage(role Role, text string) Message {
	return Message{Role: role, Content: []Block{{Type: BlockText, Text: text}}}
}

// ToolSpec advertises a tool to the model. Schema is a JSON Schema object.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

// Request is one model call.
type Request struct {
	System    string
	Messages  []Message
	Tools     []ToolSpec
	MaxTokens int
}

// StopReason says why the model stopped.
type StopReason string

// Stop reasons, normalised across providers.
const (
	StopEnd       StopReason = "end"
	StopToolUse   StopReason = "tool_use"
	StopMaxTokens StopReason = "max_tokens"
)

// Usage counts tokens for one call.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// Response is the fully assembled result of a streamed call.
type Response struct {
	Message    Message
	StopReason StopReason
	Usage      Usage
	// Provider names the provider that produced the response.
	Provider string
}

// Provider streams one model call. onText receives text deltas as they
// arrive (it may be nil); the returned Response holds the complete message.
// An implementation must honour ctx cancellation and return *Error for
// failures it can classify.
type Provider interface {
	Name() string
	Stream(ctx context.Context, req Request, onText func(string)) (*Response, error)
}
