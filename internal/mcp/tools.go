package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"time"

	"github.com/sandeep2194/kiln-lite/internal/llm"
	"github.com/sandeep2194/kiln-lite/internal/tools"
)

// callTimeout bounds one remote tool call.
const callTimeout = 2 * time.Minute

// maxToolName is the longest tool name model APIs accept.
const maxToolName = 64

var invalidNameChars = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// Config is the on-disk MCP configuration:
//
//	{"servers": {"files": {"command": "npx", "args": ["-y", "some-server"]}}}
type Config struct {
	Servers map[string]ServerConfig `json:"servers"`
}

// LoadConfig reads a configuration file.
func LoadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read mcp config: %w", err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse mcp config %s: %w", path, err)
	}
	return cfg, nil
}

// Tool adapts one remote tool to the tools.Tool interface.
type Tool struct {
	client *Client
	remote string
	spec   llm.ToolSpec
}

// Spec implements tools.Tool.
func (t *Tool) Spec() llm.ToolSpec { return t.spec }

// Run implements tools.Tool.
func (t *Tool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return t.client.CallTool(ctx, t.remote, input)
}

// LocalName builds the name the model sees: "server__tool", restricted to the
// characters model APIs accept and cut to their length limit.
func LocalName(server, tool string) string {
	name := invalidNameChars.ReplaceAllString(server+"__"+tool, "_")
	if len(name) > maxToolName {
		name = name[:maxToolName]
	}
	return name
}

// Adapt wraps every tool a client advertises. Two remote tools that would
// collapse to the same local name are an error rather than a silent shadow.
func Adapt(ctx context.Context, c *Client) ([]tools.Tool, error) {
	defs, err := c.Tools(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]string{}
	out := make([]tools.Tool, 0, len(defs))
	for _, d := range defs {
		local := LocalName(c.Name(), d.Name)
		if prev, dup := seen[local]; dup {
			return nil, fmt.Errorf("mcp server %q: tools %q and %q both map to %q", c.Name(), prev, d.Name, local)
		}
		seen[local] = d.Name
		schema := d.InputSchema
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object"}`)
		}
		out = append(out, &Tool{client: c, remote: d.Name, spec: llm.ToolSpec{Name: local, Description: d.Description, Schema: schema}})
	}
	return out, nil
}

// Set is a group of running servers.
type Set struct {
	clients []*Client
}

// StartAll launches every configured server, in name order, and returns their
// tools. If any server fails, the ones already started are shut down.
func StartAll(ctx context.Context, cfg Config, stderr io.Writer) (*Set, []tools.Tool, error) {
	names := make([]string, 0, len(cfg.Servers))
	for n := range cfg.Servers {
		names = append(names, n)
	}
	sort.Strings(names)

	set := &Set{}
	var all []tools.Tool
	for _, name := range names {
		c, err := Start(ctx, name, cfg.Servers[name], stderr)
		if err != nil {
			return nil, nil, errors.Join(err, set.Close())
		}
		set.clients = append(set.clients, c)
		ts, err := Adapt(ctx, c)
		if err != nil {
			return nil, nil, errors.Join(err, set.Close())
		}
		all = append(all, ts...)
	}
	return set, all, nil
}

// Close stops every server.
func (s *Set) Close() error {
	var errs []error
	for _, c := range s.clients {
		errs = append(errs, c.Close())
	}
	return errors.Join(errs...)
}
