//go:build darwin || linux

package devlistener

import (
	"fmt"
	"net"
	"syscall"
)

func inspectSocket(listener *net.TCPListener) error {
	raw, err := listener.SyscallConn()
	if err != nil {
		return fmt.Errorf("access socket: %w", err)
	}
	var inspectErr error
	if err := raw.Control(func(fd uintptr) {
		addr, err := syscall.Getsockname(int(fd))
		if err != nil {
			inspectErr = fmt.Errorf("inspect socket family: %w", err)
			return
		}
		if _, ok := addr.(*syscall.SockaddrInet4); !ok {
			inspectErr = fmt.Errorf("inspect socket family: expected AF_INET")
			return
		}
		typ, err := syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_TYPE)
		if err != nil {
			inspectErr = fmt.Errorf("inspect socket type: %w", err)
		} else if typ != syscall.SOCK_STREAM {
			inspectErr = fmt.Errorf("inspect socket type: expected SOCK_STREAM")
		}
	}); err != nil {
		return fmt.Errorf("control socket: %w", err)
	}
	if inspectErr != nil {
		return inspectErr
	}
	return inspectListening(listener)
}
