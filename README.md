# kiln-lite

A small coding-agent harness in Go. It runs the usual loop — send the conversation to a model, run the tools it
asks for, send the results back — with the parts that make such a loop safe to leave running: a sandboxed shell,
a guard that stops destructive commands until a person approves them, provider fallback, and a transcript you
can resume from.

Standard library only, no third-party dependencies. About 3,000 lines of code and 1,800 of tests.

## What it does

- **Agent loop** with streaming text and tool calls, a turn limit, and clean cancellation (Ctrl-C ends the turn,
  not the program; every tool call still gets an answer so the history stays valid).
- **Tools:** `read`, `write`, `edit`, `bash`, plus any tool exposed by an **MCP server over stdio**.
- **Sandbox:** file tools are confined to `-root` with `os.Root` (`..` and symlink escapes are refused by the
  OS-level lookup). `bash` runs in that directory, in its own process group, with a timeout, an output cap and a
  scrubbed environment (provider API keys are not inherited).
- **Destructive-command guard:** `rm -r`, `git push --force`, `git reset --hard`, `DROP TABLE`, `DELETE` without
  `WHERE`, `dd of=`, `curl | sh` and friends need a typed `y`. With no terminal to ask on, they are denied.
- **Two providers behind one interface:** Anthropic Messages and any OpenAI-compatible Chat Completions
  endpoint, chained with **fallback** on rate limits, 5xx, auth and network errors.
- **JSONL transcript** of every message; `-resume` continues a session.
- **Plain CLI:** an interactive prompt, or `-p "..."` for one shot.

## Architecture

```
                         cmd/kiln-lite
              flags · env · wiring · terminal I/O · confirm prompt
                              │
                              ▼
   ┌──────────────────────  internal/agent  ──────────────────────┐
   │  loop: Stream ─► assistant msg ─► tool calls ─► results ─┐   │
   │         ▲                                                │   │
   │         └────────────────────────────────────────────────┘   │
   └───────┬─────────────────────┬──────────────────┬─────────────┘
           │ llm.Provider        │ tools.Registry   │ Recorder
           ▼                     ▼                  ▼
   ┌───────────────┐     ┌───────────────────┐   internal/transcript
   │ llm.Fallback  │     │ read write edit   │   (JSONL, append-only)
   │  ┌─────────┐  │     │ bash ─► guard ─┐  │
   │  │anthropic│  │     │        sandbox │  │
   │  ├─────────┤  │     │ mcp tools ─────┼──┼─► stdio JSON-RPC
   │  │ openai  │  │     └────────────────┴──┘   to MCP servers
   │  └─────────┘  │            internal/mcp
   └───────────────┘
        internal/llm
```

| package | job |
|---|---|
| `internal/llm` | Provider-neutral messages and blocks, the `Provider` interface, error classification, SSE reader, `Fallback` |
| `internal/llm/anthropic`, `openai` | Wire formats: request building and stream assembly |
| `internal/llmtest` | Scripted fake provider for deterministic tests |
| `internal/agent` | The loop; emits events for a UI, records messages |
| `internal/tools` | Tool interface and registry; read/write/edit/bash |
| `internal/sandbox` | `os.Root`-backed path confinement |
| `internal/guard` | Destructive-command detection |
| `internal/mcp` | Stdio MCP client and tool adapter |
| `internal/transcript` | JSONL writer and loader |

## Design decisions

**One neutral message model.** Messages hold blocks (`text`, `tool_use`, `tool_result`); tool results travel in
user messages, as Anthropic does. The OpenAI adapter translates to `tool_calls` and `role: "tool"` messages and back,
so the loop and the transcript never see a provider's shape.

**Providers return a finished response.** `Stream(ctx, req, onText)` calls `onText` for deltas and returns the
assembled message with stop reason and usage. The loop never handles partial tool-call JSON, and a stream that ends
early or carries invalid tool arguments is an error rather than a half-formed call.

**Fallback never splices answers.** A provider is skipped on rate limit, server, auth or network errors, but only
if it had not yet streamed text. After the first delta the user has seen that provider's answer; replaying the
turn on another would print two answers glued together, so the error is returned instead. Bad requests and
cancellation never fall back: they would fail the same way, or the caller asked for it. Every turn starts again at
the primary, so a recovered provider is picked up without state to manage.

**Tool failures are data.** A tool error, an unknown tool name, or invalid arguments become an `is_error` tool
result the model can read and correct. Only infrastructure failures (provider down, transcript unwritable) end a run.
Tool input is decoded with unknown fields rejected, so a misspelt argument is reported instead of ignored.

**Edits must be unambiguous.** `edit` fails unless `old_text` matches exactly once (or `replace_all` is set),
which forces the model to read before it edits and to include enough context.

**Confinement by the operating system, not by string checks.** File tools use `os.Root`, so a symlink that
points outside the directory is refused at lookup time; there is no check-then-open race to lose.

**Transcripts survive crashes.** One JSON object per line, written with one `Write` call, file mode `0600`.
Loading ignores a torn last line, rejects corruption anywhere else, and drops a trailing assistant message whose
tool calls never got answers (providers reject that history).

## The guard

`internal/guard` reads a shell command and returns the reasons it needs confirmation. It splits the line at
`; & | ( ) `` ` `` and newlines with a small quote-aware tokenizer, looks through wrappers (`sudo`, `env`, `xargs`,
`nohup`, `VAR=x` prefixes), recurses into `sh -c '…'` and `eval`, and checks each simple command against rules:

| area | flagged |
|---|---|
| files | `rm` with `-r`/`-R`/`--recursive`; `find -delete` / `-exec rm`; `dd of=`; `mkfs*`, `shred`, `wipefs`, `fdisk`; recursive `chmod`/`chown`; writes to raw devices |
| git | `push --force` / `-f` / `--force-with-lease` / `--delete` / `+refspec` / `:branch`; `reset --hard`; `clean -f`; `branch -D`; `checkout .` / `restore .`; `stash drop` |
| data | `DROP TABLE/DATABASE/SCHEMA/INDEX/VIEW`, `TRUNCATE`, `ALTER TABLE … DROP`, `DELETE FROM` with no `WHERE`, `FLUSHALL`/`FLUSHDB` |
| other | `docker … prune`, `docker volume rm`, `kubectl delete`, `curl … \| sh`, shutdown/reboot, fork bombs |

A flagged command is shown with its reasons and runs only after `y`. With no terminal on stdin (`-p` in a
pipeline, CI) it is denied, and the model is told why so it can ask instead of retrying.

The guard is table-tested, including the near misses that must *not* trigger (`rm -f file`, `git push origin main`,
`DELETE … WHERE …`, `grep 'rm -rf' docs`).

## How to run

```bash
go build -o kiln-lite ./cmd/kiln-lite

export ANTHROPIC_API_KEY=...        # and/or OPENAI_API_KEY=... (OPENAI_BASE_URL for compatible servers)
export ANTHROPIC_MODEL=...          # model names are yours to choose; there are no defaults
export OPENAI_MODEL=...

./kiln-lite -root ./my-project                      # interactive; /exit to leave
./kiln-lite -root ./my-project -p "add a --version flag"
./kiln-lite -providers openai,anthropic             # explicit fallback order
./kiln-lite -mcp mcp.json                           # add MCP tools
./kiln-lite -resume ~/.config/kiln-lite/sessions/20260101-120000.jsonl
```

With both providers configured the default order is Anthropic then OpenAI-compatible. A local server (for example
one on `http://localhost:8080/v1`) needs only `OPENAI_BASE_URL` and a model.

MCP configuration:

```json
{"servers": {"files": {"command": "npx", "args": ["-y", "some-mcp-server"], "env": {"TOKEN": "${MY_TOKEN}"}}}}
```

Remote tools appear to the model as `<server>__<tool>`. Servers inherit only `PATH`, `HOME`, `USER`, `LANG` and
`TMPDIR` plus the variables listed in `env` (`${VAR}` is expanded from your environment).

Flags: `-root`, `-providers`, `-anthropic-model`, `-openai-model`, `-mcp`, `-sessions`, `-resume`, `-p`, `-system`,
`-bash-timeout`, `-max-turns`. Assistant text goes to stdout; the tool trace and prompts go to stderr.

## Development

```bash
scripts/ci.sh                   # gofmt check, go vet, go test -race
golangci-lint run ./...         # config in .golangci.yml (golangci-lint v2)
```

Loop, fallback, guard, sandbox and transcript tests need no network: the agent tests use `internal/llmtest`, a
fake provider that replays scripted steps (text, tool calls, errors) and records the requests it received. The
provider packages are tested against `httptest` servers that stream canned SSE, and the MCP client against a
fake server that is the test binary re-executed. `cmd/kiln-lite` has end-to-end tests that run the whole program
against a scripted HTTP API.

CI is in `.github/workflows/ci.yml`.

## Limitations

- **The guard is a heuristic, not a security boundary.** Variables, encoded payloads, scripts that delete
  internally (`python -c`, a Makefile target) or `$(…)` inside double quotes can get past it, and some safe
  commands are flagged (a quoted `DROP TABLE` in an `echo`). Read what you approve.
- **Working-directory confinement is not a jail.** File tools cannot leave `-root`, but a shell command can name
  any absolute path the user account can reach. For untrusted use, run the whole program in a container or VM.
- Unix-first: process-group kill on timeout is unix-only (elsewhere only the shell is killed).
- Tools run one after another; there is no parallel tool execution.
- No context-window management: a long session eventually exceeds the model's limit. There is no summarising
  or trimming, and no token or cost budget beyond `-max-turns`.
- No retry with backoff inside one provider; a failure either falls back or ends the turn. Rate-limit
  `Retry-After` is parsed but not acted on.
- MCP: tools over stdio only (no resources, prompts, sampling or HTTP transport), no cancellation notice to the
  server when a call times out, and server stderr is discarded.
- Text only: no images or documents, no extended-thinking blocks.
- A plain line-based prompt, not a full-screen TUI.

## License

MIT
