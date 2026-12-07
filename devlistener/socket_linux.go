//go:build linux

package devlistener

import (
	"fmt"
	"net"
	"syscall"
)

func inspectListening(listener *net.TCPListener) error {
	raw, err := listener.SyscallConn()
	if err != nil {
		return fmt.Errorf("access listening socket: %w", err)
	}
	var inspectErr error
	if err := raw.Control(func(fd uintptr) {
		accepting, err := syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_ACCEPTCONN)
		if err != nil {
			inspectErr = fmt.Errorf("inspect listening state: %w", err)
		} else if accepting != 1 {
			inspectErr = fmt.Errorf("inspect listening state: socket is not listening")
		}
	}); err != nil {
		return fmt.Errorf("control listening socket: %w", err)
	}
	return inspectErr
}
