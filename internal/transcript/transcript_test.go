package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandeep2194/kiln-lite/internal/llm"
)

func toolUse() llm.Message {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: llm.BlockText, Text: "running"},
		{Type: llm.BlockToolUse, ID: "c1", Name: "bash", Input: []byte(`{"command":"ls"}`)},
	}}
}

func result() llm.Message {
	return llm.Message{Role: llm.RoleUser, Content: []llm.Block{{Type: llm.BlockToolResult, ID: "c1", Text: "a\nb", IsError: true}}}
}

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	w, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w.now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	want := []llm.Message{llm.TextMessage(llm.RoleUser, "hi"), toolUse(), result(), llm.TextMessage(llm.RoleAssistant, "done")}
	for _, m := range want {
		if err := w.Record(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if got := strings.Count(string(raw), "\n"); got != 4 {
		t.Errorf("lines = %d, want 4", got)
	}
	if !strings.Contains(string(raw), `"ts":"2026-01-02T03:04:05Z"`) {
		t.Errorf("timestamp missing: %s", raw)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", info.Mode().Perm())
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("loaded %d messages", len(got))
	}
	if got[1].ToolUses()[0].ID != "c1" || string(got[1].ToolUses()[0].Input) != `{"command":"ls"}` || !got[2].Content[0].IsError {
		t.Errorf("tool blocks lost: %+v", got)
	}
}

func entry(m llm.Message) string {
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return `{"ts":"1970-01-01T00:00:00Z","message":` + string(b) + "}\n"
}

func TestRead(t *testing.T) {
	user := entry(llm.TextMessage(llm.RoleUser, "hi"))
	tests := []struct {
		name    string
		in      string
		want    int
		wantErr bool
	}{
		{"empty", "", 0, false},
		{"blank lines skipped", "\n" + user + "\n", 1, false},
		{"torn last line ignored", user + `{"ts":"1970-01-01T00:00:00Z","mess`, 1, false},
		{"corrupt middle line", user + "garbage\n" + user, 0, true},
		{"bad role", `{"message":{"role":"robot","content":[]}}` + "\n", 0, true},
		{"unanswered tool call dropped", user + entry(toolUse()), 1, false},
		{"answered tool call kept", user + entry(toolUse()) + entry(result()), 3, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := read(strings.NewReader(tt.in))
			if (err != nil) != tt.wantErr || len(got) != tt.want {
				t.Fatalf("got %d messages, err %v; want %d, err %v", len(got), err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("want error")
	}
}
