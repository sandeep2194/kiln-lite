package llm_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sandeep2194/kiln-lite/internal/llm"
	"github.com/sandeep2194/kiln-lite/internal/llmtest"
)

func failing(kind llm.ErrKind) error {
	return &llm.Error{Provider: "p", Kind: kind, Err: errors.New("boom")}
}

func TestFallback(t *testing.T) {
	ok := llmtest.Step{Text: "from backup"}
	tests := []struct {
		name       string
		primary    []llmtest.Step
		wantText   string
		wantErr    bool
		wantBackup int // requests the backup should see
	}{
		{"rate limit falls back", []llmtest.Step{{Err: failing(llm.KindRateLimit)}}, "from backup", false, 1},
		{"server error falls back", []llmtest.Step{{Err: failing(llm.KindServer)}}, "from backup", false, 1},
		{"auth error falls back", []llmtest.Step{{Err: failing(llm.KindAuth)}}, "from backup", false, 1},
		{"network error falls back", []llmtest.Step{{Err: failing(llm.KindNetwork)}}, "from backup", false, 1},
		{"bad request does not", []llmtest.Step{{Err: failing(llm.KindBadRequest)}}, "", true, 0},
		{"untyped error does not", []llmtest.Step{{Err: errors.New("weird")}}, "", true, 0},
		{"error after streamed text does not", []llmtest.Step{{Text: "half", Err: failing(llm.KindServer)}}, "", true, 0},
		{"primary success skips backup", []llmtest.Step{{Text: "from primary"}}, "from primary", false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			primary := llmtest.New("primary", tt.primary...)
			backup := llmtest.New("backup", ok)
			f, err := llm.NewFallback(primary, backup)
			if err != nil {
				t.Fatal(err)
			}
			var streamed strings.Builder
			resp, err := f.Stream(context.Background(), llm.Request{}, func(s string) { streamed.WriteString(s) })
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && resp.Message.Text() != tt.wantText {
				t.Errorf("text = %q, want %q", resp.Message.Text(), tt.wantText)
			}
			if got := len(backup.Requests()); got != tt.wantBackup {
				t.Errorf("backup saw %d requests, want %d", got, tt.wantBackup)
			}
		})
	}
}

func TestFallbackReportsSkippedProvider(t *testing.T) {
	f, err := llm.NewFallback(
		llmtest.New("a", llmtest.Step{Err: failing(llm.KindRateLimit)}),
		llmtest.New("b", llmtest.Step{Text: "ok"}),
	)
	if err != nil {
		t.Fatal(err)
	}
	var skipped []string
	f.OnFallback = func(from string, _ error) { skipped = append(skipped, from) }
	resp, err := f.Stream(context.Background(), llm.Request{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 1 || skipped[0] != "a" || resp.Provider != "b" {
		t.Errorf("skipped = %v, provider = %q", skipped, resp.Provider)
	}
}

func TestFallbackStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	backup := llmtest.New("backup", llmtest.Step{Text: "x"})
	f, err := llm.NewFallback(llmtest.New("a", llmtest.Step{Text: "y"}), backup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Stream(ctx, llm.Request{}, nil); err == nil {
		t.Fatal("want error")
	}
	if len(backup.Requests()) != 0 {
		t.Error("backup must not be tried after cancel")
	}
}

func TestNewFallbackNeedsProvider(t *testing.T) {
	if _, err := llm.NewFallback(); err == nil {
		t.Fatal("want error")
	}
}

func TestStatusErrorKinds(t *testing.T) {
	tests := []struct {
		status int
		kind   llm.ErrKind
		worth  bool
	}{
		{429, llm.KindRateLimit, true},
		{401, llm.KindAuth, true},
		{403, llm.KindAuth, true},
		{500, llm.KindServer, true},
		{529, llm.KindServer, true},
		{400, llm.KindBadRequest, false},
		{404, llm.KindBadRequest, false},
	}
	for _, tt := range tests {
		e := llm.StatusError("p", tt.status, 0, "x")
		if e.Kind != tt.kind || e.FallbackWorthy() != tt.worth {
			t.Errorf("status %d: kind %s worth %v", tt.status, e.Kind, e.FallbackWorthy())
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	tests := map[string]int{"3": 3, "": 0, "abc": 0, "-2": 0}
	for in, want := range tests {
		if got := llm.ParseRetryAfter(in); int(got.Seconds()) != want {
			t.Errorf("%q = %v, want %ds", in, got, want)
		}
	}
}
