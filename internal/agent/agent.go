// Package agent runs the conversation loop: call the model, execute the tool
// calls it asks for, feed the results back, repeat until it answers in plain
// text.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sandeep2194/kiln-lite/internal/llm"
	"github.com/sandeep2194/kiln-lite/internal/tools"
)

// DefaultMaxTurns bounds model calls per Run so a confused model cannot loop
// (and bill) forever.
const DefaultMaxTurns = 25

// ErrMaxTurns means the model was still calling tools after MaxTurns calls.
var ErrMaxTurns = errors.New("turn limit reached")

// EventKind says what an Event reports.
type EventKind string

// Event kinds.
const (
	EventText       EventKind = "text"        // a streamed text delta
	EventToolCall   EventKind = "tool_call"   // the model asked for a tool
	EventToolResult EventKind = "tool_result" // the tool finished
)

// Event is a progress notification for a UI.
type Event struct {
	Kind    EventKind
	Text    string          // delta, or tool output
	Tool    string          // tool name, for tool events
	Input   json.RawMessage // tool arguments, for EventToolCall
	IsError bool            // for EventToolResult
}

// Recorder persists messages as they join the conversation.
type Recorder interface {
	Record(llm.Message) error
}

// Agent drives one conversation. Its fields are read-only once Run starts.
type Agent struct {
	Provider  llm.Provider
	Tools     *tools.Registry
	System    string
	MaxTurns  int // default DefaultMaxTurns
	MaxTokens int // per model call; provider default when zero
	OnEvent   func(Event)
	Recorder  Recorder
}

// Run appends prompt to history, loops until the model stops asking for tools,
// and returns the extended history. On error the returned history still holds
// everything that happened so far, with every tool call answered (unless the
// transcript itself failed to write), so the caller can retry or continue.
func (a *Agent) Run(ctx context.Context, history []llm.Message, prompt string) ([]llm.Message, error) {
	msgs := slices.Clone(history)
	add := func(m llm.Message) error {
		msgs = append(msgs, m)
		if a.Recorder != nil {
			if err := a.Recorder.Record(m); err != nil {
				return fmt.Errorf("record transcript: %w", err)
			}
		}
		return nil
	}
	if err := add(llm.TextMessage(llm.RoleUser, prompt)); err != nil {
		return msgs, err
	}
	maxTurns := a.MaxTurns
	if maxTurns <= 0 {
		maxTurns = DefaultMaxTurns
	}
	for range maxTurns {
		resp, err := a.Provider.Stream(ctx, a.request(msgs), a.onText)
		if err != nil {
			return msgs, fmt.Errorf("model call: %w", err)
		}
		if err := add(resp.Message); err != nil {
			return msgs, err
		}
		uses := resp.Message.ToolUses()
		if len(uses) == 0 {
			return msgs, nil
		}
		results := a.runTools(ctx, uses)
		if err := add(llm.Message{Role: llm.RoleUser, Content: results}); err != nil {
			return msgs, err
		}
		if err := ctx.Err(); err != nil {
			return msgs, err
		}
	}
	return msgs, fmt.Errorf("%w (%d model calls)", ErrMaxTurns, maxTurns)
}

func (a *Agent) request(msgs []llm.Message) llm.Request {
	return llm.Request{System: a.System, Messages: msgs, Tools: a.Tools.Specs(), MaxTokens: a.MaxTokens}
}

func (a *Agent) onText(s string) { a.emit(Event{Kind: EventText, Text: s}) }

func (a *Agent) emit(e Event) {
	if a.OnEvent != nil {
		a.OnEvent(e)
	}
}

// runTools executes the calls in order. Every call gets a result block, even
// after cancellation, because providers reject a history with unanswered
// tool calls.
func (a *Agent) runTools(ctx context.Context, uses []llm.Block) []llm.Block {
	results := make([]llm.Block, 0, len(uses))
	for _, u := range uses {
		a.emit(Event{Kind: EventToolCall, Tool: u.Name, Input: u.Input})
		text, isErr := a.runTool(ctx, u)
		a.emit(Event{Kind: EventToolResult, Tool: u.Name, Text: text, IsError: isErr})
		results = append(results, llm.Block{Type: llm.BlockToolResult, ID: u.ID, Text: text, IsError: isErr})
	}
	return results
}

func (a *Agent) runTool(ctx context.Context, u llm.Block) (string, bool) {
	if err := ctx.Err(); err != nil {
		return "cancelled before running", true
	}
	tool, ok := a.Tools.Get(u.Name)
	if !ok {
		return fmt.Sprintf("unknown tool %q", u.Name), true
	}
	out, err := tool.Run(ctx, u.Input)
	if err != nil {
		return err.Error(), true
	}
	return out, false
}
