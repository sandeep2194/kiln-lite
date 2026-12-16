// Package sandbox confines file access to a working directory.
//
// File tools go through os.Root, so ".." components and symlinks that point
// outside the directory are refused by the operating-system-level lookup, not
// by string checks that a symlink could slip past.
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MaxFileBytes is the largest file the sandbox will read in one call.
const MaxFileBytes = 4 << 20

// ErrOutside means a path resolves outside the sandbox directory.
var ErrOutside = errors.New("path is outside the working directory")

// Root is a directory that file operations are confined to.
type Root struct {
	dir  string
	root *os.Root
}

// Open confines operations to dir, which must exist.
func Open(dir string) (*Root, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", dir, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", dir, err)
	}
	r, err := os.OpenRoot(resolved)
	if err != nil {
		return nil, fmt.Errorf("open %q: %w", resolved, err)
	}
	return &Root{dir: resolved, root: r}, nil
}

// Dir returns the absolute directory.
func (r *Root) Dir() string { return r.dir }

// Close releases the directory handle.
func (r *Root) Close() error { return r.root.Close() }

// Rel turns a path (absolute or relative to the directory) into a clean path
// relative to the directory, or ErrOutside.
func (r *Root) Rel(p string) (string, error) {
	if p == "" {
		return "", errors.New("path is empty")
	}
	if filepath.IsAbs(p) {
		rel, err := filepath.Rel(r.dir, filepath.Clean(p))
		if err != nil {
			return "", fmt.Errorf("%w: %s", ErrOutside, p)
		}
		p = rel
	}
	p = filepath.Clean(p)
	if p == ".." || strings.HasPrefix(p, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %s", ErrOutside, p)
	}
	return p, nil
}

// ReadFile reads a file inside the sandbox, refusing very large ones.
func (r *Root) ReadFile(p string) ([]byte, error) {
	rel, err := r.Rel(p)
	if err != nil {
		return nil, err
	}
	info, err := r.root.Stat(rel)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%s is a directory", rel)
	}
	if info.Size() > MaxFileBytes {
		return nil, fmt.Errorf("%s is %d bytes; the limit is %d", rel, info.Size(), MaxFileBytes)
	}
	return r.root.ReadFile(rel)
}

// WriteFile writes a file inside the sandbox, creating parent directories.
// An existing file keeps its permission bits.
func (r *Root) WriteFile(p string, data []byte) error {
	rel, err := r.Rel(p)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(rel); dir != "." {
		if err := r.root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return r.root.WriteFile(rel, data, 0o644)
}
