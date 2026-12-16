// Package anthropic implements llm.Provider for the Anthropic Messages API.
package anthropic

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
	defaultBaseURL   = "https://api.anthropic.com"
	apiVersion       = "2023-06-01"
	defaultMaxTokens = 8192
	errBodyLimit     = 2048
)

// Config configures the provider.
type Config struct {
	APIKey  string
	Model   string
	BaseURL string // empty means the public API
	Client  *http.Client
}

// Provider talks to the Messages API.
type Provider struct {
	cfg Config
}

// New validates cfg and returns a provider.
func New(cfg Config) (*Provider, error) {
	if cfg.APIKey == "" {
		return nil, errors.New("anthropic: API key is required")
	}
	if cfg.Model == "" {
		return nil, errors.New("anthropic: model is required")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultBaseURL
	}
	if cfg.Client == nil {
		cfg.Client = llm.NewHTTPClient()
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &Provider{cfg: cfg}, nil
}

// Name implements llm.Provider.
func (p *Provider) Name() string { return "anthropic" }

// Stream implements llm.Provider.
func (p *Provider) Stream(ctx context.Context, req llm.Request, onText func(string)) (*llm.Response, error) {
	body, err := json.Marshal(buildBody(p.cfg.Model, req))
	if err != nil {
		return nil, fmt.Errorf("anthropic: encode request: %w", err)
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.BaseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("anthropic: build request: %w", err)
	}
	hreq.Header.Set("content-type", "application/json")
	hreq.Header.Set("x-api-key", p.cfg.APIKey)
	hreq.Header.Set("anthropic-version", apiVersion)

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
	Model     string        `json:"model"`
	MaxTokens int           `json:"max_tokens"`
	System    string        `json:"system,omitempty"`
	Messages  []wireMessage `json:"messages"`
	Tools     []wireTool    `json:"tools,omitempty"`
	Stream    bool          `json:"stream"`
}

type wireMessage struct {
	Role    llm.Role    `json:"role"`
	Content []wireBlock `json:"content"`
}

type wireBlock struct {
	Type      llm.BlockType   `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

type wireTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

func buildBody(model string, req llm.Request) wireRequest {
	w := wireRequest{Model: model, MaxTokens: req.MaxTokens, System: req.System, Stream: true}
	if w.MaxTokens <= 0 {
		w.MaxTokens = defaultMaxTokens
	}
	for _, m := range req.Messages {
		wm := wireMessage{Role: m.Role, Content: make([]wireBlock, 0, len(m.Content))}
		for _, b := range m.Content {
			switch b.Type {
			case llm.BlockText:
				wm.Content = append(wm.Content, wireBlock{Type: b.Type, Text: b.Text})
			case llm.BlockToolUse:
				in := b.Input
				if len(in) == 0 {
					in = json.RawMessage(`{}`)
				}
				wm.Content = append(wm.Content, wireBlock{Type: b.Type, ID: b.ID, Name: b.Name, Input: in})
			case llm.BlockToolResult:
				wm.Content = append(wm.Content, wireBlock{Type: b.Type, ToolUseID: b.ID, Content: b.Text, IsError: b.IsError})
			}
		}
		w.Messages = append(w.Messages, wm)
	}
	for _, t := range req.Tools {
		w.Tools = append(w.Tools, wireTool{Name: t.Name, Description: t.Description, InputSchema: t.Schema})
	}
	return w
}
