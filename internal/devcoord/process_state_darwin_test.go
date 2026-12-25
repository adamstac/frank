//go:build darwin

package devcoord

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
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

func TestServerForAnotherProcessorSaysHowToBuildIt(t *testing.T) {
	err := &os.PathError{Op: "fork/exec", Path: "/private/secret", Err: syscall.EBADARCH}
	want := `bad CPU type in executable; go built it for another system, so run "unset GOOS GOARCH", or "go env -u GOOS GOARCH" if you set them with go env -w`
	if got := startReason("server", err); got != want {
		t.Errorf("reason=%q\n want=%q", got, want)
	}
}
