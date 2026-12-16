package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// sseToolUse streams one tool_use block calling the named tool.
func sseToolUse(name, argsJSON string) string {
	return strings.Join([]string{
		`data: {"type":"message_start","message":{"usage":{"input_tokens":1}}}`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tu_1","name":"` + name + `"}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":` + quote(argsJSON) + `}}`,
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":1}}`,
		`data: {"type":"message_stop"}`,
	}, "\n\n") + "\n\n"
}

func sseText(text string) string {
	return strings.Join([]string{
		`data: {"type":"message_start","message":{"usage":{"input_tokens":1}}}`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text"}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + text + `"}}`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`,
		`data: {"type":"message_stop"}`,
	}, "\n\n") + "\n\n"
}

func quote(s string) string { return fmt.Sprintf("%q", s) }

// scriptedAPI replies to successive requests with the given bodies and keeps
// the request bodies it saw.
type scriptedAPI struct {
	mu      sync.Mutex
	replies []string
	seen    []string
}

func (s *scriptedAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.seen = append(s.seen, string(b))
	var reply string
	if len(s.replies) > 0 {
		reply, s.replies = s.replies[0], s.replies[1:]
	}
	s.mu.Unlock()
	_, _ = io.WriteString(w, reply)
}

func runCLI(t *testing.T, api *scriptedAPI, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
	var out, errOut bytes.Buffer
	full := append([]string{"-anthropic-model", "test-model"}, args...)
	err = run(context.Background(), full, strings.NewReader(""), &out, &errOut)
	return out.String(), errOut.String(), err
}

func TestEndToEndToolUse(t *testing.T) {
	root, sessions := t.TempDir(), t.TempDir()
	api := &scriptedAPI{replies: []string{
		sseToolUse("write", `{"path":"notes/hello.txt","content":"hi there"}`),
		sseText("all done"),
	}}
	stdout, _, err := runCLI(t, api, "-root", root, "-sessions", sessions, "-p", "make a file")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "all done") {
		t.Errorf("stdout = %q", stdout)
	}
	if b, err := os.ReadFile(filepath.Join(root, "notes", "hello.txt")); err != nil || string(b) != "hi there" {
		t.Errorf("file = %q, %v", b, err)
	}
	if len(api.seen) != 2 || !strings.Contains(api.seen[1], "wrote 8 bytes") {
		t.Errorf("second request did not carry the tool result: %v", api.seen)
	}
	files, _ := filepath.Glob(filepath.Join(sessions, "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("transcripts = %v", files)
	}
	raw, _ := os.ReadFile(files[0])
	if n := strings.Count(string(raw), "\n"); n != 4 {
		t.Errorf("transcript has %d lines, want 4:\n%s", n, raw)
	}
}

func TestDestructiveCommandIsRefusedWithoutATerminal(t *testing.T) {
	root := t.TempDir()
	victim := filepath.Join(root, "keep")
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	api := &scriptedAPI{replies: []string{
		sseToolUse("bash", `{"command":"rm -rf keep"}`),
		sseText("understood"),
	}}
	_, stderr, err := runCLI(t, api, "-root", root, "-sessions", t.TempDir(), "-p", "clean up")
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(victim); statErr != nil {
		t.Error("directory was deleted without confirmation")
	}
	if !strings.Contains(api.seen[1], "needs confirmation") || !strings.Contains(stderr, "denied") {
		t.Errorf("refusal not reported.\nrequest: %s\nstderr: %s", api.seen[1], stderr)
	}
}

func TestResumeContinuesTheTranscript(t *testing.T) {
	root, sessions := t.TempDir(), t.TempDir()
	first := &scriptedAPI{replies: []string{sseText("first answer")}}
	if _, _, err := runCLI(t, first, "-root", root, "-sessions", sessions, "-p", "one"); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(sessions, "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("transcripts = %v", files)
	}
	second := &scriptedAPI{replies: []string{sseText("second answer")}}
	if _, _, err := runCLI(t, second, "-root", root, "-resume", files[0], "-p", "two"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(second.seen[0], "first answer") || !strings.Contains(second.seen[0], "two") {
		t.Errorf("resumed request lacks history: %s", second.seen[0])
	}
	raw, _ := os.ReadFile(files[0])
	if n := strings.Count(string(raw), "\n"); n != 4 {
		t.Errorf("transcript has %d lines, want 4", n)
	}
}

func TestParseFlagsValidation(t *testing.T) {
	getenv := func(string) string { return "" }
	for _, args := range [][]string{{"-max-turns", "0"}, {"-bash-timeout", "0s"}, {"-nope"}} {
		if _, err := parseFlags(args, getenv, io.Discard); err == nil {
			t.Errorf("args %v accepted", args)
		}
	}
	o, err := parseFlags([]string{"-p", "x"}, func(k string) string { return map[string]string{"ANTHROPIC_MODEL": "m"}[k] }, io.Discard)
	if err != nil || o.prompt != "x" || o.anthropicMdl != "m" {
		t.Errorf("o = %+v, err = %v", o, err)
	}
}
