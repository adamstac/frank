package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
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
		{"output", args, full, "frank: write_failed: cannot write command output: " + syscall.ENOSPC.Error() + "\n"},
		{"help output", []string{"help"}, full, "frank: write_failed: cannot write command output: " + syscall.ENOSPC.Error() + "\n"},
		{"no system reason", args, errors.New(secret), "frank: write_failed: cannot write command output\n"},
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
		checkFailure(t, args, deps, 1, "frank: cleanup_failed: cannot remove private build directory: "+syscall.EBUSY.Error()+"\n")
	})
	t.Run("create", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "secret")
		for _, variable := range []string{"TMPDIR", "TMP", "TEMP"} {
			t.Setenv(variable, missing)
		}
		var stdout, stderr bytes.Buffer
		exit := run(context.Background(), args, &stdout, &stderr, offlineDependencies(t))
		const prefix = "frank: build_failed: cannot create private build directory: "
		if exit != 1 || !strings.HasPrefix(stderr.String(), prefix) || len(stderr.String()) <= len(prefix)+1 || strings.Contains(stderr.String(), "secret") {
			t.Fatalf("exit=%d stderr=%q", exit, stderr.String())
		}
	})
}
