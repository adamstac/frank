//go:build darwin || linux

package devlistener

import (
	"fmt"
	"syscall"
)

func requireSocket(fd int) error {
	var status syscall.Stat_t
	if err := syscall.Fstat(fd, &status); err != nil {
		return fmt.Errorf("inspect descriptor: %w", err)
	}
	if status.Mode&syscall.S_IFMT != syscall.S_IFSOCK {
		return fmt.Errorf("inspect descriptor: expected a socket")
	}
	return nil
}

func closeSocket(fd int) error {
	if requireSocket(fd) != nil {
		return nil
	}
	return syscall.Close(fd)
}

func inspectKind(fd int) error {
	addr, err := syscall.Getsockname(fd)
	if err != nil {
		return fmt.Errorf("inspect socket family: %w", err)
	}
	if _, ok := addr.(*syscall.SockaddrInet4); !ok {
		return fmt.Errorf("inspect socket family: expected AF_INET")
	}
	typ, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE)
	if err != nil {
		return fmt.Errorf("inspect socket type: %w", err)
	}
	if typ != syscall.SOCK_STREAM {
		return fmt.Errorf("inspect socket type: expected SOCK_STREAM")
	}
	return nil
}
