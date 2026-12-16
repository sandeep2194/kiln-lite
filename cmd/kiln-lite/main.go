// Command kiln-lite is a small coding agent for the terminal.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/sandeep2194/kiln-lite/internal/agent"
	"github.com/sandeep2194/kiln-lite/internal/llm"
	"github.com/sandeep2194/kiln-lite/internal/mcp"
	"github.com/sandeep2194/kiln-lite/internal/sandbox"
	"github.com/sandeep2194/kiln-lite/internal/tools"
	"github.com/sandeep2194/kiln-lite/internal/transcript"
)

const systemPrompt = `You are a coding agent working in the user's project directory.
Use the tools to inspect and change files and to run commands. Read a file before editing it.
Prefer small, targeted edits. Explain briefly what you did. If a command is refused
because it needs confirmation, say so and ask the user instead of trying to work around it.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "kiln-lite:", err)
		os.Exit(1)
	}
}

type options struct {
	root         string
	providers    string
	anthropicMdl string
	openaiMdl    string
	mcpConfig    string
	sessionDir   string
	resume       string
	prompt       string
	systemFile   string
	bashTimeout  time.Duration
	maxTurns     int
}

func parseFlags(args []string, getenv func(string) string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("kiln-lite", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.root, "root", ".", "working directory the agent is confined to")
	fs.StringVar(&o.providers, "providers", "", "comma-separated provider order (anthropic,openai); default: those with credentials")
	fs.StringVar(&o.anthropicMdl, "anthropic-model", getenv("ANTHROPIC_MODEL"), "model for the anthropic provider (env ANTHROPIC_MODEL)")
	fs.StringVar(&o.openaiMdl, "openai-model", getenv("OPENAI_MODEL"), "model for the openai-compatible provider (env OPENAI_MODEL)")
	fs.StringVar(&o.mcpConfig, "mcp", "", "path to an MCP servers JSON file")
	fs.StringVar(&o.sessionDir, "sessions", "", "directory for JSONL transcripts (default: user config dir)")
	fs.StringVar(&o.resume, "resume", "", "continue from a transcript file; new messages are appended to it")
	fs.StringVar(&o.prompt, "p", "", "run one prompt and exit instead of starting the interactive loop")
	fs.StringVar(&o.systemFile, "system", "", "file with a replacement system prompt")
	fs.DurationVar(&o.bashTimeout, "bash-timeout", tools.DefaultBashTimeout, "default timeout for shell commands")
	fs.IntVar(&o.maxTurns, "max-turns", agent.DefaultMaxTurns, "model calls allowed per prompt")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if o.maxTurns <= 0 || o.bashTimeout <= 0 {
		return o, errors.New("-max-turns and -bash-timeout must be positive")
	}
	return o, nil
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	opts, err := parseFlags(args, os.Getenv, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	con := &console{in: bufio.NewReader(stdin), out: stdout, errOut: stderr, interactive: isTerminal(stdin)}

	order := splitList(opts.providers)
	if len(order) == 0 {
		order = defaultOrder(os.Getenv)
	}
	provider, err := buildProvider(
		providerSettings{order: order, anthropicModel: opts.anthropicMdl, openaiModel: opts.openaiMdl},
		os.Getenv,
		func(from string, err error) {
			fmt.Fprintf(stderr, "(%s failed, trying the next provider: %v)\n", from, err)
		},
	)
	if err != nil {
		return err
	}

	root, err := sandbox.Open(opts.root)
	if err != nil {
		return err
	}
	defer root.Close()

	toolset := []tools.Tool{
		tools.Read{Root: root}, tools.Write{Root: root}, tools.Edit{Root: root},
		tools.Bash{Root: root, Timeout: opts.bashTimeout, Confirm: con.confirm},
	}
	remote, closeMCP, err := startMCP(ctx, opts.mcpConfig, stderr)
	if err != nil {
		return err
	}
	defer closeMCP()
	toolset = append(toolset, remote...)
	registry, err := tools.NewRegistry(toolset...)
	if err != nil {
		return err
	}

	system, err := loadSystem(opts.systemFile)
	if err != nil {
		return err
	}

	history, recorder, err := openTranscript(opts)
	if err != nil {
		return err
	}
	defer recorder.Close()

	a := &agent.Agent{
		Provider: provider, Tools: registry, System: system, MaxTurns: opts.maxTurns,
		OnEvent: con.render, Recorder: recorder,
	}
	fmt.Fprintf(stderr, "kiln-lite · %s · %s · %d tools\n", provider.Name(), root.Dir(), len(registry.Specs()))
	if opts.prompt != "" {
		return oneShot(ctx, con, a, history, opts.prompt)
	}
	_ = con.repl(ctx, a, history)
	return nil
}

// startMCP launches the servers in the config file, if one was given. The
// returned function stops them.
func startMCP(ctx context.Context, path string, stderr io.Writer) ([]tools.Tool, func(), error) {
	if path == "" {
		return nil, func() {}, nil
	}
	cfg, err := mcp.LoadConfig(path)
	if err != nil {
		return nil, nil, err
	}
	set, remote, err := mcp.StartAll(ctx, cfg, io.Discard)
	if err != nil {
		return nil, nil, err
	}
	return remote, func() {
		if cerr := set.Close(); cerr != nil {
			fmt.Fprintln(stderr, "closing mcp servers:", cerr)
		}
	}, nil
}

func loadSystem(path string) (string, error) {
	if path == "" {
		return systemPrompt, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read system prompt: %w", err)
	}
	return string(b), nil
}

func oneShot(ctx context.Context, con *console, a *agent.Agent, history []llm.Message, prompt string) error {
	_, err := a.Run(ctx, history, prompt)
	fmt.Fprintln(con.out)
	return err
}

// openTranscript returns the history to start from and where to record. With
// -resume the file is loaded and appended to; otherwise a new timestamped file
// is created.
func openTranscript(o options) ([]llm.Message, *transcript.Writer, error) {
	if o.resume != "" {
		history, err := transcript.Load(o.resume)
		if err != nil {
			return nil, nil, err
		}
		w, err := transcript.Create(o.resume)
		return history, w, err
	}
	dir := o.sessionDir
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return nil, nil, fmt.Errorf("find a place for transcripts (use -sessions): %w", err)
		}
		dir = filepath.Join(base, "kiln-lite", "sessions")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create sessions directory: %w", err)
	}
	w, err := transcript.Create(filepath.Join(dir, time.Now().UTC().Format("20060102-150405")+".jsonl"))
	return nil, w, err
}

// isTerminal reports whether r is an interactive terminal.
func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
