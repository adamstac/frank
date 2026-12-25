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
//	go tool frank routes
//
// frank dev runs on macOS and Linux only.
//
// # The inspection entrypoint
//
// The inspect and routes commands build and run a small program that you
// write. It builds your app, writes its route graph to standard output and
// exits. It starts no server and prints nothing else. Here, web.NewApp is your
// own constructor, the one your server uses: it declares the routes, calls
// Build and returns the App. Save this as cmd/inspect/main.go and change the
// web import:
//
//	package main
//
//	import (
//		"context"
//		"log"
//		"os"
//
//		"example.com/shop/web"
//		"frankgo.dev/frank/inspection"
//	)
//
//	func main() {
//		app, err := web.NewApp()
//		if err != nil {
//			log.Fatal(err)
//		}
//		ctx := context.Background()
//		graph, err := inspection.FromApp(ctx, app, ".")
//		if err != nil {
//			log.Fatal(err)
//		}
//		if err := inspection.Encode(ctx, os.Stdout, graph); err != nil {
//			log.Fatal(err)
//		}
//	}
//
// # When something fails
//
// The inspect and routes commands report failures on standard error as
// "frank: <code>: <message>". Their exit status is 1 for a problem in the
// project, and 2 for a problem in the command line. If the entrypoint fails,
// run it yourself in the project's root directory to read its error:
//
//	go run ./cmd/inspect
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

const (
	outputLimit    = 4 << 20
	commandTimeout = 30 * time.Second
)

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
	interrupted                    bool
	stdoutOverflow, stderrOverflow bool
}
type processRunner func(context.Context, string, []string, string) (processResult, error)

type dependencies struct {
	process              processRunner
	development          func(context.Context, devcoord.Options) *devcoord.Error
	runningIdentity      func() (buildidentity.Identity, buildidentity.Source, error)
	readArtifactIdentity func(context.Context, string) (buildidentity.Identity, error)
	removeAll            func(string) error
	startedAs            string
}

func productionDependencies() dependencies {
	return dependencies{
		process:              executeProcess,
		development:          devcoord.Run,
		runningIdentity:      buildidentity.Running,
		readArtifactIdentity: buildidentity.ReadFile,
		removeAll:            os.RemoveAll,
		startedAs:            os.Args[0],
	}
}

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
		return report(stderr, usageError("no command given; "+commandList, ""))
	}
	if args[0] == "version" {
		return runVersion(args[1:], stdout, stderr, deps.runningIdentity)
	}
	if args[0] == string(commandDev) {
		return runDev(parent, args[1:], stdout, stderr, deps.development)
	}
	if args[0] != string(commandInspect) && args[0] != string(commandRoutes) {
		return report(stderr, usageError(fmt.Sprintf("unknown command %q; %s", args[0], commandList), ""))
	}
	ctx, cancel := context.WithTimeout(parent, commandTimeout)
	defer cancel()
	command := command(args[0])
	flags := flag.NewFlagSet(string(command), flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	rootFlag := flags.String("project-root", "", "explicit project root")
	entrypoint := flags.String("entrypoint", "", "inspection package")
	format := flags.String("format", string(map[bool]outputFormat{true: formatJSON, false: formatHuman}[command == commandInspect]), "json or human")
	parseErr := flags.Parse(args[1:])
	given := givenFlags(flags)
	if parseErr != nil || flags.NArg() != 0 || flagAsValue(given, args[1:]) {
		return report(stderr, argumentError(command, args[1:]))
	}
	if err := emptyValue(given, *rootFlag, *entrypoint); err != nil {
		return report(stderr, err)
	}
	if *format != string(formatJSON) && !(command == commandRoutes && *format == string(formatHuman)) {
		return report(stderr, formatError(command, *format))
	}
	project := projectDirectory{path: *rootFlag, shown: *rootFlag}
	if !given["project-root"] {
		found, err := defaultRoot(command, deps.startedAs)
		if err != nil {
			return report(stderr, err)
		}
		project = found
	}
	if !given["entrypoint"] {
		*entrypoint = defaultEntrypoint
	}
	outputFormat := outputFormat(*format)
	root, rootErr := canonicalDirectory(ctx, project)
	if rootErr != nil {
		return report(stderr, rootErr)
	}
	if err := validateEntrypoint(root, *entrypoint); err != nil {
		return report(stderr, err)
	}
	if !given["project-root"] || !given["entrypoint"] {
		if err := missingEntrypoint(given, root, project.shown, *entrypoint, workingStart(deps.startedAs)+" help "+string(command)); err != nil {
			return report(stderr, err)
		}
	}
	if !given["entrypoint"] {
		if err := linkedEntrypoint(root, project.shown); err != nil {
			return report(stderr, err)
		}
	}
	envelope, loadErr := loadGraph(ctx, deps, root, *entrypoint)
	if loadErr != nil {
		if !given["project-root"] || !given["entrypoint"] {
			loadErr.buildHint += choiceHint(project.shown, *entrypoint)
		}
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
		if ended := contextFailure(ctx, presentationErr); ended != nil {
			return report(stderr, ended)
		}
		return report(stderr, &cliError{code: codeMalformedEnvelope, message: "cannot present validated graph", exit: exitFailure})
	}
	if _, writeErr := stdout.Write(output); writeErr != nil {
		return report(stderr, writeError(writeErr))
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
		message := "dev takes only --project-root and one folder, as two separate arguments"
		if len(args) == 0 || args[0] == "--project-root=" || args[0] == "--project-root" && (len(args) == 1 || args[1] == "") {
			message = "--project-root is required"
		}
		return report(stderr, &cliError{code: codeUsage, message: message + "\n  example: go tool frank dev --project-root .", exit: exitUsage})
	}

	ending := []os.Signal{syscall.SIGQUIT}
	if !signal.Ignored(syscall.SIGHUP) {
		ending = append(ending, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(ctx, ending...)
	defer stop()

	brokenPipe := make(chan os.Signal, 1)
	signal.Notify(brokenPipe, syscall.SIGPIPE)
	defer signal.Stop(brokenPipe)
	root, rootErr := canonicalProjectRoot(ctx, args[1])
	if rootErr != nil {
		return report(stderr, rootErr)
	}
	config, err := devconfig.Load(root)
	if err != nil {
		message := err.Error()
		if !errors.Is(err, devconfig.ErrNotFound) {
			message = "frank.toml is invalid: " + message
		}
		return report(stderr, &cliError{code: codeInvalidConfig, message: message, cause: fmt.Errorf("load development config: %w", err), exit: exitFailure})
	}
	outputFile, _ := stdout.(*os.File)
	errorFile, _ := stderr.(*os.File)
	if err := runDevelopment(ctx, devcoord.Options{Root: root, Config: config, Stdout: outputFile, Stderr: errorFile}); err != nil {
		return report(stderr, &cliError{code: cliCode(err.Code), message: err.Message, cleanupMessage: err.CleanupMessage, cause: err.Cause, exit: exitClass(err.Exit)})
	}
	return int(exitSuccess)
}

func canonicalProjectRoot(ctx context.Context, root string) (string, *cliError) {
	return canonicalDirectory(ctx, projectDirectory{path: root, shown: root})
}

func canonicalDirectory(ctx context.Context, project projectDirectory) (string, *cliError) {
	if err := ctx.Err(); err != nil {
		return "", contextError(err)
	}
	absolute, err := filepath.Abs(project.path)
	if err != nil {
		return "", projectRootError(project.shown, err)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", projectRootError(project.shown, err)
	}
	if err := ctx.Err(); err != nil {
		return "", contextError(err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", projectRootError(project.shown, err)
	}
	return resolved, nil
}
func validateEntrypoint(root, entry string) *cliError {
	if !validEntrypoint(entry) {
		return &cliError{code: codeInvalidEntrypoint, message: entrypointMessage(root, entry), exit: exitUsage}
	}
	return nil
}

func validEntrypoint(entry string) bool {
	if !strings.HasPrefix(entry, "./") || entry == "./" || filepath.IsAbs(entry) || strings.Contains(entry, "\\") || strings.Contains(entry, "@") || strings.HasSuffix(entry, ".go") || strings.ContainsAny(entry, " \t\r\n") || strings.HasPrefix(entry, "-") {
		return false
	}
	relative := strings.TrimPrefix(entry, "./")
	clean := filepath.ToSlash(filepath.Clean(relative))
	return clean != "." && clean != ".." && !strings.HasPrefix(clean, "../") && !strings.HasPrefix(clean, "-") && entry == "./"+clean
}

func loadGraph(ctx context.Context, deps dependencies, root, entrypoint string) (envelope inspection.Envelope, resultErr *cliError) {
	tempDir, err := os.MkdirTemp("", "frank-inspect-")
	if err != nil {
		return inspection.Envelope{}, &cliError{code: codeBuildFailed, message: "cannot create private build directory" + osReason(err), exit: exitFailure}
	}
	defer func() {
		if err := deps.removeAll(tempDir); err != nil {
			cleanup := &cliError{code: codeCleanupFailed, message: "cannot remove private build directory" + osReason(err), cause: fmt.Errorf("remove temporary adapter directory: %w", err), exit: exitFailure}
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
		if e.code == codeBuildFailed {
			e.buildHint = buildFailureHint(ctx, root, entrypoint, build)
		}
		return inspection.Envelope{}, e
	}
	if identityErr := verifyArtifactIdentity(ctx, binary, deps.runningIdentity, deps.readArtifactIdentity); identityErr != nil {
		if identityErr.code == codeVersionUnavailable {
			identityErr.buildHint = identityHint(ctx, binary)
		}
		return inspection.Envelope{}, identityErr
	}
	child, runErr := deps.process(ctx, binary, nil, root)
	if e := processFailure(child, runErr, codeChildFailed, "inspection adapter failed"); e != nil {
		if e.code == codeChildFailed {
			e.buildHint = childFailureHint(entrypoint, child.stderr)
		}
		return inspection.Envelope{}, e
	}
	envelope, decodeErr := inspection.Decode(ctx, bytes.NewReader(child.stdout))
	if decodeErr != nil {
		if ended := contextFailure(ctx, decodeErr); ended != nil {
			return inspection.Envelope{}, ended
		}
		var protocol *inspection.ProtocolError
		code := codeMalformedEnvelope
		if errors.As(decodeErr, &protocol) && protocol.Code == inspection.CodeUnsupportedSchema {
			code = codeUnsupportedSchema
		} else if errors.As(decodeErr, &protocol) && protocol.Code == inspection.CodeInvalidSource {
			code = codeInvalidSource
		}
		invalid := &cliError{code: code, message: "inspection adapter returned an invalid envelope", exit: exitFailure}
		if code == codeMalformedEnvelope || code == codeUnsupportedSchema {
			invalid.buildHint = entrypointHint
		}
		return inspection.Envelope{}, invalid
	}
	if sourceErr := validateOutputSources(ctx, root, envelope); sourceErr != nil {
		return inspection.Envelope{}, sourceErr
	}
	return envelope, nil
}

func verifyArtifactIdentity(ctx context.Context, path string, runningIdentity func() (buildidentity.Identity, buildidentity.Source, error), readArtifactIdentity func(context.Context, string) (buildidentity.Identity, error)) *cliError {
	cliIdentity, _, cliErr := runningIdentity()
	targetIdentity, targetErr := readArtifactIdentity(ctx, path)
	if ended := contextFailure(ctx, targetErr); ended != nil && cliErr == nil {
		return ended
	}
	identityErr := buildidentity.Verify(cliIdentity, cliErr, targetIdentity, targetErr)
	if errors.Is(identityErr, buildidentity.ErrUnavailable) {
		return &cliError{code: codeVersionUnavailable, message: "Frank CLI and project module identities could not be verified", exit: exitFailure}
	}
	if errors.Is(identityErr, buildidentity.ErrMismatch) {
		return &cliError{code: codeVersionMismatch, message: mismatchMessage(cliIdentity, targetIdentity), exit: exitFailure}
	}
	return nil
}

func validateOutputSources(ctx context.Context, root string, envelope inspection.Envelope) *cliError {
	for _, route := range envelope.Routes {
		if err := ctx.Err(); err != nil {
			return contextError(err)
		}
		candidate := filepath.Join(root, filepath.FromSlash(route.Source.File))
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return routeSourceError(route, "does not exist in the project root")
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			return routeSourceError(route, "is not a regular file")
		}
		relative, err := filepath.Rel(root, resolved)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return routeSourceError(route, "is outside the project root")
		}
	}
	return nil
}

func processFailure(result processResult, err error, fallback cliCode, message string) *cliError {
	if result.stdoutOverflow {
		return overflowError(codeStdoutOverflow, stageOf(fallback), "stdout")
	}
	if result.stderrOverflow {
		return overflowError(codeStderrOverflow, stageOf(fallback), "stderr")
	}
	if result.timedOut {
		return timeoutError(stageOf(fallback), result.interrupted, err)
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
	result := processResult{stdout: outBuf.bytes(), stderr: errBuf.bytes(), stdoutOverflow: outBuf.didOverflow(), stderrOverflow: errBuf.didOverflow(), timedOut: ctx.Err() != nil && waitErr != nil, interrupted: errors.Is(ctx.Err(), context.Canceled)}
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
