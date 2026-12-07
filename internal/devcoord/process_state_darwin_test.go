//go:build darwin

package devcoord

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

func processTerminated(ctx context.Context, pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	} else if err != nil {
		return false
	}
	state, err := exec.CommandContext(ctx, "/bin/ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	}
	stateText := strings.TrimSpace(string(state))
	return len(stateText) > 0 && (stateText[0] == 'Z' || stateText[0] == 'X' || stateText[0] == 'x')
}
