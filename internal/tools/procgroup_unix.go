//go:build unix

package tools

import (
	"os/exec"
	"syscall"
)

// ownProcessGroup puts the command in its own process group so a timeout can
// kill the shell and everything it started, not just the shell.
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
