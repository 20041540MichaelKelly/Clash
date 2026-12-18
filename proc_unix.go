//go:build unix

package clash

import (
	"os/exec"
	"syscall"
)

// inOwnGroup makes cancelling a command kill every process it started, not
// just the first (tsc is a Node launcher for a native compiler).
func inOwnGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
