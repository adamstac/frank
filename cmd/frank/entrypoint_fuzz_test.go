package main

import (
	"path"
	"strings"
	"testing"
)

func FuzzValidateEntrypoint(f *testing.F) {
	for _, seed := range []string{"./cmd/inspect", "./", "../x", "./a/../b", "./-x", "./a.go", "./a@v1", "/abs", "./a b", `.\a`} {
		f.Add(seed)
	}
	root := f.TempDir()
	f.Fuzz(func(t *testing.T, entry string) {
		if validateEntrypoint(root, entry) != nil {
			return
		}
		relative := strings.TrimPrefix(entry, "./")
		if !strings.HasPrefix(entry, "./") || relative == "" || path.Clean(relative) != relative || relative == ".." || strings.HasPrefix(relative, "../") || strings.HasPrefix(relative, "-") || strings.ContainsAny(entry, "@\\ \t\r\n") || strings.HasSuffix(entry, ".go") {
			t.Fatalf("validateEntrypoint accepted %q", entry)
		}
	})
}
