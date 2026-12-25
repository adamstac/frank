package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"frankgo.dev/frank/internal/buildidentity"
)

func TestCompilerHint(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(dir, name string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const source = "cmd/inspect/main.go"
	write(root, source)
	write(root, "cmd/vendor/main.go")
	write(root, "vendor/main.go")
	write(root, "file.go/child.go")
	outside := t.TempDir()
	write(outside, "main.go")
	if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "vendor/main.go"), filepath.Join(root, "alias.go")); err != nil {
		t.Fatal(err)
	}

	const suffix = ":42:5: undefined: syntheticPrivateValue"
	const hint = "  --> cmd/inspect/main.go:42:5: undefined identifier\n"

	long := strings.Repeat("a", 240) + "/" + strings.Repeat("b", 240) + ".go"
	write(root, long)

	for _, tc := range []struct {
		name, diagnostic, want string
	}{
		{"package header", "# fixture/cmd/inspect\n" + source + suffix + "\n", hint},
		{"relative", "./" + source + suffix, hint},
		{"first only", source + suffix + "\n" + source + ":6:2: syntax error: other", hint},
		{"syntax", source + ":2:11: syntax error: unexpected X", "  --> cmd/inspect/main.go:2:11: syntax error\n"},
		{"unused", source + ":5:4: declared and not used: secret", "  --> cmd/inspect/main.go:5:4: unused declaration\n"},
		{"absolute", filepath.Join(root, source) + suffix, ""},
		{"traversal", "cmd/../" + source + suffix, ""},
		{"empty component", "cmd//inspect/main.go" + suffix, ""},
		{"escape", "linked/main.go" + suffix, ""},
		{"alias", "alias.go" + suffix, ""},
		{"vendor", "vendor/main.go" + suffix, ""},
		{"nested vendor", "cmd/vendor/main.go" + suffix, ""},
		{"missing", "missing.go" + suffix, ""},
		{"directory", "file.go" + suffix, ""},
		{"control in path", "cmd/\x1b[1m" + source + suffix, ""},
		{"control in message", source + suffix + "\rspoof", ""},
		{"unknown class", source + ":2:3: arbitrary message", ""},
		{"no column", source + ":12: undefined: name", ""},
		{"zero line", source + ":0:1: undefined: name", ""},
		{"zero column", source + ":1:0: undefined: name", ""},
		{"negative", source + ":-1:2: undefined: name", ""},
		{"huge coordinate", source + ":99999999999999999:1: undefined: name", ""},
		{"long input", source + suffix + strings.Repeat("x", 513), ""},
		{"long hint", long + ":1:1: undefined: x", ""},
		{"unrelated stderr", "go: build step failed\n" + source + suffix, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := compilerHint(t.Context(), root, []byte(tc.diagnostic)); got != tc.want {
				t.Fatalf("hint = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCompilerHintFailurePrecedence(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"main.go", "inspect/main.go"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	advice := "  run \"go -C " + quoted(root) + " build ./inspect\" to see the full build error\n"
	const diagnostic = "main.go:2:4: undefined: privateSymbol"
	const buildFailure = "frank: build_failed: inspection adapter build failed\n"
	failing := func(result processResult) processRunner {
		result.stderr = []byte(diagnostic)
		return func(context.Context, string, []string, string) (processResult, error) {
			return result, errors.New("synthetic failure")
		}
	}
	check := func(ctx context.Context, t *testing.T, deps dependencies, want string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		exit := run(ctx, []string{"inspect", "--project-root", root, "--entrypoint", "./inspect"}, &stdout, &stderr, deps)
		if exit != 1 || stdout.Len() != 0 || stderr.String() != want {
			t.Fatalf("exit=%d stdout=%q stderr=%q, want %q", exit, stdout.Bytes(), stderr.Bytes(), want)
		}
	}
	for _, tc := range []struct {
		name   string
		result processResult
		want   string
	}{
		{"nonzero exit", processResult{exit: 1}, buildFailure + "  --> main.go:2:4: undefined identifier\n" + advice},
		{"launch failure", processResult{}, buildFailure + advice},
		{"signal", processResult{exit: -1}, buildFailure + advice},
		{"timeout", processResult{exit: 1, timedOut: true}, "frank: child_timeout: the command reached its limit of 30 seconds while building the entrypoint; run go build on it once to fill the build cache, then try again\n"},
		{"stderr overflow", processResult{exit: 1, stderrOverflow: true}, "frank: stderr_overflow: go build wrote more than 4 MiB to stderr; run go build on the entrypoint to read it\n"},
		{"stdout overflow", processResult{exit: 1, stdoutOverflow: true}, "frank: stdout_overflow: go build wrote more than 4 MiB to stdout; run go build on the entrypoint to read it\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check(t.Context(), t, testDependencies(failing(tc.result)), tc.want)
		})
	}
	t.Run("cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		deps := testDependencies(func(context.Context, string, []string, string) (processResult, error) {
			cancel()
			return processResult{exit: 1, stderr: []byte(diagnostic)}, ctx.Err()
		})
		check(ctx, t, deps, buildFailure+advice)
	})
	t.Run("cleanup", func(t *testing.T) {
		deps := testDependencies(failing(processResult{exit: 1}))
		deps.removeAll = func(path string) error {
			return errors.Join(os.RemoveAll(path), errors.New("synthetic cleanup failure"))
		}
		check(t.Context(), t, deps, buildFailure+"  --> main.go:2:4: undefined identifier\n"+advice)
	})
	afterBuild := func(_ context.Context, name string, _ []string, _ string) (processResult, error) {
		if name == "go" {
			return processResult{stderr: []byte(diagnostic)}, nil
		}
		return processResult{exit: 1, stderr: []byte(diagnostic)}, errors.New("synthetic runtime failure")
	}
	t.Run("identity", func(t *testing.T) {
		deps := testDependencies(afterBuild)
		deps.readArtifactIdentity = func(context.Context, string) (buildidentity.Identity, error) {
			return buildidentity.Identity{}, errors.New("synthetic identity failure")
		}
		check(t.Context(), t, deps, "frank: version_unavailable: Frank CLI and project module identities could not be verified\n  the program that Frank built could not be read; if go builds for another system, run \"unset GOOS GOARCH\", or \"go env -u GOOS GOARCH\" if you set them with go env -w; if not, try again\n")
	})
	t.Run("runtime", func(t *testing.T) {
		check(t.Context(), t, testDependencies(afterBuild), "frank: child_failed: inspection adapter failed\n  run \"go -C "+quoted(root)+" run ./inspect\" to see its own error\n")
	})
}
