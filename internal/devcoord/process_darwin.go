package devcoord

import (
	"errors"
	"syscall"
)

func groupEnded(_ int, killed error) bool { return killed != nil }

func otherSystem(err error) bool {
	return errors.Is(err, syscall.ENOEXEC) || errors.Is(err, syscall.EBADARCH)
}
