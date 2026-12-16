package sandbox_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeep2194/kiln-lite/internal/sandbox"
)

func newRoot(t *testing.T) (*sandbox.Root, string) {
	t.Helper()
	dir := t.TempDir()
	r, err := sandbox.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r, r.Dir()
}

func TestRel(t *testing.T) {
	r, dir := newRoot(t)
	tests := []struct {
		in      string
		want    string
		outside bool
		wantErr bool
	}{
		{in: "a.txt", want: "a.txt"},
		{in: "./sub/../a.txt", want: "a.txt"},
		{in: filepath.Join(dir, "x", "y.txt"), want: filepath.Join("x", "y.txt")},
		{in: "../escape", outside: true},
		{in: "sub/../../escape", outside: true},
		{in: "/etc/passwd", outside: true},
		{in: filepath.Dir(dir), outside: true},
		{in: "", wantErr: true},
	}
	for _, tt := range tests {
		got, err := r.Rel(tt.in)
		switch {
		case tt.outside:
			if !errors.Is(err, sandbox.ErrOutside) {
				t.Errorf("Rel(%q) err = %v, want ErrOutside", tt.in, err)
			}
		case tt.wantErr:
			if err == nil {
				t.Errorf("Rel(%q) want error", tt.in)
			}
		case err != nil || got != tt.want:
			t.Errorf("Rel(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
		}
	}
}

func TestWriteReadRoundTrip(t *testing.T) {
	r, dir := newRoot(t)
	if err := r.WriteFile("deep/er/f.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	got, err := r.ReadFile(filepath.Join(dir, "deep", "er", "f.txt"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestSymlinkEscapeIsRefused(t *testing.T) {
	r, dir := newRoot(t)
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := r.ReadFile("link/secret.txt"); err == nil {
		t.Error("read through escaping symlink succeeded")
	}
	if err := r.WriteFile("link/new.txt", []byte("x")); err == nil {
		t.Error("write through escaping symlink succeeded")
	}
	if _, err := os.Stat(filepath.Join(outside, "new.txt")); err == nil {
		t.Error("file was created outside the sandbox")
	}
}

func TestReadRefusals(t *testing.T) {
	r, dir := newRoot(t)
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	big := make([]byte, sandbox.MaxFileBytes+1)
	if err := os.WriteFile(filepath.Join(dir, "big"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"d": "directory", "big": "limit", "missing": "no such file"} {
		_, err := r.ReadFile(name)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ReadFile(%q) err = %v, want %q", name, err, want)
		}
	}
}
