package openai_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sandeep2194/kiln-lite/internal/llm"
	"github.com/sandeep2194/kiln-lite/internal/llm/openai"
)

const toolStream = `data: {"choices":[{"delta":{"content":"Let me "}}]}

data: {"choices":[{"delta":{"content":"look."}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_9","function":{"name":"read","arguments":"{\"path\":"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.txt\"}"}}]},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":4}}

data: [DONE]

`

func newProvider(t *testing.T, h http.HandlerFunc) *openai.Provider {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	p, err := openai.New(openai.Config{Model: "m", BaseURL: srv.URL + "/v1"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStreamAssemblesTextAndToolCalls(t *testing.T) {
	var path string
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = io.WriteString(w, toolStream)
	})
	var streamed strings.Builder
	resp, err := p.Stream(context.Background(), llm.Request{}, func(s string) { streamed.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/chat/completions" {
		t.Errorf("path = %q", path)
	}
	if streamed.String() != "Let me look." || resp.Message.Text() != "Let me look." {
		t.Errorf("text = %q / %q", streamed.String(), resp.Message.Text())
	}
	uses := resp.Message.ToolUses()
	if len(uses) != 1 || uses[0].ID != "call_9" || string(uses[0].Input) != `{"path":"a.txt"}` {
		t.Errorf("uses = %+v", uses)
	}
	if resp.StopReason != llm.StopToolUse || resp.Usage.InputTokens != 10 || resp.Usage.OutputTokens != 4 {
		t.Errorf("resp = %+v", resp)
	}
}

func TestRequestMapsMessages(t *testing.T) {
	var raw string
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		raw = string(b)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	req := llm.Request{
		System: "sys",
		Messages: []llm.Message{
			llm.TextMessage(llm.RoleUser, "go"),
			{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockToolUse, ID: "c1", Name: "read", Input: []byte(`{"path":"x"}`)}}},
			{Role: llm.RoleUser, Content: []llm.Block{
				{Type: llm.BlockToolResult, ID: "c1", Text: "bad", IsError: true},
			}},
		},
		Tools: []llm.ToolSpec{{Name: "read", Schema: []byte(`{}`)}},
	}
	if _, err := p.Stream(context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"role":"system"`, `"tool_calls":[{"id":"c1","type":"function"`,
		`"role":"tool","content":"error: bad","tool_call_id":"c1"`, `"include_usage":true`,
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("request lacks %s:\n%s", want, raw)
		}
	}
}

func TestLengthFinishMapsToMaxTokens(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")
	})
	resp, err := p.Stream(context.Background(), llm.Request{}, nil)
	if err != nil || resp.StopReason != llm.StopMaxTokens {
		t.Fatalf("resp = %+v, err = %v", resp, err)
	}
}

func TestHTTPErrorsAreClassified(t *testing.T) {
	for status, kind := range map[int]llm.ErrKind{429: llm.KindRateLimit, 503: llm.KindServer, 401: llm.KindAuth, 422: llm.KindBadRequest} {
		p := newProvider(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
		_, err := p.Stream(context.Background(), llm.Request{}, nil)
		if pe, ok := errors.AsType[*llm.Error](err); !ok || pe.Kind != kind {
			t.Errorf("status %d: err = %v", status, err)
		}
	}
}

func TestTruncatedStreamIsAnError(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
	})
	if _, err := p.Stream(context.Background(), llm.Request{}, nil); err == nil {
		t.Fatal("want error")
	}
}

func TestNewValidates(t *testing.T) {
	if _, err := openai.New(openai.Config{Model: "m"}); err == nil {
		t.Error("public endpoint without key accepted")
	}
	if _, err := openai.New(openai.Config{BaseURL: "http://localhost:1/v1"}); err == nil {
		t.Error("missing model accepted")
	}
	if _, err := openai.New(openai.Config{Model: "m", BaseURL: "http://localhost:1/v1"}); err != nil {
		t.Errorf("local endpoint without key rejected: %v", err)
	}
}
