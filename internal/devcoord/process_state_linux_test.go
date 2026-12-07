//go:build linux

package devcoord

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func processTerminated(ctx context.Context, pid int) bool {
	if ctx.Err() != nil {
		return false
	}
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	} else if err != nil {
		return false
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if os.IsNotExist(err) {
		return true
	}
	if err != nil {
		return false
	}
	text := string(data)
	commandEnd := strings.LastIndexByte(text, ')')
	if commandEnd < 0 {
		return false
	}
	fields := strings.Fields(text[commandEnd+1:])
	return len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X" || fields[0] == "x")
}
