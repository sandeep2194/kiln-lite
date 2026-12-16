package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/sandeep2194/kiln-lite/internal/agent"
	"github.com/sandeep2194/kiln-lite/internal/guard"
	"github.com/sandeep2194/kiln-lite/internal/llm"
)

// maxEchoed bounds how much of a tool call or result is shown on screen.
const maxEchoed = 300

// console is the plain terminal front end: assistant text goes to out, the
// tool trace and prompts go to errOut, so piping stdout keeps only the answer.
type console struct {
	in          *bufio.Reader
	out, errOut io.Writer
	interactive bool // can we ask the user a question?
}

// confirm implements tools.Confirmer by asking on the terminal. Without an
// interactive terminal it denies: a flagged command never runs unattended.
func (c *console) confirm(_ context.Context, command string, findings []guard.Finding) (bool, error) {
	fmt.Fprintf(c.errOut, "\n⚠ this command needs confirmation:\n  %s\n", command)
	for _, f := range findings {
		fmt.Fprintf(c.errOut, "  - %s\n", f.Detail)
	}
	if !c.interactive {
		fmt.Fprintln(c.errOut, "  (no terminal to ask on: denied)")
		return false, nil
	}
	fmt.Fprint(c.errOut, "run it? [y/N] ")
	line, err := c.in.ReadString('\n')
	if err != nil && line == "" {
		return false, fmt.Errorf("read answer: %w", err)
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}

// render prints agent events as they happen.
func (c *console) render(e agent.Event) {
	switch e.Kind {
	case agent.EventText:
		fmt.Fprint(c.out, e.Text)
	case agent.EventToolCall:
		fmt.Fprintf(c.errOut, "\n● %s %s\n", e.Tool, short(compact(e.Input)))
	case agent.EventToolResult:
		mark := "  ↳"
		if e.IsError {
			mark = "  ✗"
		}
		fmt.Fprintf(c.errOut, "%s %s\n", mark, short(strings.TrimSpace(e.Text)))
	}
}

// turn runs one prompt. Ctrl-C during the turn cancels it and returns to the
// prompt; at the prompt, Ctrl-C ends the program as usual.
func (c *console) turn(ctx context.Context, a *agent.Agent, history []llm.Message, prompt string) []llm.Message {
	turnCtx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	next, err := a.Run(turnCtx, history, prompt)
	fmt.Fprintln(c.out)
	switch {
	case err == nil:
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(c.errOut, "(interrupted)")
	default:
		fmt.Fprintf(c.errOut, "error: %v\n", err)
	}
	return next
}

// repl reads prompts until EOF or /exit.
func (c *console) repl(ctx context.Context, a *agent.Agent, history []llm.Message) []llm.Message {
	for ctx.Err() == nil {
		fmt.Fprint(c.errOut, "\n> ")
		line, err := c.in.ReadString('\n')
		prompt := strings.TrimSpace(line)
		switch {
		case prompt == "/exit" || prompt == "/quit":
			return history
		case prompt != "":
			history = c.turn(ctx, a, history, prompt)
		}
		if err != nil {
			return history
		}
	}
	return history
}

func compact(raw json.RawMessage) string {
	return strings.Join(strings.Fields(string(raw)), " ")
}

func short(s string) string {
	s = strings.ReplaceAll(s, "\n", " ⏎ ")
	if r := []rune(s); len(r) > maxEchoed {
		return string(r[:maxEchoed]) + "…"
	}
	return s
}
