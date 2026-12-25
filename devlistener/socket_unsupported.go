//go:build !darwin && !linux

package devlistener

import (
	"errors"
	"net"
)

var errUnsupported = errors.New("listener adoption is unsupported on this platform")

func requireSocket(int) error { return errUnsupported }

func closeSocket(int) error { return nil }

func inspectKind(int) error { return errUnsupported }

func inspectListening(*net.TCPListener) error {
	return errUnsupported
}
