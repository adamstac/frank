package devlistener

import (
	"strings"
	"testing"
)

func TestExactEnvironmentGrammar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		value string
		valid bool
	}{
		{"canonical", "127.0.0.1:1", true},
		{"maximum", "127.0.0.1:65535", true},
		{"zero", "127.0.0.1:0", false},
		{"leading zero", "127.0.0.1:08080", false},
		{"overflow", "127.0.0.1:65536", false},
		{"trailing material", "127.0.0.1:80/path", false},
		{"noncanonical host", "localhost:80", false},
	} {
		t.Run("address "+tc.name, func(t *testing.T) {
			if got := validAddress(tc.value); got != tc.valid {
				t.Fatalf("validAddress(%q) = %v", tc.value, got)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		value string
		valid bool
	}{
		{"empty", "", true},
		{"exact", "http://127.0.0.1:5173/_frank/dev/Abc_-09", true},
		{"trailing slash", "http://127.0.0.1:5173/_frank/dev/id/", false},
		{"extra segment", "http://127.0.0.1:5173/_frank/dev/id/more", false},
		{"empty identifier", "http://127.0.0.1:5173/_frank/dev/", false},
		{"query", "http://127.0.0.1:5173/_frank/dev/id?q=1", false},
		{"force query", "http://127.0.0.1:5173/_frank/dev/id?", false},
		{"fragment", "http://127.0.0.1:5173/_frank/dev/id#f", false},
		{"userinfo", "http://u@127.0.0.1:5173/_frank/dev/id", false},
		{"encoded path", "http://127.0.0.1:5173/_frank/dev/%69d", false},
		{"leading-zero port", "http://127.0.0.1:05173/_frank/dev/id", false},
		{"overflow port", "http://127.0.0.1:65536/_frank/dev/id", false},
		{"wrong scheme", "https://127.0.0.1:5173/_frank/dev/id", false},
		{"wrong host", "http://localhost:5173/_frank/dev/id", false},
	} {
		t.Run("vite "+tc.name, func(t *testing.T) {
			if got := validVite(tc.value); got != tc.valid {
				t.Fatalf("validVite(%q) = %v", tc.value, got)
			}
		})
	}

	canonical := strings.Repeat("A", 43)
	for _, tc := range []struct {
		name  string
		value string
		valid bool
	}{
		{"256 bits", canonical, true},
		{"too short", strings.Repeat("A", 42), false},
		{"padding", canonical + "=", false},
		{"nonalphabet", canonical[:42] + "+", false},
		{"noncanonical trailing bits", canonical[:42] + "B", false},
	} {
		t.Run("token "+tc.name, func(t *testing.T) {
			if got := validToken(tc.value); got != tc.valid {
				t.Fatalf("validToken(%q) = %v", tc.value, got)
			}
		})
	}
}
