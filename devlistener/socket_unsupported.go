//go:build !darwin && !linux

package devlistener

import (
	"fmt"
	"net"
)

func inspectSocket(*net.TCPListener) error {
	return fmt.Errorf("listener adoption is unsupported on this platform")
}
