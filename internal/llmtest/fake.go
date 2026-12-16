// Package llmtest provides a scripted llm.Provider for deterministic tests.
package llmtest

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/sandeep2194/kiln-lite/internal/llm"
)

// Step is one scripted reply: either Err, or Text and ToolCalls.
type Step struct {
	Text      string
	ToolCalls []Call
	// Err, when set, is returned after Text (if any) has been streamed,
	// modelling a connection that dies mid-answer.
	Err error
}

// Call is a scripted tool call.
type Call struct {
	ID    string
	Name  string
	Input string // raw JSON
}

// Provider replays its steps in order and records every request it receives.
type Provider struct {
	name  string
	mu    sync.Mutex
	steps []Step
	reqs  []llm.Request
}

// New returns a provider named name that replays steps.
func New(name string, steps ...Step) *Provider {
	return &Provider{name: name, steps: steps}
}

// Name implements llm.Provider.
func (p *Provider) Name() string { return p.name }

// Requests returns a copy of the requests seen so far.
func (p *Provider) Requests() []llm.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]llm.Request(nil), p.reqs...)
}

// Stream implements llm.Provider. Running out of steps is an error, so a loop
// that calls the model more often than the test expects fails loudly.
func (p *Provider) Stream(ctx context.Context, req llm.Request, onText func(string)) (*llm.Response, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	if len(p.steps) == 0 {
		p.mu.Unlock()
		return nil, fmt.Errorf("llmtest %s: no scripted step left (call %d)", p.name, len(p.reqs))
	}
	step := p.steps[0]
	p.steps = p.steps[1:]
	p.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, &llm.Error{Provider: p.name, Kind: llm.KindCanceled, Err: err}
	}
	if step.Text != "" && onText != nil {
		onText(step.Text)
	}
	if step.Err != nil {
		return nil, step.Err
	}
	msg := llm.Message{Role: llm.RoleAssistant}
	if step.Text != "" {
		msg.Content = append(msg.Content, llm.Block{Type: llm.BlockText, Text: step.Text})
	}
	for _, c := range step.ToolCalls {
		msg.Content = append(msg.Content, llm.Block{Type: llm.BlockToolUse, ID: c.ID, Name: c.Name, Input: json.RawMessage(c.Input)})
	}
	stop := llm.StopEnd
	if len(step.ToolCalls) > 0 {
		stop = llm.StopToolUse
	}
	return &llm.Response{Message: msg, StopReason: stop, Provider: p.name}, nil
}
