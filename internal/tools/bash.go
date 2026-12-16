package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/sandeep2194/kiln-lite/internal/guard"
	"github.com/sandeep2194/kiln-lite/internal/llm"
	"github.com/sandeep2194/kiln-lite/internal/sandbox"
)

// Defaults for the bash tool.
const (
	DefaultBashTimeout = 60 * time.Second
	MaxBashTimeout     = 10 * time.Minute
	DefaultMaxOutput   = 32 << 10
	killGrace          = 2 * time.Second
)

// Confirmer asks a human whether a flagged command may run. A nil Confirmer
// denies everything the guard flags.
type Confirmer func(ctx context.Context, command string, findings []guard.Finding) (bool, error)

// ErrDenied means a flagged command was not approved.
var ErrDenied = errors.New("command needs confirmation and was not approved")

// Bash runs shell commands inside the working directory with a timeout, a
// scrubbed environment and an output cap.
type Bash struct {
	Root      *sandbox.Root
	Timeout   time.Duration // default DefaultBashTimeout
	MaxOutput int           // bytes kept, default DefaultMaxOutput
	Confirm   Confirmer
}

// Spec implements Tool.
func (Bash) Spec() llm.ToolSpec {
	return llm.ToolSpec{
		Name: "bash",
		Description: "Run a shell command in the working directory and return its combined output. " +
			"Commands that delete data or rewrite history (rm -r, git push --force, DROP TABLE, …) need the user's confirmation.",
		Schema: json.RawMessage(`{"type":"object","required":["command"],"properties":{
			"command":{"type":"string"},
			"timeout_seconds":{"type":"integer","description":"Override the default timeout (max 600)"}}}`),
	}
}

// Run implements Tool.
func (t Bash) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Command        string `json:"command"`
		TimeoutSeconds int    `json:"timeout_seconds"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if strings.TrimSpace(in.Command) == "" {
		return "", errors.New("command is empty")
	}
	timeout := t.Timeout
	if timeout <= 0 {
		timeout = DefaultBashTimeout
	}
	if in.TimeoutSeconds < 0 {
		return "", errors.New("timeout_seconds must not be negative")
	}
	if in.TimeoutSeconds > 0 {
		timeout = min(time.Duration(in.TimeoutSeconds)*time.Second, MaxBashTimeout)
	}
	if findings := guard.Check(in.Command); len(findings) > 0 {
		if err := t.confirm(ctx, in.Command, findings); err != nil {
			return "", err
		}
	}
	return t.run(ctx, in.Command, timeout)
}

func (t Bash) confirm(ctx context.Context, command string, findings []guard.Finding) error {
	reasons := make([]string, len(findings))
	for i, f := range findings {
		reasons[i] = f.Detail
	}
	if t.Confirm == nil {
		return fmt.Errorf("%w (%s)", ErrDenied, strings.Join(reasons, "; "))
	}
	ok, err := t.Confirm(ctx, command, findings)
	if err != nil {
		return fmt.Errorf("confirmation failed: %w", err)
	}
	if !ok {
		return fmt.Errorf("%w (%s)", ErrDenied, strings.Join(reasons, "; "))
	}
	return nil
}

func (t Bash) run(ctx context.Context, command string, timeout time.Duration) (string, error) {
	limit := t.MaxOutput
	if limit <= 0 {
		limit = DefaultMaxOutput
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, shell(), "-c", command)
	cmd.Dir = t.Root.Dir()
	cmd.Env = scrubbedEnv(os.Environ())
	cmd.WaitDelay = killGrace
	ownProcessGroup(cmd)
	out := &cappedBuffer{limit: limit}
	cmd.Stdout, cmd.Stderr = out, out

	err := cmd.Run()
	text := out.String()
	switch {
	case ctx.Err() != nil:
		return "", fmt.Errorf("%s\n[cancelled]", text)
	case runCtx.Err() != nil:
		return "", fmt.Errorf("%s\n[timed out after %s and killed]", text, timeout)
	case err != nil:
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return "", fmt.Errorf("%s\n[exit status %d]", text, exitErr.ExitCode())
		}
		return "", fmt.Errorf("run shell: %w", err)
	}
	if text == "" {
		return "(no output)", nil
	}
	return text, nil
}

func shell() string {
	if p, err := exec.LookPath("bash"); err == nil {
		return p
	}
	return "sh"
}

// envAllow lists the only variables the shell inherits. Everything else —
// notably API keys for the model providers — stays out of reach of commands
// the model writes.
var envAllow = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LANG": true, "LC_ALL": true,
	"TERM": true, "TMPDIR": true, "SHELL": true, "TZ": true,
}

func scrubbedEnv(environ []string) []string {
	var out []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if envAllow[name] {
			out = append(out, kv)
		}
	}
	return out
}

// cappedBuffer keeps the first limit bytes and counts the rest. Stdout and
// stderr share it, so writes are serialised.
type cappedBuffer struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	limit   int
	dropped int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := min(max(c.limit-c.buf.Len(), 0), len(p))
	c.buf.Write(p[:room])
	c.dropped += len(p) - room
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := strings.ToValidUTF8(c.buf.String(), "\uFFFD")
	if c.dropped > 0 {
		s += fmt.Sprintf("\n[output cut: %d more bytes dropped]", c.dropped)
	}
	return s
}
