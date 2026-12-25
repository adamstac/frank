package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

type errorWriter struct{ err error }

func (w errorWriter) Write([]byte) (int, error) { return 0, w.err }

func TestFileErrorsGiveOnlyTheSystemReason(t *testing.T) {
	const secret = "/private/secret"
	args := []string{"inspect", "--project-root", t.TempDir(), "--entrypoint", "./x"}
	valid := func(_ context.Context, name string, _ []string, _ string) (processResult, error) {
		if name == "go" {
			return processResult{}, nil
		}
		return processResult{stdout: validJSON()}, nil
	}
	full := &fs.PathError{Op: "write", Path: secret, Err: syscall.ENOSPC}
	for _, tc := range []struct {
		name string
		args []string
		err  error
		want string
	}{
		{"output", args, full, "frank: write_failed: cannot write command output: " + syscall.ENOSPC.Error() + "; check where the output goes\n"},
		{"help output", []string{"help"}, full, "frank: write_failed: cannot write command output: " + syscall.ENOSPC.Error() + "; check where the output goes\n"},
		{"version output", []string{"version"}, full, "frank: write_failed: cannot write command output: " + syscall.ENOSPC.Error() + "; check where the output goes\n"},
		{"no system reason", args, errors.New(secret), "frank: write_failed: cannot write command output; check where the output goes\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if exit := run(context.Background(), tc.args, errorWriter{tc.err}, &stderr, testDependencies(valid)); exit != 1 || stderr.String() != tc.want {
				t.Fatalf("exit=%d\ngot  %swant %s", exit, stderr.String(), tc.want)
			}
		})
	}
	t.Run("cleanup", func(t *testing.T) {
		deps := testDependencies(valid)
		remove := deps.removeAll
		deps.removeAll = func(path string) error {
			return errors.Join(remove(path), &fs.PathError{Op: "unlinkat", Path: path, Err: syscall.EBUSY})
		}
		checkFailure(t, args, deps, 1, "frank: cleanup_failed: cannot remove a temporary folder: "+syscall.EBUSY.Error()+"; check TMPDIR\n")
	})
	t.Run("create", func(t *testing.T) {
		t.Chdir(nestedProjects(t))
		missing := filepath.Join(t.TempDir(), "secret")
		for _, variable := range []string{"TMPDIR", "TMP", "TEMP"} {
			t.Setenv(variable, missing)
		}
		_, missingErr := os.Stat(missing)
		want := "frank: build_failed: cannot create a temporary folder" + osReason(missingErr) + "; check TMPDIR\n"
		checkFailure(t, args, offlineDependencies(t), 1, want)
		checkFailure(t, []string{"routes"}, offlineDependencies(t), 1, want)
	})
}
