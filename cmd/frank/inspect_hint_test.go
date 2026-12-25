package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"frankgo.dev/frank"
	"frankgo.dev/frank/inspection"
	"frankgo.dev/frank/internal/buildidentity"
)

const childAdvice = "  run \"go -C ROOT run ./inspect\" to see its own error\n"

func runInspect(t *testing.T, root string, deps dependencies) string {
	t.Helper()
	var shared string
	for _, name := range []command{commandInspect, commandRoutes} {
		var stdout, stderr bytes.Buffer
		exit := run(t.Context(), []string{string(name), "--project-root", root, "--entrypoint", "./inspect"}, &stdout, &stderr, deps)
		if exit != 1 || stdout.Len() != 0 {
			t.Fatalf("%s: exit=%d stdout=%q stderr=%q", name, exit, stdout.String(), stderr.String())
		}
		text := strings.NewReplacer("help "+string(name), "help COMMAND", "-C "+quoted(root)+" ", "-C ROOT ").Replace(stderr.String())
		if name == commandRoutes && text != shared {
			t.Fatalf("routes stderr = %q, inspect stderr = %q", text, shared)
		}
		shared = text
	}
	return shared
}

func childFailure(stderr string) dependencies {
	return testDependencies(func(_ context.Context, name string, _ []string, _ string) (processResult, error) {
		if name == "go" {
			return processResult{}, nil
		}
		return processResult{exit: 1, stderr: []byte(stderr)}, errors.New("exit status 1")
	})
}

func TestChildFailureLocatesFrankDiagnostics(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	handler := func(*frank.Ctx) error { return nil }
	for range 2 {
		if err := app.Get("/hunter2", handler, frank.Name("hunter2")); err != nil {
			t.Fatal(err)
		}
	}
	buildErr := app.Build()
	var build *frank.BuildError
	if !errors.As(buildErr, &build) || len(build.Diagnostics) != 2 {
		t.Fatalf("build error = %v", buildErr)
	}

	location := fmt.Sprintf("inspect_hint_test.go:%d", build.Diagnostics[0].Source.Line)
	want := "frank: child_failed: inspection adapter failed\n" +
		"  --> " + location + ": duplicate_name, first used at " + location + "\n" +
		"  --> " + location + ": duplicate_route, first used at " + location + "\n" + childAdvice
	if got := runInspect(t, t.TempDir(), childFailure("build app: "+buildErr.Error()+"\n")); got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
}

func TestChildFailureWithholdsOtherStderr(t *testing.T) {
	const good, shown = "routes.go:12: nil_handler: handler is nil", "  --> routes.go:12: nil_handler\n"
	const duplicate, located = `routes.go:12: duplicate_name: route name "home" is already used`, "  --> routes.go:12: duplicate_name"
	longest := strings.Repeat("a", compilerHintLimit-len("  --> .go:1: nil_handler\n")) + ".go:1: nil_handler"
	for _, tc := range []struct{ name, stderr, want string }{
		{"empty", "", ""},
		{"database URL in the message", "main.go:3: invalid_state: dial postgres://admin:hunter2@db/app\n", "  --> main.go:3: invalid_state\n"},
		{"database URL on its own line", "dial postgres://admin:hunter2@db/app\n" + good + "\nTOKEN=hunter2\n", shown},
		{"unknown code", "routes.go:12: connect_failed: hunter2\n", ""},
		{"text before the location", "hunter2 " + good + "\n", ""},
		{"path", "/srv/hunter2/" + good + "\n", ""},
		{"no line", "routes.go: nil_handler: hunter2\n", ""},
		{"no message", "routes.go:12: nil_handler\n", ""},
		{"control character", good + "\x1b[2Jhunter2\n", shown},
		{"carriage return", good + "\rhunter2\n", shown},
		{"invalid UTF-8", good + "\xffhunter2\n", shown},
		{"first location", duplicate + " at app.go:6\n", located + ", first used at app.go:6\n"},
		{"first location in a route", `routes.go:12: duplicate_route: route "GET /" is already declared at app.go:6` + "\n", "  --> routes.go:12: duplicate_route, first used at app.go:6\n"},
		{"no first location", duplicate + "\n", located + "\n"},
		{"secret as the first location", duplicate + " at hunter2\n", located + "\n"},
		{"secret after the first location", duplicate + " at app.go:6 hunter2\n", located + "\n"},
		{"path as the first location", duplicate + " at /srv/hunter2/app.go:6\n", located + "\n"},
		{"secret in the first location's line", duplicate + " at app.go:hunter2\n", located + "\n"},
		{"first location of another code", good + " is already used at app.go:6\n", shown},
		{"longest line", longest + ": hunter2\n", "  --> " + longest + "\n"},
		{"too long", "a" + longest + ": hunter2\n", ""},
		{"at most five", strings.Repeat(good+"\n", 6), strings.Repeat(shown, 5)},
		{"no final newline", good, shown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runInspect(t, t.TempDir(), childFailure(tc.stderr))
			if want := "frank: child_failed: inspection adapter failed\n" + tc.want + childAdvice; got != want {
				t.Fatalf("stderr = %q, want %q", got, want)
			}
		})
	}
}

func TestBuildFailureNamesMissingEntrypoint(t *testing.T) {
	const failed = "frank: build_failed: inspection adapter build failed\n"
	const missing = "  there is no Go package at \"./inspect\" in the project root\n  run \"frank help COMMAND\" to see the program to put there\n  if yours is somewhere else, add --entrypoint and its path from that root, such as ./cmd/inspect\n"
	const advice = "  run \"go -C ROOT build ./inspect\" to see the full build error\n"
	for _, tc := range []struct {
		name  string
		files []string
		want  string
	}{
		{"no folder", nil, missing},
		{"file, not folder", []string{"inspect"}, missing},
		{"no Go files", []string{"inspect/readme.md"}, missing},
		{"only tests and ignored files", []string{"inspect/main_test.go", "inspect/_main.go", "inspect/.main.go"}, missing},
		{"Go files", []string{"inspect/main.go"}, advice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, name := range tc.files {
				path := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			deps := testDependencies(func(context.Context, string, []string, string) (processResult, error) {
				return processResult{exit: 1, stderr: []byte("TOKEN=hunter2")}, errors.New("exit status 1")
			})
			if got := runInspect(t, root, deps); got != failed+tc.want {
				t.Fatalf("stderr = %q, want %q", got, failed+tc.want)
			}
		})
	}
}

func TestProgramsThatAreNotEntrypointsAreExplained(t *testing.T) {
	const identity = "frank: version_unavailable: Frank CLI and project module identities could not be verified\n"
	const hint = "  an entrypoint is a program that builds the app and writes inspection.Encode's output, and nothing else, to stdout\n  run \"frank help COMMAND\" to see one\n"
	for _, tc := range []struct{ name, source, want string }{
		{"program without Frank", "package main\n\nfunc main() {}\n", identity + hint},
		{"library", "package inspect\n", identity + hint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for name, content := range map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n", "inspect/main.go": tc.source} {
				path := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			deps := testDependencies(executeProcess)
			deps.readArtifactIdentity = buildidentity.ReadFile
			if got := runInspect(t, root, deps); got != tc.want {
				t.Fatalf("stderr = %q, want %q", got, tc.want)
			}
		})
	}
	const escaping = `{"schema":"frank.inspect/v1","framework":"` + string(inspection.FrameworkVersion) + `","routes":[{"method":"GET","pattern":"/","name":"","source":{"file":"../web.go","line":1},"order":0}],"diagnostics":[]}`
	for output, code := range map[string]cliCode{"listening on :8080\n": codeMalformedEnvelope, "{}\n": codeUnsupportedSchema, escaping: codeMalformedEnvelope} {
		t.Run(string(code), func(t *testing.T) {
			deps := testDependencies(func(context.Context, string, []string, string) (processResult, error) {
				return processResult{stdout: []byte(output)}, nil
			})
			want := "frank: " + string(code) + ": inspection adapter returned an invalid envelope\n" + hint
			if got := runInspect(t, t.TempDir(), deps); got != want {
				t.Fatalf("stderr = %q, want %q", got, want)
			}
		})
	}
}

func TestProgramsUsingFrankAreRecognized(t *testing.T) {
	artifact := filepath.Join(t.TempDir(), "frank")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	result, err := executeProcess(ctx, "go", []string{"build", "-o", artifact, "."}, ".")
	if err != nil {
		t.Fatalf("build: %v: %s", err, result.stderr)
	}
	if lacksFrank(ctx, artifact) {
		t.Fatal("a program using Frank is said to lack it")
	}
}

func TestAProgramThatCannotBeReadMayUseFrank(t *testing.T) {
	artifact := filepath.Join(t.TempDir(), "server")
	if err := os.WriteFile(artifact, []byte("\x00asm"), 0o700); err != nil {
		t.Fatal(err)
	}
	if lacksFrank(t.Context(), artifact) {
		t.Error("an unreadable program is said to lack Frank")
	}
}
