// Package mcp is a minimal Model Context Protocol client for servers that
// speak JSON-RPC over stdio. It supports the tool half of the protocol:
// initialize, tools/list and tools/call.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	protocolVersion = "2024-11-05"
	clientName      = "kiln-lite"
	closeGrace      = 2 * time.Second
	maxMessage      = 16 << 20
)

// ServerConfig says how to start one MCP server.
type ServerConfig struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"` // values may reference ${VAR} from the host environment
}

// ToolDef is a tool advertised by a server.
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message) }

type rpcMessage struct {
	ID     *int64          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

// Client is a running server process and the RPC session with it.
type Client struct {
	name  string
	cmd   *exec.Cmd
	stdin io.WriteCloser

	writeMu sync.Mutex

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan rpcMessage
	readErr error

	readDone chan struct{}
}

// Start launches the server and completes the initialize handshake. The
// server's lifetime is tied to ctx: cancelling it kills the process. Its
// stderr is discarded unless stderr is non-nil.
func Start(ctx context.Context, name string, cfg ServerConfig, stderr io.Writer) (*Client, error) {
	if cfg.Command == "" {
		return nil, fmt.Errorf("mcp server %q: no command", name)
	}
	cmd := exec.CommandContext(ctx, cfg.Command, cfg.Args...)
	cmd.Env = serverEnv(os.Environ(), cfg.Env)
	if stderr == nil {
		stderr = io.Discard
	}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp server %q: %w", name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp server %q: %w", name, err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp server %q: start: %w", name, err)
	}
	c := &Client{
		name: name, cmd: cmd, stdin: stdin,
		pending: map[int64]chan rpcMessage{}, readDone: make(chan struct{}),
	}
	go c.readLoop(stdout)

	if err := c.handshake(ctx); err != nil {
		closeErr := c.Close()
		return nil, errors.Join(fmt.Errorf("mcp server %q: %w", name, err), closeErr)
	}
	return c, nil
}

func (c *Client) handshake(ctx context.Context) error {
	params := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": clientName, "version": "0.1.0"},
	}
	if _, err := c.call(ctx, "initialize", params); err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	return c.notify("notifications/initialized")
}

// Name returns the configured server name.
func (c *Client) Name() string { return c.name }

// Tools lists the server's tools, following pagination.
func (c *Client) Tools(ctx context.Context) ([]ToolDef, error) {
	var all []ToolDef
	cursor := ""
	for range 100 { // a sane ceiling against a server that never stops paging
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.call(ctx, "tools/list", params)
		if err != nil {
			return nil, fmt.Errorf("tools/list: %w", err)
		}
		var page struct {
			Tools      []ToolDef `json:"tools"`
			NextCursor string    `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("tools/list: decode: %w", err)
		}
		all = append(all, page.Tools...)
		if page.NextCursor == "" {
			return all, nil
		}
		cursor = page.NextCursor
	}
	return nil, errors.New("tools/list: too many pages")
}

// CallTool runs a tool and returns its text output. A result the server marks
// as an error comes back as an error carrying that text.
func (c *Client) CallTool(ctx context.Context, tool string, args json.RawMessage) (string, error) {
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	raw, err := c.call(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
	if err != nil {
		return "", fmt.Errorf("tools/call %s: %w", tool, err)
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("tools/call %s: decode: %w", tool, err)
	}
	var parts []string
	for _, p := range res.Content {
		if p.Type == "text" {
			parts = append(parts, p.Text)
		} else {
			parts = append(parts, "["+p.Type+" content omitted]")
		}
	}
	text := strings.Join(parts, "\n")
	if res.IsError {
		return "", errors.New(text)
	}
	return text, nil
}

// Close shuts the server down: close its stdin, give it a moment to exit, then
// kill it.
func (c *Client) Close() error {
	// Closing stdin twice returns an error that does not matter.
	_ = c.stdin.Close()
	select {
	case <-c.readDone:
	case <-time.After(closeGrace):
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill() // the process may already be gone
		}
		<-c.readDone
	}
	err := c.cmd.Wait()
	if _, ok := errors.AsType[*exec.ExitError](err); ok {
		return nil // a killed or non-zero exit during shutdown is expected
	}
	return err
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	if c.readErr != nil {
		err := c.readErr
		c.mu.Unlock()
		return nil, err
	}
	c.nextID++
	id := c.nextID
	ch := make(chan rpcMessage, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	raw, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("encode params: %w", err)
	}
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": json.RawMessage(raw)}); err != nil {
		return nil, err
	}
	select {
	case msg, ok := <-ch:
		if !ok {
			return nil, c.failure()
		}
		if msg.Error != nil {
			return nil, msg.Error
		}
		return msg.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *Client) notify(method string) error {
	return c.send(map[string]any{"jsonrpc": "2.0", "method": method})
}

func (c *Client) send(msg map[string]any) error {
	line, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode message: %w", err)
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.stdin.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("write to server: %w", err)
	}
	return nil
}

func (c *Client) failure() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.readErr != nil {
		return c.readErr
	}
	return errors.New("server connection closed")
}

// readLoop dispatches responses to waiting callers and answers the few
// requests a server may send us. When the stream ends it fails every waiter.
func (c *Client) readLoop(stdout io.Reader) {
	defer close(c.readDone)
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64<<10), maxMessage)
	for sc.Scan() {
		var msg rpcMessage
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
			continue // not a JSON-RPC line; servers sometimes print banners
		}
		switch {
		case msg.Method != "" && msg.ID != nil:
			c.answerRequest(msg)
		case msg.Method != "":
			// notification: nothing here needs it
		case msg.ID != nil:
			c.mu.Lock()
			ch := c.pending[*msg.ID]
			c.mu.Unlock()
			if ch != nil {
				ch <- msg // buffered: never blocks
			}
		}
	}
	err := sc.Err()
	if err == nil {
		err = errors.New("server closed the connection")
	}
	c.mu.Lock()
	c.readErr = err
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.mu.Unlock()
}

// answerRequest replies to server-initiated requests: ping succeeds, anything
// else is declared unsupported.
func (c *Client) answerRequest(msg rpcMessage) {
	reply := map[string]any{"jsonrpc": "2.0", "id": *msg.ID}
	if msg.Method == "ping" {
		reply["result"] = map[string]any{}
	} else {
		reply["error"] = map[string]any{"code": -32601, "message": "method not supported: " + msg.Method}
	}
	// If the write fails the server is gone and the read loop will notice.
	_ = c.send(reply)
}

// baseEnv is what a server inherits from us besides its configured variables.
var baseEnv = map[string]bool{"PATH": true, "HOME": true, "USER": true, "LANG": true, "TMPDIR": true}

func serverEnv(environ []string, extra map[string]string) []string {
	var env []string
	for _, kv := range environ {
		if name, _, _ := strings.Cut(kv, "="); baseEnv[name] {
			env = append(env, kv)
		}
	}
	for k, v := range extra {
		env = append(env, k+"="+os.ExpandEnv(v))
	}
	return env
}
