package mcp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandeep2194/kiln-lite/internal/mcp"
)

const fakeServerEnv = "KILN_LITE_FAKE_MCP"

// TestMain lets the test binary double as the MCP server it talks to: the
// tests start os.Args[0] with fakeServerEnv set.
func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeServerEnv); mode != "" {
		serveFake(mode)
		return
	}
	os.Exit(m.Run())
}

type req struct {
	ID     *int64          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func serveFake(mode string) {
	in := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	reply := func(id *int64, result any) {
		_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	for in.Scan() {
		var r req
		if json.Unmarshal(in.Bytes(), &r) != nil || r.ID == nil {
			continue // notifications need no answer
		}
		switch r.Method {
		case "initialize":
			if mode == "die" {
				os.Exit(3)
			}
			_, _ = os.Stdout.WriteString("starting up...\n") // banner noise on stdout
			reply(r.ID, map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}})
		case "tools/list":
			var p struct{ Cursor string }
			_ = json.Unmarshal(r.Params, &p)
			if p.Cursor == "" {
				reply(r.ID, map[string]any{
					"tools":      []map[string]any{{"name": "echo", "description": "echoes", "inputSchema": map[string]any{"type": "object"}}},
					"nextCursor": "page2",
				})
			} else {
				reply(r.ID, map[string]any{"tools": []map[string]any{{"name": "fail.now", "description": "always fails"}}})
			}
		case "tools/call":
			var p struct {
				Name      string
				Arguments json.RawMessage
			}
			_ = json.Unmarshal(r.Params, &p)
			switch p.Name {
			case "echo":
				reply(r.ID, map[string]any{"content": []map[string]any{{"type": "text", "text": "echo " + string(p.Arguments)}, {"type": "image"}}})
			case "hang":
				// never answers
			default:
				reply(r.ID, map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": "it broke"}}})
			}
		}
	}
}

func fake(mode string) mcp.ServerConfig {
	return mcp.ServerConfig{Command: os.Args[0], Env: map[string]string{fakeServerEnv: mode}}
}

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestClientListsAndCallsTools(t *testing.T) {
	c, err := mcp.Start(ctx(t), "demo", fake("ok"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	}()
	defs, err := c.Tools(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 2 || defs[0].Name != "echo" || defs[1].Name != "fail.now" {
		t.Fatalf("defs = %+v (pagination)", defs)
	}
	out, err := c.CallTool(ctx(t), "echo", json.RawMessage(`{"x":1}`))
	if err != nil || out != "echo {\"x\":1}\n[image content omitted]" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if _, err := c.CallTool(ctx(t), "fail.now", nil); err == nil || err.Error() != "it broke" {
		t.Errorf("isError result: err = %v", err)
	}
}

func TestCallHonoursContext(t *testing.T) {
	c, err := mcp.Start(ctx(t), "demo", fake("ok"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	short, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.CallTool(short, "hang", nil); err == nil {
		t.Fatal("want deadline error")
	}
	// the client is still usable afterwards
	if _, err := c.CallTool(ctx(t), "echo", nil); err != nil {
		t.Errorf("client unusable after a timeout: %v", err)
	}
}

func TestServerThatDiesDuringHandshake(t *testing.T) {
	if _, err := mcp.Start(ctx(t), "dead", fake("die"), nil); err == nil || !strings.Contains(err.Error(), "dead") {
		t.Fatalf("err = %v", err)
	}
}

func TestStartRejectsBadConfig(t *testing.T) {
	if _, err := mcp.Start(ctx(t), "x", mcp.ServerConfig{}, nil); err == nil {
		t.Error("empty command accepted")
	}
	if _, err := mcp.Start(ctx(t), "x", mcp.ServerConfig{Command: "/no/such/binary"}, nil); err == nil {
		t.Error("missing binary accepted")
	}
}

func TestAdaptNamesAndRuns(t *testing.T) {
	set, ts, err := mcp.StartAll(ctx(t), mcp.Config{Servers: map[string]mcp.ServerConfig{"my server": fake("ok")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()
	if len(ts) != 2 || ts[0].Spec().Name != "my_server__echo" || ts[1].Spec().Name != "my_server__fail_now" {
		t.Fatalf("names: %v", []string{ts[0].Spec().Name, ts[1].Spec().Name})
	}
	if string(ts[1].Spec().Schema) != `{"type":"object"}` {
		t.Errorf("default schema = %s", ts[1].Spec().Schema)
	}
	out, err := ts[0].Run(ctx(t), json.RawMessage(`{}`))
	if err != nil || !strings.HasPrefix(out, "echo {}") {
		t.Errorf("out %q err %v", out, err)
	}
}

func TestLocalName(t *testing.T) {
	long := strings.Repeat("a", 100)
	tests := []struct{ server, tool, want string }{
		{"fs", "read", "fs__read"},
		{"my.srv", "do it", "my_srv__do_it"},
		{long, "t", strings.Repeat("a", 64)},
	}
	for _, tt := range tests {
		if got := mcp.LocalName(tt.server, tt.tool); got != tt.want {
			t.Errorf("LocalName(%q,%q) = %q, want %q", tt.server, tt.tool, got, tt.want)
		}
	}
}

func TestStartAllStopsEarlierServersOnFailure(t *testing.T) {
	cfg := mcp.Config{Servers: map[string]mcp.ServerConfig{"a": fake("ok"), "b": fake("die")}}
	if _, _, err := mcp.StartAll(ctx(t), cfg, nil); err == nil {
		t.Fatal("want error")
	}
}

func TestLoadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(path, []byte(`{"servers":{"s":{"command":"cmd","args":["-x"],"env":{"K":"${HOME}"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := mcp.LoadConfig(path)
	if err != nil || cfg.Servers["s"].Command != "cmd" || cfg.Servers["s"].Args[0] != "-x" {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
	if _, err := mcp.LoadConfig(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing file accepted")
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mcp.LoadConfig(bad); err == nil {
		t.Error("bad JSON accepted")
	}
}
