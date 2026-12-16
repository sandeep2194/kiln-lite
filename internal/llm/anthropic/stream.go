package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/sandeep2194/kiln-lite/internal/llm"
)

type streamEvent struct {
	Type  string `json:"type"`
	Index int    `json:"index"`
	Block struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"content_block"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Message struct {
		Usage struct {
			InputTokens int `json:"input_tokens"`
		} `json:"usage"`
	} `json:"message"`
	Usage struct {
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// pending accumulates one content block while it streams.
type pending struct {
	block llm.Block
	args  strings.Builder
}

func readStream(ctx context.Context, body io.Reader, onText func(string)) (*llm.Response, error) {
	var (
		blocks = map[int]*pending{}
		out    = &llm.Response{StopReason: llm.StopEnd}
		done   bool
	)
	err := llm.ReadSSE(body, func(ev llm.SSEEvent) error {
		var e streamEvent
		if err := json.Unmarshal([]byte(ev.Data), &e); err != nil {
			return fmt.Errorf("decode %q event: %w", ev.Name, err)
		}
		switch e.Type {
		case "message_start":
			out.Usage.InputTokens = e.Message.Usage.InputTokens
		case "content_block_start":
			p := &pending{block: llm.Block{Type: llm.BlockText}}
			if e.Block.Type == "tool_use" {
				p.block = llm.Block{Type: llm.BlockToolUse, ID: e.Block.ID, Name: e.Block.Name}
			}
			blocks[e.Index] = p
		case "content_block_delta":
			p, ok := blocks[e.Index]
			if !ok {
				return fmt.Errorf("delta for unknown block %d", e.Index)
			}
			switch e.Delta.Type {
			case "text_delta":
				p.block.Text += e.Delta.Text
				if onText != nil && e.Delta.Text != "" {
					onText(e.Delta.Text)
				}
			case "input_json_delta":
				p.args.WriteString(e.Delta.PartialJSON)
			}
		case "message_delta":
			out.StopReason = mapStop(e.Delta.StopReason)
			out.Usage.OutputTokens = e.Usage.OutputTokens
		case "message_stop":
			done = true
		case "error":
			return &llm.Error{Provider: "anthropic", Kind: llm.KindServer, Err: fmt.Errorf("%s: %s", e.Error.Type, e.Error.Message)}
		}
		return nil
	})
	if err != nil {
		if pe, ok := errors.AsType[*llm.Error](err); ok {
			return nil, pe
		}
		return nil, llm.TransportError(ctx, "anthropic", err)
	}
	if !done {
		return nil, llm.TransportError(ctx, "anthropic", errors.New("stream ended before message_stop"))
	}
	return assemble(out, blocks)
}

func assemble(out *llm.Response, blocks map[int]*pending) (*llm.Response, error) {
	out.Message.Role = llm.RoleAssistant
	for i := 0; i < len(blocks); i++ {
		p, ok := blocks[i]
		if !ok {
			return nil, &llm.Error{Provider: "anthropic", Kind: llm.KindServer, Err: fmt.Errorf("missing content block %d", i)}
		}
		if p.block.Type == llm.BlockToolUse {
			args := strings.TrimSpace(p.args.String())
			if args == "" {
				args = "{}"
			}
			if !json.Valid([]byte(args)) {
				return nil, &llm.Error{Provider: "anthropic", Kind: llm.KindServer, Err: fmt.Errorf("tool %q sent invalid arguments", p.block.Name)}
			}
			p.block.Input = json.RawMessage(args)
		} else if p.block.Text == "" {
			continue
		}
		out.Message.Content = append(out.Message.Content, p.block)
	}
	return out, nil
}

func mapStop(s string) llm.StopReason {
	switch s {
	case "tool_use":
		return llm.StopToolUse
	case "max_tokens":
		return llm.StopMaxTokens
	default:
		return llm.StopEnd
	}
}
