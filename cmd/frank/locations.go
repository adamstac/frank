package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
)

func projectRootError(root string, err error) *cliError {
	problem := "cannot be opened" + osReason(err)
	switch {
	case err == nil || errors.Is(err, syscall.ENOTDIR):
		problem = "is not a directory"
	case errors.Is(err, fs.ErrNotExist):
		problem = "does not exist"
	}
	return &cliError{code: codeInvalidProjectRoot, message: fmt.Sprintf("project root %q %s; pass the project's directory, or go there and pass .", root, problem), exit: exitFailure}
}

func osReason(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return ": " + errno.Error()
	}
	return ""
}

func entrypointMessage(root, entry string) string {
	clean := path.Clean(entry)
	switch {
	case filepath.IsAbs(entry) || path.IsAbs(entry):
		return fmt.Sprintf("entrypoint %q must be a package path relative to the project root, such as ./cmd/inspect", entry)
	case strings.Contains(entry, "\\"):
		return fmt.Sprintf("entrypoint %q must use forward slashes, such as ./cmd/inspect", entry)
	case strings.ContainsAny(entry, " \t\r\n"):
		return fmt.Sprintf("entrypoint %q must be one package path without spaces, such as ./cmd/inspect", entry)
	case strings.Contains(entry, "@"):
		return fmt.Sprintf("entrypoint %q must be a package in the project, without a version, such as ./cmd/inspect", entry)
	case clean == ".." || strings.HasPrefix(clean, "../"):
		return fmt.Sprintf("entrypoint %q is outside the project root; use a package under it, such as ./cmd/inspect", entry)
	case strings.HasSuffix(entry, ".go"):
		if folder, ok := existingEntrypoint(root, path.Dir(entry)); ok {
			return fmt.Sprintf("entrypoint %q is a file; use the folder of its package, %q", entry, folder)
		}
		return fmt.Sprintf("entrypoint %q is a file; use a package folder relative to the project root, such as ./cmd/inspect", entry)
	case clean == ".":
		return fmt.Sprintf("entrypoint %q is the project root; put the entrypoint in its own package, such as ./cmd/inspect", entry)
	case strings.HasPrefix(clean, "-"):
		return fmt.Sprintf("entrypoint %q must not start with a hyphen; use a package path such as ./cmd/inspect", entry)
	}
	folder, ok := existingEntrypoint(root, entry)
	switch {
	case !ok:
		return fmt.Sprintf("entrypoint %q must be a clean path that starts with ./ and names an existing folder under the project root, such as ./cmd/inspect", entry)
	case !strings.HasPrefix(entry, "./"):
		return fmt.Sprintf("entrypoint %q must start with ./; use %q", entry, folder)
	default:
		return fmt.Sprintf("entrypoint %q must be a clean path; use %q", entry, folder)
	}
}

func existingEntrypoint(root, entry string) (string, bool) {
	folder := "./" + path.Clean(entry)
	if !validEntrypoint(folder) {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(folder)))
	if err != nil {
		return "", false
	}
	relative, err := filepath.Rel(root, resolved)
	if err != nil || !filepath.IsLocal(relative) {
		return "", false
	}
	info, err := os.Stat(resolved)
	return folder, err == nil && info.IsDir()
}

func writeError(err error) *cliError {
	return &cliError{code: codeWriteFailed, message: "cannot write command output" + osReason(err) + "; check where the output goes", exit: exitFailure}
}
