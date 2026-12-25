//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	processLimit = 60 * time.Second
	streamLimit  = 4 << 20
)

const standInGo = "FRANK_STAND_IN_GO"

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "go" {
		standIn(strings.Fields(os.Getenv(standInGo)))
	}
	if len(os.Args) > 2 && os.Args[1] == "stand-in" {
		standIn(os.Args[2:])
	}
	os.Exit(m.Run())
}

func standIn(args []string) {
	mode, args := args[0], args[1:]
	padded := func(size int) string {
		return songbookDocument + strings.Repeat(" ", size-len(songbookDocument))
	}
	switch mode {
	case "frank":
		os.Args = append([]string{"frank"}, args...)
		main()
	case "build":
		if _, err := os.Stat("app.go"); err != nil {
			os.Exit(3)
		}
	case "broken-build":
		standInWrite(os.Stdout, privateText)
		standInWrite(os.Stderr, "# example.com/songbook\n./app.go:4:9: undefined: "+privateText+"\n")
		os.Exit(1)
	case "document":
		document, err := os.ReadFile("document.json")
		if err != nil {
			os.Exit(3)
		}
		standInWrite(os.Stdout, string(document))
	case "full":
		standInWrite(os.Stderr, strings.Repeat("e", streamLimit))
		standInWrite(os.Stdout, padded(streamLimit))
	case "stdout-over":
		standInWrite(os.Stdout, padded(streamLimit+1))
		standInHold(args[0])
	case "stderr-over":
		standInWrite(os.Stdout, songbookDocument)
		standInWrite(os.Stderr, strings.Repeat("e", streamLimit+1))
		standInHold(args[0])
	case "hold":
		standInHold(args[0])
	case "leave-child":
		child := standInCommand("hold", args[0])
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		standInWrite(os.Stdout, songbookDocument)
	default:
		os.Exit(4)
	}
	os.Exit(0)
}

func standInWrite(file *os.File, text string) {
	if _, err := file.WriteString(text); err != nil {
		os.Exit(5)
	}
}

func standInHold(address string) {
	connection, err := net.Dial("tcp4", address)
	if err != nil {
		os.Exit(6)
	}
	_, _ = connection.Write([]byte{'.'})
	_, _ = io.Copy(io.Discard, connection)
}

func standInArgs(mode string, args ...string) []string {
	return append([]string{"GORACE=atexit_sleep_ms=0", os.Args[0], "stand-in", mode}, args...)
}

func standInCommand(mode string, args ...string) *exec.Cmd {
	return exec.Command("/usr/bin/env", standInArgs(mode, args...)...)
}

func standInProcesses(build, program string, args ...string) processRunner {
	return func(ctx context.Context, name string, _ []string, dir string) (processResult, error) {
		mode := program
		if name == "go" {
			mode = build
		}
		return executeProcess(ctx, "/usr/bin/env", standInArgs(mode, args...), dir)
	}
}

func newHolder(t *testing.T) *net.TCPListener {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := listener.SetDeadline(time.Now().Add(processLimit)); err != nil {
		t.Fatal(err)
	}
	return listener
}

func waitForHeld(t *testing.T, listener *net.TCPListener) net.Conn {
	t.Helper()
	connection, err := listener.Accept()
	if err != nil {
		t.Fatalf("the held process never started: %v", err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	if err := connection.SetDeadline(time.Now().Add(processLimit)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(connection, make([]byte, 1)); err != nil {
		t.Fatalf("the held process never answered: %v", err)
	}
	return connection
}

func requireStopped(t *testing.T, connection net.Conn) {
	t.Helper()
	_, err := connection.Read(make([]byte, 1))
	var timeout net.Error
	if err == nil || (errors.As(err, &timeout) && timeout.Timeout()) {
		t.Fatalf("the process is still running: %v", err)
	}
}

func inspectWithin(t *testing.T, limit time.Duration, runner processRunner, root string) outcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	var stdout, stderr bytes.Buffer
	exit := run(ctx, []string{"inspect", "--project-root", root, "--entrypoint", "./web"}, &stdout, &stderr, testDependencies(runner))
	return outcome{exit: exit, stdout: stdout.String(), stderr: stderr.String()}
}

func TestInspectionProcessesRunInTheProject(t *testing.T) {
	t.Parallel()
	root := songbookProject(t)
	writeProjectFile(t, root, "document.json", songbookDocument)
	if got := inspectWithin(t, processLimit, standInProcesses("build", "document"), root); got != (outcome{stdout: songbookDocument}) {
		t.Fatalf("outcome=%+v", got)
	}
}

func TestInspectionOutputLimits(t *testing.T) {
	t.Parallel()
	root := songbookProject(t)
	t.Run("both streams at the limit", func(t *testing.T) {
		if got := inspectWithin(t, processLimit, standInProcesses("build", "full"), root); got != (outcome{stdout: songbookDocument}) {
			t.Fatalf("exit=%d stderr=%q stdout=%d bytes", got.exit, got.stderr, len(got.stdout))
		}
	})
	for mode, code := range map[string]string{"stdout-over": "stdout_overflow", "stderr-over": "stderr_overflow"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			held := newHolder(t)
			processes := standInProcesses("build", mode, held.Addr().String())
			got := inspectWithin(t, processLimit, func(ctx context.Context, name string, args []string, dir string) (processResult, error) {
				result, err := processes(ctx, name, args, dir)
				if ctx.Err() != nil {
					t.Error("the process kept running after it passed the limit")
				}
				return result, err
			}, root)
			requireFailure(t, got, 1, code)
		})
	}
}

func TestLeftoverChildDoesNotHoldTheCommand(t *testing.T) {
	t.Parallel()
	root := songbookProject(t)
	held := newHolder(t)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		inspectWithin(t, 2*processLimit, standInProcesses("build", "leave-child", held.Addr().String()), root)
	}()
	child := waitForHeld(t, held)
	select {
	case <-finished:
	case <-time.After(processLimit / 2):
		t.Error("the command waited for a process that its program left behind")
	}
	if err := child.Close(); err != nil {
		t.Error(err)
	}
	<-finished
}

type frankProcess struct {
	command        *exec.Cmd
	stdout, stderr bytes.Buffer
	temp           string
	exited         chan struct{}
}

func startFrank(t *testing.T, playGo string, args ...string) *frankProcess {
	t.Helper()
	bin, home := t.TempDir(), resolvedTempDir(t)
	symlink(t, os.Args[0], filepath.Join(bin, "go"))
	for _, cache := range []string{"Library/Caches", ".cache"} {
		if err := os.MkdirAll(filepath.Join(home, cache), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	process := &frankProcess{command: standInCommand("frank", args...), temp: home, exited: make(chan struct{})}
	process.command.Env = append(os.Environ(), standInGo+"="+playGo, "PATH="+bin, "HOME="+home, "TMPDIR="+home, "XDG_CACHE_HOME="+filepath.Join(home, ".cache"))
	process.command.Stdout, process.command.Stderr = &process.stdout, &process.stderr
	process.command.WaitDelay = time.Second
	if err := process.command.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(process.exited)
		_ = process.command.Wait()
	}()
	t.Cleanup(func() {
		_ = process.command.Process.Kill()
		<-process.exited
		if t.Failed() {
			t.Logf("frank ended with %v\nstdout: %s\nstderr: %s", process.command.ProcessState, process.stdout.String(), process.stderr.String())
		}
	})
	return process
}

func (p *frankProcess) wait(t *testing.T) outcome {
	t.Helper()
	select {
	case <-p.exited:
	case <-time.After(processLimit):
		t.Fatalf("frank didn't stop within %v", processLimit)
	}
	for _, pattern := range []string{"frank-*", "Library/Caches/frank-*", ".cache/frank-*"} {
		if left, err := filepath.Glob(filepath.Join(p.temp, pattern)); err != nil || len(left) != 0 {
			t.Errorf("left behind %q: %v", left, err)
		}
	}
	return outcome{exit: p.command.ProcessState.ExitCode(), stdout: p.stdout.String(), stderr: p.stderr.String()}
}

func TestBuildOutputStaysPrivate(t *testing.T) {
	t.Parallel()
	root := songbookProject(t)
	got := startFrank(t, "broken-build", "inspect", "--project-root", root, "--entrypoint", "./web").wait(t)
	requireFailure(t, got, 1, "build_failed")
	if !strings.Contains(got.stderr, "\n  --> app.go:4:9: undefined identifier\n") || strings.Contains(got.stderr, privateText) {
		t.Fatalf("stderr=%q", got.stderr)
	}
}

func TestTerminationStopsTheCommandAndItsBuild(t *testing.T) {
	t.Parallel()
	root := songbookProject(t)
	writeProjectFile(t, root, "frank.toml", fmt.Sprintf("[dev]\nserver_package = \"./web\"\nserver_origin = \"http://127.0.0.1:%s\"\n", freePort(t)))
	for name, args := range map[string][]string{
		"inspect": {"inspect", "--project-root", root, "--entrypoint", "./web"},
		"dev":     {"dev", "--project-root", root},
	} {
		t.Run(name, func(t *testing.T) {
			held := newHolder(t)
			process := startFrank(t, "hold "+held.Addr().String(), args...)
			go func() {
				<-process.exited
				_ = held.Close()
			}()
			build := waitForHeld(t, held)
			if err := process.command.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			got := process.wait(t)
			if got.exit < 1 || got.stdout != "" || !diagnosticLine.MatchString(got.stderr) {
				t.Fatalf("exit=%d stdout=%q stderr=%q", got.exit, got.stdout, got.stderr)
			}
			requireStopped(t, build)
		})
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return strconv.Itoa(port)
}
