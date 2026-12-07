//go:build darwin || linux

package devcoord

import (
	"errors"
	"os/exec"
	"syscall"
)

func platformSupported() bool             { return true }
func configureProcessGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
func signalGroup(pid int, kill bool) error {
	signal := syscall.SIGTERM
	if kill {
		signal = syscall.SIGKILL
	}
	return syscall.Kill(-pid, signal)
}
func isGone(err error) bool { return errors.Is(err, syscall.ESRCH) }
