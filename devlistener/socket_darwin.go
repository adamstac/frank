//go:build darwin

package devlistener

import (
	"errors"
	"fmt"
	"net"
	"syscall"
)

type acceptOperations struct {
	lock, unlock func()
	accept       func(int) (int, error)
	closeOnExec  func(int)
	close        func(int) error
}

func inspectListening(listener *net.TCPListener) error {
	raw, err := listener.SyscallConn()
	if err != nil {
		return fmt.Errorf("access listening socket: %w", err)
	}
	var inspectErr error
	if err := raw.Control(func(fd uintptr) {
		inspectErr = inspectAcceptedFD(int(fd), acceptOperations{
			lock:        syscall.ForkLock.RLock,
			unlock:      syscall.ForkLock.RUnlock,
			accept:      func(fd int) (int, error) { accepted, _, err := syscall.Accept(fd); return accepted, err },
			closeOnExec: syscall.CloseOnExec,
			close:       syscall.Close,
		})
	}); err != nil {
		return fmt.Errorf("control listening socket: %w", err)
	}
	return inspectErr
}

func inspectAcceptedFD(fd int, operations acceptOperations) error {
	operations.lock()
	defer operations.unlock()
	accepted, acceptErr := operations.accept(fd)
	switch {
	case acceptErr == nil:
		operations.closeOnExec(accepted)
		if closeErr := operations.close(accepted); closeErr != nil {
			return fmt.Errorf("close accepted listening-state probe: %w", closeErr)
		}
		return nil
	case errors.Is(acceptErr, syscall.EAGAIN), errors.Is(acceptErr, syscall.EWOULDBLOCK):

		return nil
	default:
		return fmt.Errorf("inspect listening state: %w", acceptErr)
	}
}
