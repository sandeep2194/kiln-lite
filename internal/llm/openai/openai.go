// Package openai implements llm.Provider for OpenAI-compatible Chat
// Completions endpoints (OpenAI itself, and any server that speaks the same
// wire format).
package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/sandeep2194/kiln-lite/internal/llm"
)

const (
	defaultBaseURL = "https://api.openai.com/v1"
	errBodyLimit   = 2048
)

// Config configures the provider.
type Config struct {
	APIKey  string
	Model   string
	BaseURL string // up to and including /v1; empty means api.openai.com
	Client  *http.Client
}

// Provider talks to /chat/completions.
type Provider struct {
	cfg Config
}

// New validates cfg and returns a provider.
func New(cfg Config) (*Provider, error) {
	if cfg.Model == "" {
		return nil, errors.New("openai: model is required")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultBaseURL
		if cfg.APIKey == "" {
			return nil, errors.New("openai: API key is required for the public endpoint")
		}
	}
	if cfg.Client == nil {
		cfg.Client = llm.NewHTTPClient()
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &Provider{cfg: cfg}, nil
}

// Name implements llm.Provider.
func (p *Provider) Name() string { return "openai" }

// Stream implements llm.Provider.
func (p *Provider) Stream(ctx context.Context, req llm.Request, onText func(string)) (*llm.Response, error) {
	body, err := json.Marshal(buildBody(p.cfg.Model, req))
	if err != nil {
		return nil, fmt.Errorf("openai: encode request: %w", err)
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("openai: build request: %w", err)
	}
	hreq.Header.Set("content-type", "application/json")
	if p.cfg.APIKey != "" {
		hreq.Header.Set("authorization", "Bearer "+p.cfg.APIKey)
	}
	resp, err := p.cfg.Client.Do(hreq)
	if err != nil {
		return nil, llm.TransportError(ctx, p.Name(), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		excerpt, _ := io.ReadAll(io.LimitReader(resp.Body, errBodyLimit)) // best effort: the status already tells the story
		return nil, llm.StatusError(p.Name(), resp.StatusCode, llm.ParseRetryAfter(resp.Header.Get("Retry-After")), string(excerpt))
	}
	out, err := readStream(ctx, resp.Body, onText)
	if err != nil {
		return nil, err
	}
	out.Provider = p.Name()
	return out, nil
}

type wireRequest struct {
	Model         string         `json:"model"`
	Messages      []wireMessage  `json:"messages"`
	Tools         []wireTool     `json:"tools,omitempty"`
	MaxTokens     int            `json:"max_tokens,omitempty"`
	Stream        bool           `json:"stream"`
	StreamOptions map[string]any `json:"stream_options,omitempty"`
}

type wireMessage struct {
	Role       string         `json:"role"`
	Content    *string        `json:"content"`
	ToolCalls  []wireToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
}

type wireToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function wireFunction `json:"function"`
}

type wireFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type wireTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

func buildBody(model string, req llm.Request) wireRequest {
	w := wireRequest{
		Model: model, MaxTokens: req.MaxTokens, Stream: true,
		StreamOptions: map[string]any{"include_usage": true},
	}
	if req.System != "" {
		w.Messages = append(w.Messages, wireMessage{Role: "system", Content: &req.System})
	}
	for _, m := range req.Messages {
		w.Messages = append(w.Messages, convertMessage(m)...)
	}
	for _, t := range req.Tools {
		var wt wireTool
		wt.Type = "function"
		wt.Function.Name, wt.Function.Description, wt.Function.Parameters = t.Name, t.Description, t.Schema
		w.Tools = append(w.Tools, wt)
	}
	return w
}

// convertMessage maps one neutral message to one or more wire messages: tool
// results become one "tool" message each, text and tool calls share one
// assistant message.
func convertMessage(m llm.Message) []wireMessage {
	var out []wireMessage
	var text strings.Builder
	var calls []wireToolCall
	for _, b := range m.Content {
		switch b.Type {
		case llm.BlockText:
			text.WriteString(b.Text)
		case llm.BlockToolUse:
			args := string(b.Input)
			if args == "" {
				args = "{}"
			}
			calls = append(calls, wireToolCall{ID: b.ID, Type: "function", Function: wireFunction{Name: b.Name, Arguments: args}})
		case llm.BlockToolResult:
			content := b.Text
			if b.IsError {
				content = "error: " + content
			}
			out = append(out, wireMessage{Role: "tool", Content: &content, ToolCallID: b.ID})
		}
	}
	if text.Len() > 0 || len(calls) > 0 {
		s := text.String()
		msg := wireMessage{Role: string(m.Role), Content: &s, ToolCalls: calls}
		if len(calls) > 0 && s == "" {
			msg.Content = nil
		}
		// Tool results must directly follow the assistant tool calls, and
		// user text goes after them.
		if m.Role == llm.RoleUser {
			out = append(out, msg)
		} else {
			out = append([]wireMessage{msg}, out...)
		}
	}
	return out
}
