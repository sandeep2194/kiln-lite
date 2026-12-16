package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandeep2194/kiln-lite/internal/guard"
	"github.com/sandeep2194/kiln-lite/internal/sandbox"
	"github.com/sandeep2194/kiln-lite/internal/tools"
)

func newRoot(t *testing.T) *sandbox.Root {
	t.Helper()
	r, err := sandbox.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func in(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type m = map[string]any

func TestRead(t *testing.T) {
	root := newRoot(t)
	if err := root.WriteFile("f.txt", []byte("one\ntwo\nthree\n")); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("bin", []byte("a\x00b")); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		input   any
		want    string
		wantErr string
	}{
		{"whole file", m{"path": "f.txt"}, "     1\tone\n     2\ttwo\n     3\tthree\n", ""},
		{"offset", m{"path": "f.txt", "offset": 2}, "     2\ttwo\n     3\tthree\n", ""},
		{"limit", m{"path": "f.txt", "limit": 1}, "     1\tone\n", ""},
		{"offset and limit", m{"path": "f.txt", "offset": 2, "limit": 1}, "     2\ttwo\n", ""},
		{"past end", m{"path": "f.txt", "offset": 9}, "", "past the end"},
		{"negative", m{"path": "f.txt", "offset": -1}, "", "negative"},
		{"outside", m{"path": "../x"}, "", "outside"},
		{"missing", m{"path": "nope"}, "", "no such file"},
		{"binary", m{"path": "bin"}, "", "binary"},
		{"unknown field", m{"path": "f.txt", "bogus": 1}, "", "invalid input"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tools.Read{Root: root}.Run(context.Background(), in(t, tt.input))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestReadClipsLargeOutput(t *testing.T) {
	root := newRoot(t)
	if err := root.WriteFile("big.txt", []byte(strings.Repeat("x\n", 100_000))); err != nil {
		t.Fatal(err)
	}
	got, err := tools.Read{Root: root}.Run(context.Background(), in(t, m{"path": "big.txt"}))
	if err != nil || !strings.Contains(got, "output cut") || len(got) > 70<<10 {
		t.Fatalf("len %d, err %v", len(got), err)
	}
}

func TestWrite(t *testing.T) {
	root := newRoot(t)
	out, err := tools.Write{Root: root}.Run(context.Background(), in(t, m{"path": "a/b.txt", "content": "hi"}))
	if err != nil || !strings.Contains(out, "2 bytes") {
		t.Fatalf("out %q err %v", out, err)
	}
	if b, _ := os.ReadFile(filepath.Join(root.Dir(), "a", "b.txt")); string(b) != "hi" {
		t.Errorf("file = %q", b)
	}
	if _, err := (tools.Write{Root: root}).Run(context.Background(), in(t, m{"path": "../x", "content": "no"})); err == nil {
		t.Error("write outside sandbox succeeded")
	}
	huge := strings.Repeat("x", 3<<20)
	if _, err := (tools.Write{Root: root}).Run(context.Background(), in(t, m{"path": "h", "content": huge})); err == nil {
		t.Error("oversized write succeeded")
	}
}

func TestEdit(t *testing.T) {
	tests := []struct {
		name     string
		start    string
		input    m
		wantFile string
		wantErr  string
	}{
		{"single", "a b c", m{"old_text": "b", "new_text": "X"}, "a X c", ""},
		{"multiline", "l1\nl2\nl3\n", m{"old_text": "l2\n", "new_text": ""}, "l1\nl3\n", ""},
		{"ambiguous", "a a", m{"old_text": "a", "new_text": "b"}, "a a", "matches 2 places"},
		{"replace all", "a a", m{"old_text": "a", "new_text": "b", "replace_all": true}, "b b", ""},
		{"missing text", "abc", m{"old_text": "z", "new_text": "y"}, "abc", "not found"},
		{"empty old", "abc", m{"old_text": "", "new_text": "y"}, "abc", "must not be empty"},
		{"new text may contain old", "a", m{"old_text": "a", "new_text": "aa"}, "aa", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := newRoot(t)
			if err := root.WriteFile("f", []byte(tt.start)); err != nil {
				t.Fatal(err)
			}
			tt.input["path"] = "f"
			_, err := tools.Edit{Root: root}.Run(context.Background(), in(t, tt.input))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(filepath.Join(root.Dir(), "f")); string(b) != tt.wantFile {
				t.Errorf("file = %q, want %q", b, tt.wantFile)
			}
		})
	}
}

func bash(t *testing.T, mutate func(*tools.Bash)) tools.Bash {
	t.Helper()
	b := tools.Bash{Root: newRoot(t), Timeout: 5 * time.Second}
	if mutate != nil {
		mutate(&b)
	}
	return b
}

func TestBashRunsInRootWithScrubbedEnv(t *testing.T) {
	t.Setenv("KILN_LITE_TEST_SECRET", "hunter2")
	b := bash(t, nil)
	out, err := b.Run(context.Background(), in(t, m{"command": "pwd; echo \"secret=[$KILN_LITE_TEST_SECRET]\""}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, b.Root.Dir()) {
		t.Errorf("pwd not in root: %q", out)
	}
	if !strings.Contains(out, "secret=[]") {
		t.Errorf("environment leaked: %q", out)
	}
}

func TestBashFailureReportsExitStatusAndOutput(t *testing.T) {
	_, err := bash(t, nil).Run(context.Background(), in(t, m{"command": "echo oops >&2; exit 3"}))
	if err == nil || !strings.Contains(err.Error(), "oops") || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("err = %v", err)
	}
}

func TestBashTimeoutKillsTheWholeProcessGroup(t *testing.T) {
	marker := "child-survived"
	b := bash(t, func(b *tools.Bash) { b.Timeout = 300 * time.Millisecond })
	start := time.Now()
	// The background child would write the marker after the timeout if it were not killed with the shell.
	_, err := b.Run(context.Background(), in(t, m{"command": "(sleep 1; echo x > " + marker + ") & sleep 30"}))
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("took %v", time.Since(start))
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(b.Root.Dir(), marker)); err == nil {
		t.Error("background child outlived the timeout")
	}
}

func TestBashCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := bash(t, nil).Run(ctx, in(t, m{"command": "sleep 30"}))
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("err = %v", err)
	}
}

func TestBashOutputCap(t *testing.T) {
	b := bash(t, func(b *tools.Bash) { b.MaxOutput = 100 })
	out, err := b.Run(context.Background(), in(t, m{"command": "head -c 5000 /dev/zero | tr '\\0' a"}))
	if err != nil || !strings.Contains(out, "output cut") || len(out) > 200 {
		t.Fatalf("len %d err %v", len(out), err)
	}
}

func TestBashInputValidation(t *testing.T) {
	for _, input := range []m{{"command": ""}, {"command": "  "}, {"command": "ls", "timeout_seconds": -1}, {"cmd": "ls"}} {
		if _, err := bash(t, nil).Run(context.Background(), in(t, input)); err == nil {
			t.Errorf("input %v accepted", input)
		}
	}
}

func TestBashGuardAndConfirmation(t *testing.T) {
	tests := []struct {
		name     string
		confirm  tools.Confirmer
		wantRun  bool
		wantDeny bool
	}{
		{"no confirmer denies", nil, false, true},
		{"declined", func(context.Context, string, []guard.Finding) (bool, error) { return false, nil }, false, true},
		{"approved", func(context.Context, string, []guard.Finding) (bool, error) { return true, nil }, true, false},
		{"confirm error", func(context.Context, string, []guard.Finding) (bool, error) { return true, errors.New("tty gone") }, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := bash(t, func(b *tools.Bash) { b.Confirm = tt.confirm })
			if err := b.Root.WriteFile("victim/file", []byte("x")); err != nil {
				t.Fatal(err)
			}
			_, err := b.Run(context.Background(), in(t, m{"command": "rm -rf victim"}))
			_, statErr := os.Stat(filepath.Join(b.Root.Dir(), "victim"))
			ran := statErr != nil
			if ran != tt.wantRun {
				t.Errorf("ran = %v, want %v (err %v)", ran, tt.wantRun, err)
			}
			if tt.wantDeny && !errors.Is(err, tools.ErrDenied) {
				t.Errorf("err = %v, want ErrDenied", err)
			}
			if !tt.wantRun && err == nil {
				t.Error("blocked command reported success")
			}
		})
	}
}

func TestBashConfirmerSeesFindings(t *testing.T) {
	var gotCmd string
	var gotRules []string
	b := bash(t, func(b *tools.Bash) {
		b.Confirm = func(_ context.Context, cmd string, fs []guard.Finding) (bool, error) {
			gotCmd = cmd
			for _, f := range fs {
				gotRules = append(gotRules, f.Rule)
			}
			return false, nil
		}
	})
	_, _ = b.Run(context.Background(), in(t, m{"command": "git push --force"}))
	if gotCmd != "git push --force" || len(gotRules) != 1 || gotRules[0] != "git-force-push" {
		t.Errorf("cmd %q rules %v", gotCmd, gotRules)
	}
}

func TestRegistry(t *testing.T) {
	root := newRoot(t)
	reg, err := tools.NewRegistry(tools.Write{Root: root}, tools.Read{Root: root}, tools.Bash{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range reg.Specs() {
		names = append(names, s.Name)
		if !json.Valid(s.Schema) {
			t.Errorf("%s: invalid schema", s.Name)
		}
	}
	if strings.Join(names, ",") != "bash,read,write" {
		t.Errorf("names = %v", names)
	}
	if _, ok := reg.Get("read"); !ok {
		t.Error("read missing")
	}
	if _, ok := reg.Get("nope"); ok {
		t.Error("nope found")
	}
	if _, err := tools.NewRegistry(tools.Read{Root: root}, tools.Read{Root: root}); err == nil {
		t.Error("duplicate accepted")
	}
}
