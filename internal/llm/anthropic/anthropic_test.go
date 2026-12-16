package anthropic_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sandeep2194/kiln-lite/internal/llm"
	"github.com/sandeep2194/kiln-lite/internal/llm/anthropic"
)

const toolStream = `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":12}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Let me "}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"look."}}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"read"}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"a.txt\"}"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}

event: message_stop
data: {"type":"message_stop"}

`

func newProvider(t *testing.T, h http.HandlerFunc) *anthropic.Provider {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	p, err := anthropic.New(anthropic.Config{APIKey: "k", Model: "m", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStreamAssemblesTextAndToolUse(t *testing.T) {
	var gotBody map[string]any
	var gotHeaders http.Header
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Error(err)
		}
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, toolStream)
	})
	var streamed strings.Builder
	req := llm.Request{
		System:   "sys",
		Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "hi")},
		Tools:    []llm.ToolSpec{{Name: "read", Description: "d", Schema: json.RawMessage(`{"type":"object"}`)}},
	}
	resp, err := p.Stream(context.Background(), req, func(s string) { streamed.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}
	if streamed.String() != "Let me look." {
		t.Errorf("streamed = %q", streamed.String())
	}
	if resp.StopReason != llm.StopToolUse || resp.Usage.InputTokens != 12 || resp.Usage.OutputTokens != 7 {
		t.Errorf("resp = %+v", resp)
	}
	uses := resp.Message.ToolUses()
	if len(uses) != 1 || uses[0].ID != "tu_1" || string(uses[0].Input) != `{"path":"a.txt"}` {
		t.Errorf("tool uses = %+v", uses)
	}
	if resp.Message.Text() != "Let me look." {
		t.Errorf("text = %q", resp.Message.Text())
	}
	if gotHeaders.Get("x-api-key") != "k" || gotHeaders.Get("anthropic-version") == "" {
		t.Errorf("headers = %v", gotHeaders)
	}
	if gotBody["stream"] != true || gotBody["system"] != "sys" || gotBody["model"] != "m" {
		t.Errorf("body = %v", gotBody)
	}
}

func TestRequestEncodesToolResults(t *testing.T) {
	var raw string
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		raw = string(b)
		_, _ = io.WriteString(w, toolStream)
	})
	req := llm.Request{Messages: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockToolUse, ID: "tu_1", Name: "read"}}},
		{Role: llm.RoleUser, Content: []llm.Block{{Type: llm.BlockToolResult, ID: "tu_1", Text: "boom", IsError: true}}},
	}}
	if _, err := p.Stream(context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"tool_use_id":"tu_1"`, `"is_error":true`, `"input":{}`} {
		if !strings.Contains(raw, want) {
			t.Errorf("request lacks %s: %s", want, raw)
		}
	}
}

func TestHTTPErrorsAreClassified(t *testing.T) {
	tests := []struct {
		status int
		kind   llm.ErrKind
	}{
		{429, llm.KindRateLimit}, {401, llm.KindAuth}, {500, llm.KindServer}, {400, llm.KindBadRequest},
	}
	for _, tt := range tests {
		p := newProvider(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(tt.status)
			_, _ = io.WriteString(w, "nope")
		})
		_, err := p.Stream(context.Background(), llm.Request{}, nil)
		pe, ok := errors.AsType[*llm.Error](err)
		if !ok || pe.Kind != tt.kind || pe.Status != tt.status || pe.RetryAfter.Seconds() != 7 {
			t.Errorf("status %d: err = %#v", tt.status, err)
		}
	}
}

func TestTruncatedStreamIsAnError(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.SplitN(toolStream, "event: message_delta", 2)[0])
	})
	_, err := p.Stream(context.Background(), llm.Request{}, nil)
	if pe, ok := errors.AsType[*llm.Error](err); !ok || pe.Kind != llm.KindNetwork {
		t.Fatalf("err = %v", err)
	}
}

func TestInvalidToolArgumentsAreAnError(t *testing.T) {
	bad := strings.Replace(toolStream, `\"a.txt\"}`, `\"a.txt`, 1)
	p := newProvider(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, bad) })
	if _, err := p.Stream(context.Background(), llm.Request{}, nil); err == nil {
		t.Fatal("want error")
	}
}

func TestNewValidates(t *testing.T) {
	if _, err := anthropic.New(anthropic.Config{Model: "m"}); err == nil {
		t.Error("missing key accepted")
	}
	if _, err := anthropic.New(anthropic.Config{APIKey: "k"}); err == nil {
		t.Error("missing model accepted")
	}
}
