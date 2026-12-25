package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProjectRootErrorsNameTheValue(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	const next = "; pass the project's directory, or go there and pass .\n"
	for value, problem := range map[string]string{
		"missing":    "does not exist",
		"file":       "is not a directory",
		"file/child": "is not a directory",
	} {
		checkFailure(t, []string{"routes", "--project-root", value, "--entrypoint", "./x"}, offlineDependencies(t), 1,
			`frank: invalid_project_root: project root "`+value+`" `+problem+next)
	}
}

func TestEntrypointErrorsNameTheFault(t *testing.T) {
	root := t.TempDir()
	for _, folder := range []string{"cmd/inspect", "inspect", "b"} {
		if err := os.MkdirAll(filepath.Join(root, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for entry, want := range map[string]string{
		"cmd/inspect":           `must start with ./; use "./cmd/inspect"`,
		"inspect":               `must start with ./; use "./inspect"`,
		"cmd/inspect/main.go":   `is a file; use the folder of its package, "./cmd/inspect"`,
		"./cmd/inspect/main.go": `is a file; use the folder of its package, "./cmd/inspect"`,
		"./main.go":             `is a file; use a package folder relative to the project root, such as ./cmd/inspect`,
		"../x":                  `is outside the project root; use a package under it, such as ./cmd/inspect`,
		"./a/../../x":           `is outside the project root; use a package under it, such as ./cmd/inspect`,
		".":                     `is the project root; put the entrypoint in its own package, such as ./cmd/inspect`,
		"./":                    `is the project root; put the entrypoint in its own package, such as ./cmd/inspect`,
		"./cmd/inspect/":        `must be a clean path; use "./cmd/inspect"`,
		"./a/../b":              `must be a clean path; use "./b"`,
		"/srv/app/cmd/inspect":  `must be a package path relative to the project root, such as ./cmd/inspect`,
		"./cmd/inspect@v1.0.0":  `must be a package in the project, without a version, such as ./cmd/inspect`,
		"./cmd/inspect --flag":  `must be one package path without spaces, such as ./cmd/inspect`,
		"-race":                 `must not start with a hyphen; use a package path such as ./cmd/inspect`,
		"./-race":               `must not start with a hyphen; use a package path such as ./cmd/inspect`,
	} {
		checkFailure(t, []string{"inspect", "--project-root", root, "--entrypoint", entry}, offlineDependencies(t), 2,
			`frank: invalid_entrypoint: entrypoint "`+entry+`" `+want+"\n")
	}
	checkFailure(t, []string{"inspect", "--project-root", root, "--entrypoint", `.\cmd\inspect`}, offlineDependencies(t), 2,
		`frank: invalid_entrypoint: entrypoint ".\\cmd\\inspect" must use forward slashes, such as ./cmd/inspect`+"\n")
}
