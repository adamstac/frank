// Command frank inspects and develops Frank applications.
//
// Usage:
//
//	frank <command> [flags]
//
// The commands are:
//
//	inspect   print the application's route graph as frank.inspect/v1 JSON
//	routes    print the route graph as a table, or as JSON
//	dev       run the development server, and Vite when configured
//	version   print the CLI's Frank module identity
//
// Run "frank help <command>" for a command's flags and an example.
//
// The CLI and the project must use the same Frank version. To keep them the
// same, add the command to your module as a tool:
//
//	go get -tool frankgo.dev/frank/cmd/frank
//
// Then run the copy that go.mod pins:
//
//	go tool frank routes --project-root . --entrypoint ./cmd/inspect
//
// frank dev runs on macOS and Linux only.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"frankgo.dev/frank/inspection"
	"frankgo.dev/frank/internal/buildidentity"
	"frankgo.dev/frank/internal/devconfig"
	"frankgo.dev/frank/internal/devcoord"
)

const outputLimit = 4 << 20

type cliCode string
type command string
type outputFormat string
type exitClass int

const (
	codeUsage              cliCode      = "usage"
	codeInvalidProjectRoot cliCode      = "invalid_project_root"
	codeInvalidConfig      cliCode      = "invalid_config"
	codeInvalidEntrypoint  cliCode      = "invalid_entrypoint"
	codeBuildFailed        cliCode      = "build_failed"
	codeChildFailed        cliCode      = "child_failed"
	codeChildTimeout       cliCode      = "child_timeout"
	codeStdoutOverflow     cliCode      = "stdout_overflow"
	codeStderrOverflow     cliCode      = "stderr_overflow"
	codeMalformedEnvelope  cliCode      = "malformed_envelope"
	codeUnsupportedSchema  cliCode      = "unsupported_schema"
	codeInvalidSource      cliCode      = "invalid_source"
	codeWriteFailed        cliCode      = "write_failed"
	codeCleanupFailed      cliCode      = "cleanup_failed"
	codeVersionUnavailable cliCode      = "version_unavailable"
	codeVersionMismatch    cliCode      = "version_mismatch"
	commandInspect         command      = "inspect"
	commandRoutes          command      = "routes"
	commandDev             command      = "dev"
	formatJSON             outputFormat = "json"
	formatHuman            outputFormat = "human"
	exitSuccess            exitClass    = 0
	exitFailure            exitClass    = 1
	exitUsage              exitClass    = 2
)

type cliError struct {
	code           cliCode
	message        string
	buildHint      string
	cleanupMessage string
	cause          error
	exit           exitClass
}

func (e *cliError) Error() string { return string(e.code) + ": " + e.message }
func (e *cliError) Unwrap() error { return e.cause }

type processResult struct {
	stdout, stderr                 []byte
	exit                           int
	timedOut                       bool
	stdoutOverflow, stderrOverflow bool
}
type processRunner func(context.Context, string, []string, string) (processResult, error)

type dependencies struct {
	process              processRunner
	development          func(context.Context, devcoord.Options) *devcoord.Error
	runningIdentity      func() (buildidentity.Identity, buildidentity.Source, error)
	readArtifactIdentity func(context.Context, string) (buildidentity.Identity, error)
	removeAll            func(string) error
}

func productionDependencies() dependencies {
	return dependencies{
		process:              executeProcess,
		development:          devcoord.Run,
		runningIdentity:      buildidentity.Running,
		readArtifactIdentity: buildidentity.ReadFile,
		removeAll:            os.RemoveAll,
	}
}

const unknownCommand = "command must be inspect, routes, dev, or version; run frank help"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr, productionDependencies()))
}

func run(parent context.Context, args []string, stdout, stderr io.Writer, deps dependencies) int {
	if text, ok, usage := helpRequest(args); ok {
		if usage != nil {
			return report(stderr, usage)
		}
		return runHelp(text, stdout, stderr)
	}
	if len(args) == 0 {
		return report(stderr, &cliError{code: codeUsage, message: unknownCommand, exit: exitUsage})
	}
	if args[0] == "version" {
		return runVersion(args[1:], stdout, stderr, deps.runningIdentity)
	}
	if args[0] == string(commandDev) {
		return runDev(parent, args[1:], stdout, stderr, deps.development)
	}
	if args[0] != string(commandInspect) && args[0] != string(commandRoutes) {
		return report(stderr, &cliError{code: codeUsage, message: unknownCommand, exit: exitUsage})
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	command := command(args[0])
	flags := flag.NewFlagSet(string(command), flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	rootFlag := flags.String("project-root", "", "explicit project root")
	entrypoint := flags.String("entrypoint", "", "inspection package")
	format := flags.String("format", string(map[bool]outputFormat{true: formatJSON, false: formatHuman}[command == commandInspect]), "json or human")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *rootFlag == "" || *entrypoint == "" {
		return report(stderr, &cliError{code: codeUsage, message: "--project-root and --entrypoint are required and runtime arguments are forbidden", exit: exitUsage})
	}
	if *format != string(formatJSON) && !(command == commandRoutes && *format == string(formatHuman)) {
		return report(stderr, &cliError{code: codeUsage, message: "unsupported format", exit: exitUsage})
	}
	outputFormat := outputFormat(*format)
	root, rootErr := canonicalProjectRoot(ctx, *rootFlag)
	if rootErr != nil {
		return report(stderr, rootErr)
	}
	if err := validateEntrypoint(*entrypoint); err != nil {
		return report(stderr, err)
	}
	envelope, loadErr := loadGraph(ctx, deps, root, *entrypoint)
	if loadErr != nil {
		return report(stderr, loadErr)
	}
	var output []byte
	var presentationErr error
	if outputFormat == formatJSON {
		output, presentationErr = inspection.Canonical(ctx, envelope)
	} else {
		output, presentationErr = humanRoutes(envelope)
	}
	if presentationErr != nil {
		return report(stderr, &cliError{code: codeMalformedEnvelope, message: "cannot present validated graph", exit: exitFailure})
	}
	if _, writeErr := stdout.Write(output); writeErr != nil {
		return report(stderr, &cliError{code: codeWriteFailed, message: "cannot write command output", exit: exitFailure})
	}
	return int(exitSuccess)
}

func runVersion(args []string, stdout, stderr io.Writer, runningIdentity func() (buildidentity.Identity, buildidentity.Source, error)) int {
	if len(args) != 0 {
		_, _ = io.WriteString(stderr, "usage: version accepts no arguments\n")
		return int(exitUsage)
	}
	identity, source, err := runningIdentity()
	if err != nil {
		_, _ = io.WriteString(stderr, "version_unavailable: Frank CLI module identity could not be verified\n")
		return int(exitFailure)
	}
	version, err := buildidentity.DisplayVersion(identity.Version)
	if err != nil {
		_, _ = io.WriteString(stderr, "version_unavailable: Frank CLI module identity could not be verified\n")
		return int(exitFailure)
	}
	if _, err := fmt.Fprintf(stdout, "frank module=frankgo.dev/frank version=%s source=%s\n", version, source); err != nil {
		return int(exitFailure)
	}
	return int(exitSuccess)
}

func runDev(ctx context.Context, args []string, stdout, stderr io.Writer, runDevelopment func(context.Context, devcoord.Options) *devcoord.Error) int {
	if len(args) != 2 || args[0] != "--project-root" || args[1] == "" {
		return report(stderr, &cliError{code: codeUsage, message: "dev requires exactly --project-root <explicit>", exit: exitUsage})
	}
	root, rootErr := canonicalProjectRoot(ctx, args[1])
	if rootErr != nil {
		return report(stderr, rootErr)
	}
	config, err := devconfig.Load(root)
	if err != nil {
		return report(stderr, &cliError{code: codeInvalidConfig, message: "frank.toml is invalid", cause: fmt.Errorf("load development config: %w", err), exit: exitFailure})
	}
	outputFile, _ := stdout.(*os.File)
	errorFile, _ := stderr.(*os.File)
	if err := runDevelopment(ctx, devcoord.Options{Root: root, Config: config, Stdout: outputFile, Stderr: errorFile}); err != nil {
		return report(stderr, &cliError{code: cliCode(err.Code), message: err.Message, cleanupMessage: err.CleanupMessage, cause: err.Cause, exit: exitClass(err.Exit)})
	}
	return int(exitSuccess)
}

func canonicalProjectRoot(ctx context.Context, root string) (string, *cliError) {
	if err := ctx.Err(); err != nil {
		return "", &cliError{code: codeChildTimeout, message: "inspection command timed out", cause: err, exit: exitFailure}
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", &cliError{code: codeInvalidProjectRoot, message: "project root is invalid", exit: exitFailure}
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", &cliError{code: codeInvalidProjectRoot, message: "project root does not exist", exit: exitFailure}
	}
	if err := ctx.Err(); err != nil {
		return "", &cliError{code: codeChildTimeout, message: "inspection command timed out", cause: err, exit: exitFailure}
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", &cliError{code: codeInvalidProjectRoot, message: "project root is not a directory", exit: exitFailure}
	}
	return resolved, nil
}
func validateEntrypoint(entry string) *cliError {
	if !strings.HasPrefix(entry, "./") || entry == "./" || filepath.IsAbs(entry) || strings.Contains(entry, "\\") || strings.Contains(entry, "@") || strings.HasSuffix(entry, ".go") || strings.ContainsAny(entry, " \t\r\n") || strings.HasPrefix(entry, "-") {
		return &cliError{code: codeInvalidEntrypoint, message: "entrypoint must be one clean project-relative ./... package", exit: exitUsage}
	}
	relative := strings.TrimPrefix(entry, "./")
	clean := filepath.ToSlash(filepath.Clean(relative))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "-") || entry != "./"+clean {
		return &cliError{code: codeInvalidEntrypoint, message: "entrypoint must remain under project root", exit: exitUsage}
	}
	return nil
}

func loadGraph(ctx context.Context, deps dependencies, root, entrypoint string) (envelope inspection.Envelope, resultErr *cliError) {
	tempDir, err := os.MkdirTemp("", "frank-inspect-")
	if err != nil {
		return inspection.Envelope{}, &cliError{code: codeBuildFailed, message: "cannot create private build directory", exit: exitFailure}
	}
	defer func() {
		if err := deps.removeAll(tempDir); err != nil {
			cleanup := &cliError{code: codeCleanupFailed, message: "cannot remove private build directory", cause: fmt.Errorf("remove temporary adapter directory: %w", err), exit: exitFailure}
			if resultErr == nil {
				resultErr = cleanup
			} else {
				resultErr.buildHint = ""
				resultErr.cause = errors.Join(resultErr.cause, cleanup.cause)
			}
		}
	}()
	binary := filepath.Join(tempDir, "adapter")
	build, runErr := deps.process(ctx, "go", []string{"build", "-o", binary, entrypoint}, root)
	if e := processFailure(build, runErr, codeBuildFailed, "inspection adapter build failed"); e != nil {
		if e.code == codeBuildFailed && build.exit > 0 {
			e.buildHint = compilerHint(ctx, root, build.stderr)
		}
		return inspection.Envelope{}, e
	}
	if identityErr := verifyArtifactIdentity(ctx, binary, deps.runningIdentity, deps.readArtifactIdentity); identityErr != nil {
		return inspection.Envelope{}, identityErr
	}
	child, runErr := deps.process(ctx, binary, nil, root)
	if e := processFailure(child, runErr, codeChildFailed, "inspection adapter failed"); e != nil {
		return inspection.Envelope{}, e
	}
	envelope, decodeErr := inspection.Decode(ctx, bytes.NewReader(child.stdout))
	if decodeErr != nil {
		var protocol *inspection.ProtocolError
		code := codeMalformedEnvelope
		if errors.As(decodeErr, &protocol) && protocol.Code == inspection.CodeUnsupportedSchema {
			code = codeUnsupportedSchema
		} else if errors.As(decodeErr, &protocol) && protocol.Code == inspection.CodeInvalidSource {
			code = codeInvalidSource
		}
		return inspection.Envelope{}, &cliError{code: code, message: "inspection adapter returned an invalid envelope", exit: exitFailure}
	}
	if sourceErr := validateOutputSources(ctx, root, envelope); sourceErr != nil {
		return inspection.Envelope{}, sourceErr
	}
	return envelope, nil
}

func verifyArtifactIdentity(ctx context.Context, path string, runningIdentity func() (buildidentity.Identity, buildidentity.Source, error), readArtifactIdentity func(context.Context, string) (buildidentity.Identity, error)) *cliError {
	cliIdentity, _, cliErr := runningIdentity()
	targetIdentity, targetErr := readArtifactIdentity(ctx, path)
	identityErr := buildidentity.Verify(cliIdentity, cliErr, targetIdentity, targetErr)
	if errors.Is(identityErr, buildidentity.ErrUnavailable) {
		return &cliError{code: codeVersionUnavailable, message: "Frank CLI and project module identities could not be verified", exit: exitFailure}
	}
	if errors.Is(identityErr, buildidentity.ErrMismatch) {
		return &cliError{code: codeVersionMismatch, message: "Frank CLI and project module identities differ; use the project-pinned go tool frank", exit: exitFailure}
	}
	return nil
}

func validateOutputSources(ctx context.Context, root string, envelope inspection.Envelope) *cliError {
	for _, route := range envelope.Routes {
		if err := ctx.Err(); err != nil {
			return &cliError{code: codeChildTimeout, message: "inspection command timed out", cause: err, exit: exitFailure}
		}
		candidate := filepath.Join(root, filepath.FromSlash(route.Source.File))
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return &cliError{code: codeInvalidSource, message: "route source does not exist", exit: exitFailure}
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			return &cliError{code: codeInvalidSource, message: "route source is not a regular file", exit: exitFailure}
		}
		relative, err := filepath.Rel(root, resolved)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return &cliError{code: codeInvalidSource, message: "route source is outside project root", exit: exitFailure}
		}
	}
	return nil
}

func processFailure(result processResult, err error, fallback cliCode, message string) *cliError {
	if result.stdoutOverflow {
		return &cliError{code: codeStdoutOverflow, message: "child stdout exceeded limit", exit: exitFailure}
	}
	if result.stderrOverflow {
		return &cliError{code: codeStderrOverflow, message: "child stderr exceeded limit", exit: exitFailure}
	}
	if result.timedOut {
		return &cliError{code: codeChildTimeout, message: "inspection command timed out", exit: exitFailure}
	}
	if err != nil || result.exit != 0 {
		if err == nil {
			err = fmt.Errorf("subprocess exited with status %d", result.exit)
		}
		return &cliError{code: fallback, message: message, cause: fmt.Errorf("run inspection subprocess: %w", err), exit: exitFailure}
	}
	return nil
}

func executeProcess(ctx context.Context, name string, args []string, dir string) (processResult, error) {
	processCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	cmd := exec.CommandContext(processCtx, name, args...)
	cmd.Dir = dir
	var outBuf, errBuf limitedBuffer
	outBuf.limit = outputLimit
	errBuf.limit = outputLimit
	outBuf.overflowAction = func() { cancel(errStdoutOverflow) }
	errBuf.overflowAction = func() { cancel(errStderrOverflow) }
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	cmd.WaitDelay = 2 * time.Second
	waitErr := cmd.Run()
	result := processResult{stdout: outBuf.bytes(), stderr: errBuf.bytes(), stdoutOverflow: outBuf.didOverflow(), stderrOverflow: errBuf.didOverflow(), timedOut: ctx.Err() != nil && waitErr != nil}
	if cmd.ProcessState != nil {
		result.exit = cmd.ProcessState.ExitCode()
	}
	return result, waitErr
}

var errStdoutOverflow = errors.New("stdout limit exceeded")
var errStderrOverflow = errors.New("stderr limit exceeded")

type limitedBuffer struct {
	mu             sync.Mutex
	data           []byte
	limit          int
	overflow       bool
	overflowAction func()
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	remaining := b.limit - len(b.data)
	if remaining > 0 {
		take := min(remaining, len(p))
		b.data = append(b.data, p[:take]...)
	}
	if len(p) > remaining {
		if !b.overflow && b.overflowAction != nil {
			b.overflowAction()
		}
		b.overflow = true
	}
	return n, nil
}
func (b *limitedBuffer) bytes() []byte { b.mu.Lock(); defer b.mu.Unlock(); return bytes.Clone(b.data) }
func (b *limitedBuffer) didOverflow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.overflow
}

func humanRoutes(e inspection.Envelope) ([]byte, error) {
	var b bytes.Buffer
	w := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "METHOD\tPATTERN\tNAME\tSOURCE"); err != nil {
		return nil, fmt.Errorf("write routes header: %w", err)
	}
	for _, r := range e.Routes {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s:%d\n", r.Method, r.Pattern, r.Name, r.Source.File, r.Source.Line); err != nil {
			return nil, fmt.Errorf("write route row: %w", err)
		}
	}
	if err := w.Flush(); err != nil {
		return nil, fmt.Errorf("flush routes table: %w", err)
	}
	return b.Bytes(), nil
}
func report(w io.Writer, e *cliError) int {
	if _, err := fmt.Fprintf(w, "frank: %s: %s\n", e.code, e.message); err != nil {
		return int(exitFailure)
	}
	if e.buildHint != "" {
		if _, err := io.WriteString(w, e.buildHint); err != nil {
			return int(exitFailure)
		}
	}
	if e.cleanupMessage != "" {
		if _, err := fmt.Fprintf(w, "frank: cleanup_failed: %s\n", e.cleanupMessage); err != nil {
			return int(exitFailure)
		}
	}
	return int(e.exit)
}
