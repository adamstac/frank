// Package devlistener adopts the listener entrusted to a Frank development child.
package devlistener

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const marker = "FRANK_DEV_LISTENER_FD"

// Adopt validates and adopts Frank's development listener. The boolean is
// false only when listener custody was not selected by the parent environment.
func Adopt() (net.Listener, bool, error) {

	fdText, selected := os.LookupEnv(marker)
	if !selected {
		return nil, false, nil
	}
	addr, addrOK := os.LookupEnv("FRANK_DEV_ADDR")
	vite, viteOK := os.LookupEnv("FRANK_DEV_VITE_URL")
	token, tokenOK := os.LookupEnv("FRANK_DEV_READY_TOKEN")
	if fdText != "3" || !addrOK || !viteOK || !tokenOK || !validAddress(addr) || !validVite(vite) || !validToken(token) {
		return nil, true, fmt.Errorf("validate Frank development listener environment: invalid custody contract")
	}
	raw := os.NewFile(3, "frank-dev-listener")
	if raw == nil {
		return nil, true, fmt.Errorf("adopt Frank development listener FD 3: descriptor is unavailable")
	}
	listener, copyErr := net.FileListener(raw)
	closeErr := raw.Close()
	if copyErr != nil {
		var listenerCloseErr error
		if listener != nil {
			listenerCloseErr = listener.Close()
		}
		return nil, true, fmt.Errorf("copy Frank development listener FD 3: %w", errors.Join(copyErr, closeErr, listenerCloseErr))
	}
	if closeErr != nil {
		return nil, true, rejectListener(listener, "close raw Frank development listener FD 3", closeErr)
	}
	tcp, ok := listener.(*net.TCPListener)
	if !ok {
		return nil, true, rejectListener(listener, "validate Frank development listener FD 3", errors.New("listener is not TCP"))
	}
	if err := inspectSocket(tcp); err != nil {
		return nil, true, rejectListener(tcp, "validate Frank development listener FD 3", err)
	}
	if tcp.Addr().String() != addr {
		return nil, true, rejectListener(tcp, "validate Frank development listener FD 3", errors.New("address mismatch"))
	}
	return tcp, true, nil
}

func rejectListener(listener net.Listener, operation string, cause error) error {
	return fmt.Errorf("%s: %w", operation, errors.Join(cause, listener.Close()))
}

func validAddress(value string) bool {
	host, port, err := net.SplitHostPort(value)
	if err != nil || host != "127.0.0.1" || port == "" || (len(port) > 1 && port[0] == '0') {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535 && value == "127.0.0.1:"+strconv.Itoa(n)
}

func validToken(value string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && len(decoded) >= 32 && base64.RawURLEncoding.EncodeToString(decoded) == value
}

func validVite(value string) bool {
	if value == "" {
		return true
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || u.ForceQuery {
		return false
	}
	port := u.Port()
	if !validAddress("127.0.0.1:" + port) {
		return false
	}
	const prefix = "/_frank/dev/"
	id := strings.TrimPrefix(u.Path, prefix)
	return id != u.Path && id != "" && !strings.Contains(id, "/") && validIdentifier(id) && value == "http://127.0.0.1:"+port+prefix+id
}

func validIdentifier(value string) bool {
	return strings.IndexFunc(value, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_')
	}) < 0
}
