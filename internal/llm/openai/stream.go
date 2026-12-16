package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/sandeep2194/kiln-lite/internal/llm"
)

type chunk struct {
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type pendingCall struct {
	id, name string
	args     strings.Builder
}

func readStream(ctx context.Context, body io.Reader, onText func(string)) (*llm.Response, error) {
	var (
		text   strings.Builder
		calls  = map[int]*pendingCall{}
		out    = &llm.Response{StopReason: llm.StopEnd}
		finish string
		done   bool
	)
	err := llm.ReadSSE(body, func(ev llm.SSEEvent) error {
		if strings.TrimSpace(ev.Data) == "[DONE]" {
			done = true
			return nil
		}
		var c chunk
		if err := json.Unmarshal([]byte(ev.Data), &c); err != nil {
			return fmt.Errorf("decode chunk: %w", err)
		}
		if c.Error != nil {
			return &llm.Error{Provider: "openai", Kind: llm.KindServer, Err: errors.New(c.Error.Message)}
		}
		if c.Usage != nil {
			out.Usage = llm.Usage{InputTokens: c.Usage.PromptTokens, OutputTokens: c.Usage.CompletionTokens}
		}
		for _, ch := range c.Choices {
			if ch.Delta.Content != "" {
				text.WriteString(ch.Delta.Content)
				if onText != nil {
					onText(ch.Delta.Content)
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				p, ok := calls[tc.Index]
				if !ok {
					p = &pendingCall{}
					calls[tc.Index] = p
				}
				if tc.ID != "" {
					p.id = tc.ID
				}
				if tc.Function.Name != "" {
					p.name = tc.Function.Name
				}
				p.args.WriteString(tc.Function.Arguments)
			}
			if ch.FinishReason != "" {
				finish = ch.FinishReason
			}
		}
		return nil
	})
	if err != nil {
		if pe, ok := errors.AsType[*llm.Error](err); ok {
			return nil, pe
		}
		return nil, llm.TransportError(ctx, "openai", err)
	}
	if !done && finish == "" {
		return nil, llm.TransportError(ctx, "openai", errors.New("stream ended before [DONE]"))
	}
	return assemble(out, text.String(), calls, finish)
}

func assemble(out *llm.Response, text string, calls map[int]*pendingCall, finish string) (*llm.Response, error) {
	out.Message.Role = llm.RoleAssistant
	if text != "" {
		out.Message.Content = append(out.Message.Content, llm.Block{Type: llm.BlockText, Text: text})
	}
	for i := 0; i < len(calls); i++ {
		p, ok := calls[i]
		if !ok || p.name == "" {
			return nil, &llm.Error{Provider: "openai", Kind: llm.KindServer, Err: fmt.Errorf("incomplete tool call %d", i)}
		}
		args := strings.TrimSpace(p.args.String())
		if args == "" {
			args = "{}"
		}
		if !json.Valid([]byte(args)) {
			return nil, &llm.Error{Provider: "openai", Kind: llm.KindServer, Err: fmt.Errorf("tool %q sent invalid arguments", p.name)}
		}
		id := p.id
		if id == "" {
			id = fmt.Sprintf("call_%d", i)
		}
		out.Message.Content = append(out.Message.Content, llm.Block{Type: llm.BlockToolUse, ID: id, Name: p.name, Input: json.RawMessage(args)})
	}
	switch {
	case len(calls) > 0:
		out.StopReason = llm.StopToolUse
	case finish == "length":
		out.StopReason = llm.StopMaxTokens
	}
	return out, nil
}
