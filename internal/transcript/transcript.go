// Package transcript stores a conversation as JSON Lines: one message per
// line, appended as it happens, so a crash loses at most the line being
// written and a session can be resumed from the file.
package transcript

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/sandeep2194/kiln-lite/internal/llm"
)

// maxLine bounds one transcript line when loading.
const maxLine = 16 << 20

// Entry is one line of the file.
type Entry struct {
	Time    time.Time   `json:"ts"`
	Message llm.Message `json:"message"`
}

// Writer appends messages to a file. It is safe for concurrent use.
type Writer struct {
	mu  sync.Mutex
	f   *os.File
	now func() time.Time
}

// Create opens path for appending, creating it with owner-only permissions:
// transcripts hold file contents and command output.
func Create(path string) (*Writer, error) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open transcript: %w", err)
	}
	return &Writer{f: f, now: time.Now}, nil
}

// Record appends one message. Each entry is written with a single Write call.
func (w *Writer) Record(m llm.Message) error {
	line, err := json.Marshal(Entry{Time: w.now().UTC(), Message: m})
	if err != nil {
		return fmt.Errorf("encode transcript entry: %w", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("write transcript: %w", err)
	}
	return nil
}

// Close closes the file.
func (w *Writer) Close() error { return w.f.Close() }

// Load reads a transcript back into a conversation history. A final line cut
// short by a crash is ignored; a malformed line anywhere else is an error. A
// trailing assistant message whose tool calls were never answered is dropped,
// because providers reject such a history.
func Load(path string) ([]llm.Message, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open transcript: %w", err)
	}
	defer f.Close()
	return read(f)
}

func read(r io.Reader) ([]llm.Message, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	var msgs []llm.Message
	var pendingErr error
	line := 0
	for sc.Scan() {
		line++
		if pendingErr != nil {
			return nil, pendingErr // the bad line was not the last one
		}
		if len(sc.Bytes()) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			pendingErr = fmt.Errorf("transcript line %d: %w", line, err)
			continue
		}
		if err := e.Message.Validate(); err != nil {
			return nil, fmt.Errorf("transcript line %d: %w", line, err)
		}
		msgs = append(msgs, e.Message)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read transcript: %w", err)
	}
	if n := len(msgs); n > 0 && msgs[n-1].Role == llm.RoleAssistant && len(msgs[n-1].ToolUses()) > 0 {
		msgs = msgs[:n-1]
	}
	return msgs, nil
}
