// Package tools holds the tools the agent can call: file read/write/edit and a
// sandboxed shell.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/sandeep2194/kiln-lite/internal/llm"
)

// Tool is something the model can call.
type Tool interface {
	Spec() llm.ToolSpec
	// Run executes the call. A returned error is reported to the model as a
	// failed tool result, not as a crash of the agent.
	Run(ctx context.Context, input json.RawMessage) (string, error)
}

// Registry holds tools by name.
type Registry struct {
	tools map[string]Tool
}

// NewRegistry builds a registry; names must be unique.
func NewRegistry(ts ...Tool) (*Registry, error) {
	r := &Registry{tools: map[string]Tool{}}
	for _, t := range ts {
		if err := r.Add(t); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Add registers a tool.
func (r *Registry) Add(t Tool) error {
	name := t.Spec().Name
	if name == "" {
		return errors.New("tool has no name")
	}
	if _, dup := r.tools[name]; dup {
		return fmt.Errorf("duplicate tool %q", name)
	}
	r.tools[name] = t
	return nil
}

// Get finds a tool by name.
func (r *Registry) Get(name string) (Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

// Specs lists the tool specs sorted by name, so requests are stable.
func (r *Registry) Specs() []llm.ToolSpec {
	specs := make([]llm.ToolSpec, 0, len(r.tools))
	for _, t := range r.tools {
		specs = append(specs, t.Spec())
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
	return specs
}

// decode parses tool input strictly: unknown fields are an error the model can
// read and correct, rather than being silently ignored.
func decode(input json.RawMessage, v any) error {
	if len(bytes.TrimSpace(input)) == 0 {
		input = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid input: %w", err)
	}
	return nil
}

// clip shortens s to at most limit bytes on a rune boundary and says so.
func clip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !isRuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n[output cut: %d of %d bytes shown]", cut, len(s))
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }
