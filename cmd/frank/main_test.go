package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"frankgo.dev/frank/inspection"
	"frankgo.dev/frank/internal/buildidentity"
	"frankgo.dev/frank/internal/devcoord"
)

func TestNilErrorHasTextAndNoCause(t *testing.T) {
	var missing *cliError
	if got, want := missing.Error(), "nil *main.cliError returned as an error; return a plain nil instead"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if err := errors.Unwrap(missing); err != nil {
		t.Errorf("Unwrap() = %v", err)
	}
}

func testDependencies(runner processRunner) dependencies {
	identity := buildidentity.Identity{Path: "frankgo.dev/frank", Version: "v0"}
	return dependencies{
		process:     runner,
		development: devcoord.Run,
		runningIdentity: func() (buildidentity.Identity, buildidentity.Source, error) {
			return identity, buildidentity.SourceModule, nil
		},
		readArtifactIdentity: func(context.Context, string) (buildidentity.Identity, error) { return identity, nil },
		removeAll:            os.RemoveAll,
		startedAs:            "frank",
	}
}

func TestVersionExactOutputAndGrammar(t *testing.T) {
	for _, test := range []struct {
		name   string
		args   []string
		reader func() (buildidentity.Identity, buildidentity.Source, error)
		exit   int
		stdout string
		stderr string
	}{
		{"success", []string{"version"}, func() (buildidentity.Identity, buildidentity.Source, error) {
			return buildidentity.Identity{Version: "(devel)"}, buildidentity.SourceLocalReplace, nil
		}, 0, "frank module=frankgo.dev/frank version=devel source=local-replace\n", ""},
		{"unavailable", []string{"version"}, func() (buildidentity.Identity, buildidentity.Source, error) {
			return buildidentity.Identity{}, "", errors.New("/private/secret")
		}, 1, "", "version_unavailable: Frank CLI module identity could not be verified\n"},
		{"argument", []string{"version", "/private/secret"}, nil, 2, "", "usage: version accepts no arguments\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			deps := testDependencies(executeProcess)
			if test.reader != nil {
				deps.runningIdentity = test.reader
			}
			var stdout, stderr bytes.Buffer
			exit := run(context.Background(), test.args, &stdout, &stderr, deps)
			if exit != test.exit || stdout.String() != test.stdout || stderr.String() != test.stderr {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, stdout.String(), stderr.String())
			}
		})
	}
}

func TestVersionRejectsUnsafeTokensWithoutPartialOutput(t *testing.T) {
	for _, version := range []string{"v1 dirty", "v1\nextra", "v1\x00", "v1\x7f", "v1.é", "v1=bad"} {
		t.Run(strconv.Quote(version), func(t *testing.T) {
			deps := testDependencies(executeProcess)
			deps.runningIdentity = func() (buildidentity.Identity, buildidentity.Source, error) {
				return buildidentity.Identity{Path: "frankgo.dev/frank", Version: version}, buildidentity.SourceModule, nil
			}
			var stdout, stderr bytes.Buffer
			exit := run(context.Background(), []string{"version"}, &stdout, &stderr, deps)
			if exit != 1 || stdout.Len() != 0 || stderr.String() != "version_unavailable: Frank CLI module identity could not be verified\n" {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, stdout.String(), stderr.String())
			}
		})
	}
}

func TestInspectionIdentityCombinedDecision(t *testing.T) {
	valid := buildidentity.Identity{Path: "frankgo.dev/frank", Version: "v1"}
	for _, test := range []struct {
		name      string
		cli       buildidentity.Identity
		cliErr    error
		target    buildidentity.Identity
		targetErr error
		code      cliCode
	}{
		{"cli unavailable", buildidentity.Identity{}, errors.New("cli unavailable"), valid, nil, codeVersionUnavailable},
		{"target unavailable", valid, nil, buildidentity.Identity{}, errors.New("target unavailable"), codeVersionUnavailable},
		{"both unavailable", buildidentity.Identity{}, errors.New("cli unavailable"), buildidentity.Identity{}, errors.New("target unavailable"), codeVersionUnavailable},
		{"equal", valid, nil, valid, nil, ""},
		{"unequal", valid, nil, buildidentity.Identity{Path: "frankgo.dev/frank", Version: "v2"}, nil, codeVersionMismatch},
	} {
		t.Run(test.name, func(t *testing.T) {
			cliReads, targetReads := 0, 0
			runningIdentity := func() (buildidentity.Identity, buildidentity.Source, error) {
				cliReads++
				return test.cli, buildidentity.SourceModule, test.cliErr
			}
			readArtifactIdentity := func(context.Context, string) (buildidentity.Identity, error) {
				targetReads++
				return test.target, test.targetErr
			}
			err := verifyArtifactIdentity(context.Background(), "artifact", dependencies{runningIdentity: runningIdentity, readArtifactIdentity: readArtifactIdentity}, graphRequest{})
			if cliReads != 1 || targetReads != 1 {
				t.Fatalf("cli reads=%d target reads=%d", cliReads, targetReads)
			}
			if test.code == "" {
				if err != nil {
					t.Fatalf("error=%v", err)
				}
			} else if err == nil || err.code != test.code {
				t.Fatalf("error=%#v want code=%q", err, test.code)
			}
		})
	}
}

func TestInspectionIdentityGatePreventsExecutionAndRedactsPaths(t *testing.T) {
	for _, unavailable := range []bool{false, true} {
		t.Run(map[bool]string{false: "mismatch", true: "unavailable"}[unavailable], func(t *testing.T) {
			deps := testDependencies(nil)
			deps.readArtifactIdentity = func(context.Context, string) (buildidentity.Identity, error) {
				if unavailable {
					return buildidentity.Identity{}, errors.New("/private/secret")
				}
				return buildidentity.Identity{Path: "frankgo.dev/frank", Version: "different", ReplacementPresent: true, ReplacementPath: "/private/secret"}, nil
			}
			root := t.TempDir()
			calls := 0
			deps.process = func(context.Context, string, []string, string) (processResult, error) {
				calls++
				return processResult{}, nil
			}
			var stdout, stderr bytes.Buffer
			exit := run(context.Background(), []string{"inspect", "--project-root", root, "--entrypoint", "./inspect"}, &stdout, &stderr, deps)
			want := map[bool]string{false: "version_mismatch", true: "version_unavailable"}[unavailable]
			if exit != 1 || calls != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), want) || strings.Contains(stderr.String(), "/private/secret") {
				t.Fatalf("exit=%d calls=%d stdout=%q stderr=%q", exit, calls, stdout.String(), stderr.String())
			}
		})
	}
}

func TestInspectionIdentityCleanupFailureRetainsSoleOuterCode(t *testing.T) {
	deps := testDependencies(nil)
	deps.readArtifactIdentity = func(context.Context, string) (buildidentity.Identity, error) {
		return buildidentity.Identity{Path: "frankgo.dev/frank", Version: "different", Sum: "h1:a"}, nil
	}
	root := t.TempDir()
	t.Chdir(root)
	const want = "frank: version_mismatch: Frank CLI version v0 and project version different differ\n  run the project's own version instead:\n    go run frankgo.dev/frank/cmd/frank@different inspect --project-root . --entrypoint ./inspect\n"
	var retainedTemps []string
	deps.removeAll = func(path string) error {
		retainedTemps = append(retainedTemps, path)
		return errors.New("private cleanup cause")
	}
	t.Cleanup(func() {
		for _, retainedTemp := range retainedTemps {
			if err := os.RemoveAll(retainedTemp); err != nil {
				t.Errorf("remove retained temp %q: %v", retainedTemp, err)
			}
		}
	})
	deps.process = func(context.Context, string, []string, string) (processResult, error) {
		return processResult{}, nil
	}
	_, err := loadGraph(context.Background(), deps, graphRequest{command: commandInspect, root: root, shownRoot: ".", entrypoint: "./inspect"})
	if err == nil || err.code != codeVersionMismatch || err.exit != exitFailure || err.cleanupMessage != "" || !strings.Contains(err.cause.Error(), "private cleanup cause") {
		t.Fatalf("error=%#v", err)
	}
	var stderr bytes.Buffer
	if exit := report(&stderr, err); exit != 1 || stderr.String() != want {
		t.Fatalf("exit=%d stderr=%q", exit, stderr.String())
	}
	var stdout bytes.Buffer
	stderr.Reset()
	exit := run(context.Background(), []string{"inspect", "--project-root", ".", "--entrypoint", "./inspect"}, &stdout, &stderr, deps)
	if exit != 1 || stdout.Len() != 0 || stderr.String() != want {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, stdout.String(), stderr.String())
	}
}

func validJSON() []byte {
	b, _ := inspection.Canonical(context.Background(), inspection.Envelope{Schema: string(inspection.SchemaV1), Framework: string(inspection.FrameworkVersion), Routes: []inspection.Route{}, Diagnostics: []inspection.Diagnostic{}})
	return b
}

func TestHelperProcess(t *testing.T) {
	if os.Getenv("FRANK_HELPER") == "" {
		return
	}
	mode := os.Getenv("FRANK_HELPER")
	switch mode {
	case "trailing":
		_, _ = os.Stdout.Write([]byte(strings.Repeat("x", 128<<10) + "stdout-tail"))
		_, _ = os.Stderr.Write([]byte(strings.Repeat("y", 128<<10) + "stderr-tail"))
	case "sleep":
		time.Sleep(10 * time.Second)
	case "stdout-overflow":
		_, _ = os.Stdout.Write([]byte(strings.Repeat("o", outputLimit+1)))
	case "stderr-overflow":
		_, _ = os.Stderr.Write([]byte(strings.Repeat("e", outputLimit+1)))
	default:
		_, _ = fmt.Fprintln(os.Stderr, "unknown helper mode")
		os.Exit(2)
	}
	os.Exit(0)
}

func runHelper(t *testing.T, mode string, timeout time.Duration) (processResult, error) {
	t.Helper()
	t.Setenv("FRANK_HELPER", mode)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return executeProcess(ctx, os.Args[0], []string{"-test.run=^TestHelperProcess$", "-test.count=1"}, "")
}

func TestExecuteProcessRealCaptureLimitsAndCancellation(t *testing.T) {
	result, err := runHelper(t, "trailing", 5*time.Second)
	if err != nil || !bytes.HasSuffix(result.stdout, []byte("stdout-tail")) || !bytes.HasSuffix(result.stderr, []byte("stderr-tail")) {
		t.Fatalf("trailing output lost: out=%d err=%d run=%v", len(result.stdout), len(result.stderr), err)
	}
	result, err = runHelper(t, "sleep", 100*time.Millisecond)
	if err == nil || !result.timedOut {
		t.Fatalf("timeout did not kill and reap child: %#v %v", result, err)
	}
	for _, test := range []struct {
		mode        string
		stdout, err bool
	}{{mode: "stdout-overflow", stdout: true}, {mode: "stderr-overflow", err: true}} {
		t.Run(test.mode, func(t *testing.T) {
			got, runErr := runHelper(t, test.mode, 5*time.Second)
			if got.stdoutOverflow != test.stdout || got.stderrOverflow != test.err || got.timedOut {
				t.Fatalf("result=%#v err=%v", got, runErr)
			}
		})
	}
}

func TestRunUsesBuildThenDirectExecution(t *testing.T) {
	root := t.TempDir()
	var calls []string
	runner := func(_ context.Context, name string, args []string, dir string) (processResult, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if name == "go" {
			return processResult{}, nil
		}
		return processResult{stdout: validJSON()}, nil
	}
	var out, stderr bytes.Buffer
	exit := run(context.Background(), []string{"inspect", "--project-root", root, "--entrypoint", "./cmd/inspect", "--format", "json"}, &out, &stderr, testDependencies(runner))
	if exit != 0 || len(calls) != 2 || !strings.HasPrefix(calls[0], "go build -o ") || strings.HasPrefix(calls[1], "go ") {
		t.Fatalf("exit=%d calls=%v stderr=%s", exit, calls, stderr.String())
	}
	if out.String() != string(validJSON()) {
		t.Fatal("output changed")
	}
}

func TestRealProjectPinnedInspectAndRoutesPreserveOutput(t *testing.T) {
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	moduleRoot := filepath.Clean(filepath.Join(workingDirectory, "..", ".."))
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "inspect"), 0o700); err != nil {
		t.Fatal(err)
	}
	goMod := "module fixture\n\ngo 1.25\n\nrequire frankgo.dev/frank v0.0.0\nreplace frankgo.dev/frank => " + filepath.ToSlash(moduleRoot) + "\n"
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(goMod), 0o600); err != nil {
		t.Fatal(err)
	}
	adapter := `package main
import("context";"os";"frankgo.dev/frank/inspection")
func main(){ b,err:=inspection.Canonical(context.Background(),inspection.Envelope{Schema:string(inspection.SchemaV1),Framework:string(inspection.FrameworkVersion),Routes:[]inspection.Route{},Diagnostics:[]inspection.Diagnostic{}}); if err!=nil { os.Exit(20) }; if _,err=os.Stdout.Write(b); err!=nil { os.Exit(21) } }
`
	writeAdapter := func(source string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "inspect", "main.go"), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeAdapter(adapter)
	cli := filepath.Join(t.TempDir(), "frank")
	buildContext, cancelBuild := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancelBuild()
	build := exec.CommandContext(buildContext, "go", "build", "-mod=mod", "-o", cli, "frankgo.dev/frank/cmd/frank")
	build.Dir = root
	build.Env = append(os.Environ(), "GOPROXY=off", "GOWORK=off", "GOTOOLCHAIN=local")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build project-pinned CLI: %v\n%s", err, output)
	}
	cliIdentity, err := buildidentity.ReadFile(context.Background(), cli)
	if err != nil {
		t.Fatal(err)
	}
	deps := productionDependencies()
	deps.runningIdentity = func() (buildidentity.Identity, buildidentity.Source, error) {
		return cliIdentity, buildidentity.SourceLocalReplace, nil
	}
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOWORK", "off")
	empty := inspection.Envelope{Schema: string(inspection.SchemaV1), Framework: string(inspection.FrameworkVersion), Routes: []inspection.Route{}, Diagnostics: []inspection.Diagnostic{}}
	modes := []struct {
		command string
		format  string
		want    []byte
	}{
		{"inspect", "json", validJSON()},
		{"routes", "human", mustHumanRoutes(t, empty)},
		{"routes", "json", validJSON()},
	}
	check := func(phase string, wantExit int, wantErr string) {
		t.Helper()
		for _, test := range modes {
			t.Run(phase+"/"+test.command+"/"+test.format, func(t *testing.T) {
				var stdout, stderr bytes.Buffer
				exit := run(t.Context(), []string{test.command, "--project-root", root, "--entrypoint", "./inspect", "--format", test.format}, &stdout, &stderr, deps)
				want := test.want
				if wantExit != 0 {
					want = nil
				}
				if exit != wantExit || !bytes.Equal(stdout.Bytes(), want) || stderr.String() != wantErr {
					t.Fatalf("exit=%d stdout=%q want=%q stderr=%q want=%q", exit, stdout.Bytes(), want, stderr.String(), wantErr)
				}
			})
		}
	}
	check("baseline", 0, "")
	writeAdapter(adapter + "var _ = missingInspectionSymbol\n")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	result, err := executeProcess(ctx, "go", []string{"build", "-o", filepath.Join(root, "broken"), "./inspect"}, root)
	if err == nil || result.exit != 1 || !bytes.Contains(result.stderr, []byte("inspect/main.go:4:9: undefined: missingInspectionSymbol")) {
		t.Fatalf("expected seeded compiler error, exit=%d err=%v", result.exit, err)
	}
	check("broken", 1, "frank: build_failed: inspection adapter build failed\n  --> inspect/main.go:4:9: undefined identifier\n  run \"go -C "+quoted(root)+" build ./inspect\" to see the full build error\n")
	writeAdapter(adapter)
	check("repaired", 0, "")
}

func mustHumanRoutes(t *testing.T, envelope inspection.Envelope) []byte {
	t.Helper()
	output, err := humanRoutes(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return output
}

func TestStableFailures(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name   string
		result processResult
		err    error
		code   string
	}{{"timeout", processResult{timedOut: true}, nil, "child_timeout"}, {"stdout", processResult{stdoutOverflow: true}, nil, "stdout_overflow"}, {"stderr", processResult{stderrOverflow: true}, nil, "stderr_overflow"}, {"child", processResult{exit: 1, stderr: []byte("detail")}, errors.New("exit"), "build_failed"}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := func(context.Context, string, []string, string) (processResult, error) { return tt.result, tt.err }
			var out, stderr bytes.Buffer
			exit := run(context.Background(), []string{"routes", "--project-root", root, "--entrypoint", "./inspect"}, &out, &stderr, testDependencies(runner))
			if exit != 1 || out.Len() != 0 || !strings.Contains(stderr.String(), tt.code) {
				t.Fatalf("exit=%d out=%q stderr=%q", exit, out.String(), stderr.String())
			}
		})
	}
}

func TestUsageAndMalformedHaveNoOutput(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"routes", "--nope"}, {"routes", "--project-root", root, "--entrypoint", "../bad"}, {"routes", "--project-root", root, "--entrypoint", "./x", "arg"}} {
		var out, stderr bytes.Buffer
		if exit := run(context.Background(), args, &out, &stderr, testDependencies(executeProcess)); exit != 2 || out.Len() != 0 {
			t.Fatalf("args=%v exit=%d", args, exit)
		}
	}
	calls := 0
	runner := func(context.Context, string, []string, string) (processResult, error) {
		calls++
		if calls == 1 {
			return processResult{}, nil
		}
		return processResult{stdout: []byte("not json")}, nil
	}
	var out, stderr bytes.Buffer
	if exit := run(context.Background(), []string{"inspect", "--project-root", root, "--entrypoint", "./x"}, &out, &stderr, testDependencies(runner)); exit != 1 || out.Len() != 0 || !strings.Contains(stderr.String(), "malformed_envelope") {
		t.Fatalf("exit=%d out=%q stderr=%q", exit, out.String(), stderr.String())
	}
}

func TestEntrypointLeadingHyphenAndSourceDirectoryRejectedWithoutExecution(t *testing.T) {
	root := t.TempDir()
	for _, entry := range []string{"./-race", "./-x/y"} {
		calls := 0
		runner := func(context.Context, string, []string, string) (processResult, error) {
			calls++
			return processResult{}, nil
		}
		var out, stderr bytes.Buffer
		if exit := run(context.Background(), []string{"routes", "--project-root", root, "--entrypoint", entry}, &out, &stderr, testDependencies(runner)); exit != 2 || calls != 0 {
			t.Fatalf("entry=%q exit=%d calls=%d", entry, exit, calls)
		}
	}
	envelope := inspection.Envelope{Schema: string(inspection.SchemaV1), Framework: string(inspection.FrameworkVersion), Routes: []inspection.Route{{Method: "GET", Pattern: "/", Source: inspection.Source{File: ".", Line: 1}}}, Diagnostics: []inspection.Diagnostic{}}
	if err := validateOutputSources(context.Background(), root, envelope); err == nil || err.code != "invalid_source" {
		t.Fatalf("directory source accepted: %#v", err)
	}
}

func TestBuildAndChildFailuresAreDistinct(t *testing.T) {
	root := t.TempDir()
	for _, failCall := range []int{1, 2} {
		calls := 0
		runner := func(context.Context, string, []string, string) (processResult, error) {
			calls++
			if calls == failCall {
				return processResult{exit: 1}, errors.New("failed")
			}
			return processResult{stdout: validJSON()}, nil
		}
		var out, stderr bytes.Buffer
		_ = run(context.Background(), []string{"inspect", "--project-root", root, "--entrypoint", "./x"}, &out, &stderr, testDependencies(runner))
		want := map[int]string{1: "build_failed", 2: "child_failed"}[failCall]
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("call %d: %q", failCall, stderr.String())
		}
	}
}

func TestInspectionBuildFailurePrecedesIdentityReads(t *testing.T) {
	deps := testDependencies(func(context.Context, string, []string, string) (processResult, error) {
		return processResult{exit: 1}, errors.New("build failed")
	})
	identityReads := 0
	deps.runningIdentity = func() (buildidentity.Identity, buildidentity.Source, error) {
		identityReads++
		return buildidentity.Identity{}, "", errors.New("must not run")
	}
	deps.readArtifactIdentity = func(context.Context, string) (buildidentity.Identity, error) {
		identityReads++
		return buildidentity.Identity{}, errors.New("must not run")
	}
	var stdout, stderr bytes.Buffer
	exit := run(context.Background(), []string{"inspect", "--project-root", t.TempDir(), "--entrypoint", "./x"}, &stdout, &stderr, deps)
	if exit != 1 || identityReads != 0 || !strings.Contains(stderr.String(), "build_failed") {
		t.Fatalf("exit=%d identity reads=%d stderr=%q", exit, identityReads, stderr.String())
	}
}

func TestDevStrictGrammarAndConfigOnly(t *testing.T) {
	deps := testDependencies(executeProcess)
	deps.development = func(context.Context, devcoord.Options) *devcoord.Error { return nil }
	root := t.TempDir()
	if err := os.MkdirAll(root+"/cmd/server", 0o700); err != nil {
		t.Fatal(err)
	}
	config := "[dev]\nserver_package = \"./cmd/server\"\nserver_origin = \"http://127.0.0.1:8080\"\n"
	if err := os.WriteFile(root+"/frank.toml", []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		args []string
		want int
	}{
		{[]string{"dev", "--project-root", root}, 0},
		{[]string{"dev"}, 2},
		{[]string{"dev", "--project-root"}, 2},
		{[]string{"dev", "--project-root", ""}, 2},
		{[]string{"dev", "--project-root=" + root}, 2},
		{[]string{"dev", "--project-root", root, "arg"}, 2},
		{[]string{"dev", "--unknown", root}, 2},
		{[]string{"dev", "--project-root", root, "--project-root", root}, 2},
	} {
		var stdout, stderr bytes.Buffer
		caseDeps := deps
		caseDeps.process = func(context.Context, string, []string, string) (processResult, error) {
			t.Fatal("dev Phase 1 must not start a process")
			return processResult{}, nil
		}
		exit := run(context.Background(), test.args, &stdout, &stderr, caseDeps)
		if exit != test.want || stdout.Len() != 0 {
			t.Errorf("args=%v exit=%d stderr=%q", test.args, exit, stderr.String())
		}
	}
	if err := os.WriteFile(root+"/frank.toml", []byte("unknown = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if exit := run(context.Background(), []string{"dev", "--project-root", root}, &stdout, &stderr, deps); exit != 1 || stderr.String() != "frank: invalid_config: frank.toml is invalid: line 1: unknown setting unknown; dev.server_package is missing or empty; dev.server_origin is missing or empty\n  run \"frank help dev\" to see a complete one\n" {
		t.Fatalf("exit=%d stderr=%q", exit, stderr.String())
	}
}

func TestDevReportsSecondaryCleanupWithoutReplacingPrimary(t *testing.T) {
	deps := testDependencies(executeProcess)
	deps.development = func(context.Context, devcoord.Options) *devcoord.Error {
		return &devcoord.Error{Code: "server_exited", Message: "server exited", Exit: 23, Cause: errors.New("secret primary and cleanup causes"), CleanupMessage: "development process cleanup failed"}
	}
	root := t.TempDir()
	if err := os.MkdirAll(root+"/cmd/server", 0o700); err != nil {
		t.Fatal(err)
	}
	config := "[dev]\nserver_package = \"./cmd/server\"\nserver_origin = \"http://127.0.0.1:8080\"\n"
	if err := os.WriteFile(root+"/frank.toml", []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	exit := run(context.Background(), []string{"dev", "--project-root", root}, &stdout, &stderr, deps)
	want := "frank: server_exited: server exited\nfrank: cleanup_failed: development process cleanup failed\n"
	if exit != 23 || stdout.Len() != 0 || stderr.String() != want || strings.Contains(stderr.String(), "secret") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, stdout.String(), stderr.String())
	}
}

func TestRunDevRejectsDifferentIdentityBeforeDevelopmentChild(t *testing.T) {
	root, pidFile, port := commandDevFixture(t)
	before := frankDevTemps(t)
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(t.TempDir(), "frank")
	buildContext, cancelBuild := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancelBuild()
	build := exec.CommandContext(buildContext, "go", "build", "-o", cli, ".")
	build.Dir = workingDirectory
	build.Env = append(os.Environ(), "GOWORK=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build module CLI: %v\n%s", err, output)
	}
	runContext, cancelRun := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancelRun()
	command := exec.CommandContext(runContext, cli, "dev", "--project-root", root)
	command.Dir = root
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || !bytes.Contains(stderr.Bytes(), []byte("version_mismatch")) {
		t.Fatalf("err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(pidFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("development child executed: %v", err)
	}
	assertCommandDevCleanup(t, before, port)
}

func TestProjectPinnedCommandRepeatedCancellationCleansRealDevelopmentChild(t *testing.T) {
	root, pidFile, port := commandDevFixture(t)
	cli := filepath.Join(t.TempDir(), "frank")
	buildContext, cancelBuild := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancelBuild()
	build := exec.CommandContext(buildContext, "go", "build", "-mod=mod", "-o", cli, "frankgo.dev/frank/cmd/frank")
	build.Dir = root
	build.Env = append(os.Environ(), "GOPROXY=off", "GOWORK=off", "GOTOOLCHAIN=local")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build project-pinned CLI: %v\n%s", err, output)
	}
	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stdout.Close(); err != nil {
			t.Errorf("close command stdout: %v", err)
		}
		if err := stderr.Close(); err != nil {
			t.Errorf("close command stderr: %v", err)
		}
	})
	command := exec.Command(cli, "dev", "--project-root", root)
	command.Dir = root
	privateHome := t.TempDir()
	privateCache := filepath.Join(privateHome, "Library", "Caches")
	if err := os.MkdirAll(privateCache, 0o700); err != nil {
		t.Fatal(err)
	}
	command.Env = append(append(os.Environ(), "HOME="+privateHome), goCaches(t)...)
	command.Stdout, command.Stderr = stdout, stderr
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	session := &devSession{command: command, pidFile: pidFile, cache: privateCache, port: port}
	session.start(t)

	deadline := time.Now().Add(6 * time.Minute)
	for {
		output, readErr := os.ReadFile(stderr.Name())
		if readErr != nil {
			t.Fatal(readErr)
		}
		if bytes.Contains(output, []byte("frank: ready:")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("command did not become ready: %q", output)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := command.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	for range 19 {
		_ = command.Process.Signal(os.Interrupt)
	}
	if err := session.wait(t); err != nil {
		t.Fatalf("command exit: %v", err)
	}
	session.assertNothingLeft(t)
}

func commandDevFixture(t *testing.T) (root, pidFile string, port int) {
	t.Helper()
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	moduleRoot := filepath.Clean(filepath.Join(workingDirectory, "..", ".."))
	root = t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "server"), 0o700); err != nil {
		t.Fatal(err)
	}
	module := "module fixture\n\ngo 1.25\n\nrequire frankgo.dev/frank v0.0.0\nreplace frankgo.dev/frank => " + filepath.ToSlash(moduleRoot) + "\n"
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(module), 0o600); err != nil {
		t.Fatal(err)
	}
	pidFile = filepath.Join(t.TempDir(), "server.pid")
	t.Setenv("FRANK_COMMAND_SERVER_PID", pidFile)
	server := `package main
import("net/http";"os";"strconv";"frankgo.dev/frank/devlistener")
func main(){ os.WriteFile(os.Getenv("FRANK_COMMAND_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); listener,adopted,err:=devlistener.Adopt(); if err!=nil||!adopted { os.Exit(20) }; token:=os.Getenv("FRANK_DEV_READY_TOKEN"); mux:=http.NewServeMux(); mux.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); http.Serve(listener,mux) }
`
	if err := os.WriteFile(filepath.Join(root, "server", "main.go"), []byte(server), 0o600); err != nil {
		t.Fatal(err)
	}
	const end = "package main\nimport(\"os\";\"time\")\nfunc init(){ time.AfterFunc(5*time.Minute, func(){ os.Exit(87) }) } // ends a server whose test run was stopped\n"
	if err := os.WriteFile(filepath.Join(root, "server", "end.go"), []byte(end), 0o600); err != nil {
		t.Fatal(err)
	}
	port = commandPort(t)
	config := "[dev]\nserver_package = \"./server\"\nserver_origin = \"http://127.0.0.1:" + strconv.Itoa(port) + "\"\n"
	if err := os.WriteFile(filepath.Join(root, "frank.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, pidFile, port
}

func commandPort(t *testing.T) int {
	t.Helper()
	for range 100 {
		port := 10000 + rand.IntN(10000)
		listener, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			continue
		}
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		return port
	}
	t.Fatal("no free loopback port in 10000-19999")
	return 0
}

func assertCommandDevCleanup(t *testing.T, before map[string]bool, port int) {
	t.Helper()
	reused, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("command address not reusable: %v", err)
	}
	if err := reused.Close(); err != nil {
		t.Fatal(err)
	}
	for path := range frankDevTemps(t) {
		if !before[path] {
			binary, readErr := os.ReadFile(filepath.Join(path, "server"))
			if readErr == nil && bytes.Contains(binary, []byte("FRANK_COMMAND_SERVER_PID")) {
				t.Fatalf("command retained its private build directory %s", path)
			}
		}
	}
}

func frankDevTemps(t *testing.T) map[string]bool {
	t.Helper()
	bases := []string{"/tmp", os.TempDir()}
	if cache, err := os.UserCacheDir(); err == nil {
		bases = append(bases, cache)
	}
	paths := map[string]bool{}
	for _, base := range bases {
		matches, err := filepath.Glob(filepath.Join(base, "frank-dev-*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range matches {
			paths[match] = true
		}
	}
	return paths
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestStableCodeTable(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "not-a-dir")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	emptyEnvelope := func(schema string) []byte {
		data, err := inspection.Canonical(context.Background(), inspection.Envelope{Schema: string(inspection.SchemaV1), Framework: string(inspection.FrameworkVersion), Routes: []inspection.Route{}, Diagnostics: []inspection.Diagnostic{}})
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Replace(data, []byte(inspection.SchemaV1), []byte(schema), 1)
	}
	tests := []struct {
		name     string
		args     []string
		child    []byte
		stdout   func() *bytes.Buffer
		failOut  bool
		exit     int
		code     string
		executes bool
	}{
		{name: "missing project root", args: []string{"inspect", "--project-root", filepath.Join(root, "missing"), "--entrypoint", "./x"}, exit: 1, code: "invalid_project_root"},
		{name: "project root is a file", args: []string{"inspect", "--project-root", file, "--entrypoint", "./x"}, exit: 1, code: "invalid_project_root"},
		{name: "escaping entrypoint", args: []string{"inspect", "--project-root", root, "--entrypoint", "../x"}, exit: 2, code: "invalid_entrypoint"},
		{name: "unclean entrypoint", args: []string{"routes", "--project-root", root, "--entrypoint", "./a/../b"}, exit: 2, code: "invalid_entrypoint"},
		{name: "future schema from the adapter", args: []string{"inspect", "--project-root", root, "--entrypoint", "./x"}, child: emptyEnvelope("frank.inspect/v2"), exit: 1, code: "unsupported_schema", executes: true},
		{name: "stdout write failure", args: []string{"inspect", "--project-root", root, "--entrypoint", "./x"}, child: emptyEnvelope(string(inspection.SchemaV1)), failOut: true, exit: 1, code: "write_failed", executes: true},
		{name: "version with an argument", args: []string{"version", "extra"}, exit: 2, code: "usage"},
		{name: "dash-dash version", args: []string{"--version"}, exit: 2, code: "usage"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			runner := func(context.Context, string, []string, string) (processResult, error) {
				calls++
				if calls == 1 {
					return processResult{}, nil
				}
				return processResult{stdout: test.child}, nil
			}
			var out, stderr bytes.Buffer
			var writer io.Writer = &out
			if test.failOut {
				writer = failingWriter{}
			}
			exit := run(context.Background(), test.args, writer, &stderr, testDependencies(runner))
			if exit != test.exit || out.Len() != 0 || !strings.Contains(stderr.String(), test.code) {
				t.Fatalf("exit=%d out=%q stderr=%q, want exit %d and %s", exit, out.String(), stderr.String(), test.exit, test.code)
			}
			if !test.executes && calls != 0 {
				t.Fatalf("%d subprocesses ran before the failure", calls)
			}
		})
	}
}
