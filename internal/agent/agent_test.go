package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sandeep2194/kiln-lite/internal/agent"
	"github.com/sandeep2194/kiln-lite/internal/llm"
	"github.com/sandeep2194/kiln-lite/internal/llmtest"
	"github.com/sandeep2194/kiln-lite/internal/tools"
)

// stubTool echoes its input, fails on demand, and records calls.
type stubTool struct {
	name  string
	run   func(ctx context.Context, in json.RawMessage) (string, error)
	mu    sync.Mutex
	calls []string
}

func (s *stubTool) Spec() llm.ToolSpec {
	return llm.ToolSpec{Name: s.name, Description: "stub", Schema: json.RawMessage(`{"type":"object"}`)}
}

func (s *stubTool) Run(ctx context.Context, in json.RawMessage) (string, error) {
	s.mu.Lock()
	s.calls = append(s.calls, string(in))
	s.mu.Unlock()
	return s.run(ctx, in)
}

func echo(name string) *stubTool {
	return &stubTool{name: name, run: func(_ context.Context, in json.RawMessage) (string, error) {
		return "echo:" + string(in), nil
	}}
}

func registry(t *testing.T, ts ...tools.Tool) *tools.Registry {
	t.Helper()
	r, err := tools.NewRegistry(ts...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

type memRecorder struct {
	msgs []llm.Message
	err  error
}

func (m *memRecorder) Record(msg llm.Message) error {
	m.msgs = append(m.msgs, msg)
	return m.err
}

func call(id, name, input string) llmtest.Call { return llmtest.Call{ID: id, Name: name, Input: input} }

func TestPlainAnswer(t *testing.T) {
	p := llmtest.New("fake", llmtest.Step{Text: "hello"})
	var events []agent.Event
	a := &agent.Agent{Provider: p, Tools: registry(t), System: "be brief", OnEvent: func(e agent.Event) { events = append(events, e) }}
	hist, err := a.Run(context.Background(), nil, "hi")
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 2 || hist[0].Text() != "hi" || hist[1].Text() != "hello" {
		t.Fatalf("history = %+v", hist)
	}
	if len(events) != 1 || events[0].Kind != agent.EventText || events[0].Text != "hello" {
		t.Errorf("events = %+v", events)
	}
	if got := p.Requests()[0].System; got != "be brief" {
		t.Errorf("system = %q", got)
	}
}

func TestToolRoundTrip(t *testing.T) {
	tool := echo("echo")
	p := llmtest.New("fake",
		llmtest.Step{Text: "checking", ToolCalls: []llmtest.Call{call("c1", "echo", `{"a":1}`), call("c2", "echo", `{"b":2}`)}},
		llmtest.Step{Text: "done"},
	)
	rec := &memRecorder{}
	var events []agent.Event
	a := &agent.Agent{Provider: p, Tools: registry(t, tool), Recorder: rec, OnEvent: func(e agent.Event) { events = append(events, e) }}
	hist, err := a.Run(context.Background(), nil, "go")
	if err != nil {
		t.Fatal(err)
	}
	// user, assistant(tool calls), user(results), assistant(final)
	if len(hist) != 4 || len(rec.msgs) != 4 {
		t.Fatalf("history %d, recorded %d", len(hist), len(rec.msgs))
	}
	results := hist[2].Content
	if len(results) != 2 || results[0].ID != "c1" || results[1].ID != "c2" ||
		results[0].Text != `echo:{"a":1}` || results[1].Text != `echo:{"b":2}` || results[0].IsError {
		t.Errorf("results = %+v", results)
	}
	if strings.Join(tool.calls, "|") != `{"a":1}|{"b":2}` {
		t.Errorf("calls = %v", tool.calls)
	}
	// the second model call saw the tool results
	second := p.Requests()[1]
	if len(second.Messages) != 3 || second.Messages[2].Content[0].Type != llm.BlockToolResult {
		t.Errorf("second request = %+v", second.Messages)
	}
	var kinds []agent.EventKind
	for _, e := range events {
		kinds = append(kinds, e.Kind)
	}
	want := []agent.EventKind{agent.EventText, agent.EventToolCall, agent.EventToolResult, agent.EventToolCall, agent.EventToolResult, agent.EventText}
	if !equalKinds(kinds, want) {
		t.Errorf("kinds = %v, want %v", kinds, want)
	}
}

func equalKinds(a, b []agent.EventKind) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestToolFailuresGoBackToTheModel(t *testing.T) {
	failing := &stubTool{name: "boom", run: func(context.Context, json.RawMessage) (string, error) {
		return "", errors.New("disk on fire")
	}}
	p := llmtest.New("fake",
		llmtest.Step{ToolCalls: []llmtest.Call{call("c1", "boom", `{}`), call("c2", "missing", `{}`)}},
		llmtest.Step{Text: "ok, giving up"},
	)
	a := &agent.Agent{Provider: p, Tools: registry(t, failing)}
	hist, err := a.Run(context.Background(), nil, "go")
	if err != nil {
		t.Fatalf("tool failure must not abort the run: %v", err)
	}
	r := hist[2].Content
	if !r[0].IsError || r[0].Text != "disk on fire" {
		t.Errorf("failing tool result = %+v", r[0])
	}
	if !r[1].IsError || !strings.Contains(r[1].Text, `unknown tool "missing"`) {
		t.Errorf("unknown tool result = %+v", r[1])
	}
}

func TestMaxTurns(t *testing.T) {
	loop := llmtest.Step{ToolCalls: []llmtest.Call{call("c", "echo", `{}`)}}
	p := llmtest.New("fake", loop, loop, loop, loop)
	a := &agent.Agent{Provider: p, Tools: registry(t, echo("echo")), MaxTurns: 3}
	hist, err := a.Run(context.Background(), nil, "go")
	if !errors.Is(err, agent.ErrMaxTurns) {
		t.Fatalf("err = %v", err)
	}
	if got := len(p.Requests()); got != 3 {
		t.Errorf("model calls = %d, want 3", got)
	}
	if last := hist[len(hist)-1]; last.Role != llm.RoleUser || last.Content[0].Type != llm.BlockToolResult {
		t.Errorf("history must end with answered tool calls, got %+v", last)
	}
}

func TestProviderErrorKeepsHistory(t *testing.T) {
	boom := &llm.Error{Provider: "fake", Kind: llm.KindServer, Err: errors.New("down")}
	a := &agent.Agent{Provider: llmtest.New("fake", llmtest.Step{Err: boom}), Tools: registry(t)}
	prior := []llm.Message{llm.TextMessage(llm.RoleUser, "old"), llm.TextMessage(llm.RoleAssistant, "older")}
	hist, err := a.Run(context.Background(), prior, "new")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if len(hist) != 3 || hist[2].Text() != "new" {
		t.Errorf("history = %+v", hist)
	}
	if len(prior) != 2 {
		t.Error("caller's history was modified")
	}
}

func TestCancellationAnswersEveryToolCall(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	first := &stubTool{name: "first", run: func(context.Context, json.RawMessage) (string, error) {
		cancel() // the user hits Ctrl-C while the first tool runs
		return "ran", nil
	}}
	second := echo("second")
	p := llmtest.New("fake", llmtest.Step{ToolCalls: []llmtest.Call{call("c1", "first", `{}`), call("c2", "second", `{}`)}})
	a := &agent.Agent{Provider: p, Tools: registry(t, first, second)}
	hist, err := a.Run(ctx, nil, "go")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if len(second.calls) != 0 {
		t.Error("second tool ran after cancellation")
	}
	last := hist[len(hist)-1]
	if len(last.Content) != 2 || last.Content[0].IsError || !last.Content[1].IsError {
		t.Errorf("results = %+v", last.Content)
	}
}

func TestRecorderFailureStopsTheRun(t *testing.T) {
	disk := errors.New("disk full")
	a := &agent.Agent{Provider: llmtest.New("fake", llmtest.Step{Text: "x"}), Tools: registry(t), Recorder: &memRecorder{err: disk}}
	if _, err := a.Run(context.Background(), nil, "hi"); !errors.Is(err, disk) {
		t.Fatalf("err = %v", err)
	}
}

// The loop works through a fallback chain: the primary fails, the backup
// finishes the tool conversation, and the history stays coherent.
func TestLoopThroughFallback(t *testing.T) {
	rate := &llm.Error{Provider: "primary", Kind: llm.KindRateLimit, Status: 429, Err: errors.New("slow down")}
	primary := llmtest.New("primary", llmtest.Step{Err: rate}, llmtest.Step{Err: rate})
	backup := llmtest.New("backup",
		llmtest.Step{ToolCalls: []llmtest.Call{call("c1", "echo", `{}`)}},
		llmtest.Step{Text: "all good"},
	)
	chain, err := llm.NewFallback(primary, backup)
	if err != nil {
		t.Fatal(err)
	}
	a := &agent.Agent{Provider: chain, Tools: registry(t, echo("echo"))}
	hist, err := a.Run(context.Background(), nil, "go")
	if err != nil {
		t.Fatal(err)
	}
	if hist[len(hist)-1].Text() != "all good" {
		t.Errorf("history = %+v", hist)
	}
	// Every turn starts at the primary again, and each time it is skipped.
	if got := len(primary.Requests()); got != 2 {
		t.Errorf("primary saw %d requests, want 2", got)
	}
}
