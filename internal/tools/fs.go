package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sandeep2194/kiln-lite/internal/llm"
	"github.com/sandeep2194/kiln-lite/internal/sandbox"
)

// maxReadOutput caps what one read call returns to the model.
const maxReadOutput = 64 << 10

// maxWriteBytes caps what one write call may store.
const maxWriteBytes = 2 << 20

// Read returns file contents with line numbers.
type Read struct{ Root *sandbox.Root }

// Spec implements Tool.
func (Read) Spec() llm.ToolSpec {
	return llm.ToolSpec{
		Name:        "read",
		Description: "Read a text file from the working directory. Lines are numbered. Use offset and limit to page through long files.",
		Schema: json.RawMessage(`{"type":"object","required":["path"],"properties":{
			"path":{"type":"string","description":"File path, relative to the working directory"},
			"offset":{"type":"integer","description":"First line to return, 1-based (default 1)"},
			"limit":{"type":"integer","description":"Maximum number of lines (default: as many as fit)"}}}`),
	}
}

// Run implements Tool.
func (t Read) Run(_ context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if in.Offset < 0 || in.Limit < 0 {
		return "", errors.New("offset and limit must not be negative")
	}
	data, err := t.Root.ReadFile(in.Path)
	if err != nil {
		return "", err
	}
	if strings.IndexByte(string(data[:min(len(data), 8192)]), 0) >= 0 {
		return "", fmt.Errorf("%s looks like a binary file", in.Path)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	start := max(in.Offset, 1) - 1
	if start >= len(lines) {
		return "", fmt.Errorf("offset %d is past the end of the file (%d lines)", in.Offset, len(lines))
	}
	end := len(lines)
	if in.Limit > 0 {
		end = min(end, start+in.Limit)
	}
	var b strings.Builder
	for i := start; i < end; i++ {
		fmt.Fprintf(&b, "%6d\t%s\n", i+1, lines[i])
	}
	return clip(b.String(), maxReadOutput), nil
}

// Write creates or overwrites a file.
type Write struct{ Root *sandbox.Root }

// Spec implements Tool.
func (Write) Spec() llm.ToolSpec {
	return llm.ToolSpec{
		Name:        "write",
		Description: "Create or overwrite a file in the working directory. Parent directories are created. Prefer edit for changing part of an existing file.",
		Schema: json.RawMessage(`{"type":"object","required":["path","content"],"properties":{
			"path":{"type":"string"},"content":{"type":"string","description":"Full new file contents"}}}`),
	}
}

// Run implements Tool.
func (t Write) Run(_ context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if len(in.Content) > maxWriteBytes {
		return "", fmt.Errorf("content is %d bytes; the limit is %d", len(in.Content), maxWriteBytes)
	}
	if err := t.Root.WriteFile(in.Path, []byte(in.Content)); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %d bytes to %s", len(in.Content), in.Path), nil
}

// Edit replaces text in an existing file.
type Edit struct{ Root *sandbox.Root }

// Spec implements Tool.
func (Edit) Spec() llm.ToolSpec {
	return llm.ToolSpec{
		Name: "edit",
		Description: "Replace exact text in a file. old_text must match exactly once (include enough surrounding lines to be unique), " +
			"or set replace_all to change every occurrence.",
		Schema: json.RawMessage(`{"type":"object","required":["path","old_text","new_text"],"properties":{
			"path":{"type":"string"},
			"old_text":{"type":"string","description":"Exact text to find"},
			"new_text":{"type":"string","description":"Replacement text"},
			"replace_all":{"type":"boolean"}}}`),
	}
}

// Run implements Tool.
func (t Edit) Run(_ context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Path       string `json:"path"`
		OldText    string `json:"old_text"`
		NewText    string `json:"new_text"`
		ReplaceAll bool   `json:"replace_all"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if in.OldText == "" {
		return "", errors.New("old_text must not be empty; use write to create a file")
	}
	data, err := t.Root.ReadFile(in.Path)
	if err != nil {
		return "", err
	}
	src := string(data)
	n := strings.Count(src, in.OldText)
	switch {
	case n == 0:
		return "", fmt.Errorf("old_text not found in %s", in.Path)
	case n > 1 && !in.ReplaceAll:
		return "", fmt.Errorf("old_text matches %d places in %s; add context to make it unique or set replace_all", n, in.Path)
	}
	limit := 1
	if in.ReplaceAll {
		limit = -1
	}
	out := strings.Replace(src, in.OldText, in.NewText, limit)
	if err := t.Root.WriteFile(in.Path, []byte(out)); err != nil {
		return "", err
	}
	if in.ReplaceAll {
		return fmt.Sprintf("replaced %d occurrences in %s", n, in.Path), nil
	}
	return "edited " + in.Path, nil
}
