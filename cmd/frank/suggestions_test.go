package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSuggestedEntrypointsExist(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "cmd.go"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "outside")); err != nil {
		t.Fatal(err)
	}
	const relative = "must be a clean path that starts with ./ and names an existing folder under the project root, such as ./cmd/inspect"
	const folder = "is a file; use a package folder relative to the project root, such as ./cmd/inspect"
	for entry, want := range map[string]string{
		"example.com/shop/cmd/inspect": relative,
		"cmd/inspect":                  relative,
		"file":                         relative,
		"outside":                      relative,
		"./a/../b":                     relative,
		"./cmd.go/":                    relative,
		"cmd/inspect/main.go":          folder,
		"main.go":                      folder,
	} {
		checkFailure(t, []string{"routes", "--project-root", root, "--entrypoint", entry}, offlineDependencies(t), 2,
			`frank: invalid_entrypoint: entrypoint "`+entry+`" `+want+"\n")
	}
}
