package devlistener

import (
	"encoding/base64"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func FuzzValidators(f *testing.F) {
	for _, seed := range []string{
		"127.0.0.1:8080", "127.0.0.1:0", "127.0.0.1:08080", "localhost:80", "[::1]:80", "127.0.0.1:65536",
		strings.Repeat("A", 43), "http://127.0.0.1:5173/_frank/dev/abc-123", "http://127.0.0.1:5173/_frank/dev/a/b", "",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, value string) {
		if validAddress(value) {
			port, err := strconv.Atoi(strings.TrimPrefix(value, "127.0.0.1:"))
			if err != nil || port < 1 || port > 65535 || value != "127.0.0.1:"+strconv.Itoa(port) {
				t.Fatalf("validAddress accepted %q", value)
			}
		}
		if validToken(value) {
			decoded, err := base64.RawURLEncoding.DecodeString(value)
			if err != nil || len(decoded) < 32 {
				t.Fatalf("validToken accepted %q", value)
			}
		}
		if validVite(value) && value != "" {
			u, err := url.Parse(value)
			if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || !validAddress(u.Host) || !strings.HasPrefix(u.Path, "/_frank/dev/") || u.String() != value {
				t.Fatalf("validVite accepted %q", value)
			}
			if !validIdentifier(strings.TrimPrefix(u.Path, "/_frank/dev/")) {
				t.Fatalf("validVite accepted a bad identifier in %q", value)
			}
		}
	})
}
