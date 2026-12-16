//go:build !unix

package tools

import "os/exec"

// ownProcessGroup is a no-op where process groups are unavailable; only the
// shell itself is killed on timeout.
func ownProcessGroup(*exec.Cmd) {}
