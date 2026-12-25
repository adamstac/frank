//go:build darwin || linux

package devcoord

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func init() { debug.SetGCPercent(-1) }

func assertAddressesReusable(t *testing.T, ports ...int) {
	t.Helper()
	for _, port := range ports {
		deadline := time.Now().Add(5 * time.Second)
		listener, err := netListen(port)
		for errors.Is(err, syscall.EADDRINUSE) && time.Now().Before(deadline) {
			if holdsPort(port) {
				t.Fatalf("address 127.0.0.1:%d still held by this process: %v", port, err)
			}
			time.Sleep(10 * time.Millisecond)
			listener, err = netListen(port)
		}
		if err != nil {
			t.Fatalf("address 127.0.0.1:%d not reusable: %v", port, err)
		}
		if err := listener.Close(); err != nil {
			t.Fatalf("close reuse listener for port %d: %v", port, err)
		}
	}
}

func holdsPort(port int) bool {
	for fd := 3; fd < 4096; fd++ {
		address, err := syscall.Getsockname(fd)
		if inet, ok := address.(*syscall.SockaddrInet4); err == nil && ok && inet.Port == port {
			return true
		}
	}
	return false
}

func distinctPorts(t *testing.T) (int, int) {
	t.Helper()
	first := freePort(t)
	for range 100 {
		second := freePort(t)
		if second != first {
			return first, second
		}
	}
	t.Fatal("could not select distinct server and Vite ports")
	return 0, 0
}

func startRun(t *testing.T, ctx context.Context, cancel context.CancelFunc, o Options) chan *Error {
	t.Helper()
	done, ended := make(chan *Error, 1), make(chan struct{})
	go func() { defer close(ended); done <- Run(ctx, o) }()
	t.Cleanup(func() { cancel(); <-ended })
	return done
}

func startRunAfterBuild(t *testing.T, ctx context.Context, cancel context.CancelFunc, o Options) chan *Error {
	t.Helper()
	started := make(chan struct{})
	o.afterChildrenStarted = func() { close(started) }
	done := startRun(t, ctx, cancel, o)
	for deadline := time.Now().Add(readyLimit); ; time.Sleep(10 * time.Millisecond) {
		select {
		case <-started:
			return done
		default:
		}
		if len(done) > 0 {
			t.Fatalf("the session ended before its children started: %#v", <-done)
		}
		if time.Now().After(deadline) {
			t.Fatal("the children never started")
		}
	}
}

func waitRunResult(t *testing.T, done <-chan *Error, label string) *Error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatalf("%s cleanup exceeded bound", label)
		return nil
	}
}

const readyLimit = buildLimit + startupLimit + 5*time.Second

func waitReady(stderr *os.File, done chan *Error, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		output, err := os.ReadFile(stderr.Name())
		if err != nil {
			return err
		}
		if bytes.Contains(output, []byte("frank: ready:")) {
			return nil
		}
		if len(done) > 0 {
			outcome := <-done
			done <- outcome
			if outcome == nil {
				return errors.New("the session ended before it was ready")
			}
			return fmt.Errorf("the session ended before it was ready: %w: %w", outcome, outcome.Cause)
		}
		if time.Now().After(deadline) {
			return errors.New("readiness announcement exceeded bound")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRunOccupiedAddressFailsBeforeBuildAndReleasesCustody(t *testing.T) {
	t.Parallel()
	root := helperProject(t, `package main
func main() {}
`)
	for _, occupiedService := range []string{"server", "vite"} {
		t.Run(occupiedService, func(t *testing.T) {
			t.Parallel()
			serverPort, vitePort := distinctPorts(t)
			occupiedPort := serverPort
			if occupiedService == "vite" {
				occupiedPort = vitePort
			}
			occupied, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(occupiedPort)))
			if err != nil {
				t.Fatal(err)
			}
			o, _ := lifecycleOptions(t, root, serverPort, vitePort)
			var temp string
			o.tempCreated = func(path string) { temp = path }
			runErr := Run(context.Background(), o)
			if runErr == nil || runErr.Code != codeAddressInUse {
				t.Fatalf("error=%#v", runErr)
			}
			if temp != "" {
				t.Fatalf("build temporary directory created before occupied-address failure: %s", temp)
			}
			if err := occupied.Close(); err != nil {
				t.Fatal(err)
			}
			assertAddressesReusable(t, serverPort, vitePort)
		})
	}
}

func TestRunBeginsServerReadinessObservationBeforeViteStartCompletes(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	probeFile := filepath.Join(t.TempDir(), "server-probed")
	root := helperProject(t, `package main
import("net/http";"os";"strconv";"time")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); token:=os.Getenv("FRANK_DEV_READY_TOKEN"); http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){os.WriteFile(os.Getenv("FRANK_SERVER_PROBED"),nil,0600);w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil); time.Sleep(time.Hour) }
`, "FRANK_SERVER_PID="+pidFile, "FRANK_SERVER_PROBED="+probeFile)
	serverPort, vitePort := distinctPorts(t)
	o, _ := lifecycleOptions(t, root, serverPort, vitePort)
	o.viteCommand = func(int, string) (string, []string) { return filepath.Join(t.TempDir(), "missing-vite"), nil }
	var temp string
	o.tempCreated = func(path string) { temp = path }
	var callbackErr error
	o.beforeViteStart = func(<-chan event) {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(probeFile); err == nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		callbackErr = errors.New("server readiness was not observed while Vite start was pending")
	}
	runErr := Run(context.Background(), o)
	if callbackErr != nil {
		t.Fatal(callbackErr)
	}
	if runErr == nil || runErr.Code != codeStartFailed {
		t.Fatalf("error=%#v", runErr)
	}
	waitProcessReaped(t, waitFilePID(t, pidFile))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, serverPort, vitePort)
}

func TestRunSuccessfulListenerOwnershipOrder(t *testing.T) {
	t.Parallel()
	serverPID := filepath.Join(t.TempDir(), "server.pid")
	vitePID := filepath.Join(t.TempDir(), "vite.pid")
	tokenTrigger := filepath.Join(t.TempDir(), "token.trigger")
	tokenObserved := filepath.Join(t.TempDir(), "token.observed")
	root := helperProject(t, `package main
import("net/http";"os";"strconv";"time")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); token:=os.Getenv("FRANK_DEV_READY_TOKEN"); http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){for { if _,err:=os.Stat(os.Getenv("FRANK_TOKEN_TRIGGER")); err==nil { break }; time.Sleep(10*time.Millisecond) };os.WriteFile(os.Getenv("FRANK_TOKEN_OBSERVED"),nil,0600);w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil) }
`, "FRANK_SERVER_PID="+serverPID, "FRANK_TOKEN_TRIGGER="+tokenTrigger, "FRANK_TOKEN_OBSERVED="+tokenObserved)
	ctx, cancel := context.WithCancel(context.Background())
	serverPort, vitePort := distinctPorts(t)
	o, _ := lifecycleOptions(t, root, serverPort, vitePort, "FRANK_VITE_PID="+vitePID)
	var temp string
	o.tempCreated = func(path string) { temp = path }
	var eventMu sync.Mutex
	ordered := []string{}
	record := func(event string) {
		eventMu.Lock()
		ordered = append(ordered, event)
		eventMu.Unlock()
	}
	o.afterServerStart = func() { record("server started") }
	o.closeTransfer = func(file *os.File) error {
		record("transfer closed")
		return file.Close()
	}
	o.afterChildrenStarted = func() {
		record("Vite started")
		if err := os.WriteFile(tokenTrigger, nil, 0o600); err != nil {
			record("token trigger failed")
		}
	}
	o.closeAuthoritative = func(listener *net.TCPListener) error {
		if _, err := os.Stat(tokenObserved); err != nil {
			record("authoritative close before exact token")
		} else {
			record("exact token observed")
		}
		record("authoritative closed")
		return listener.Close()
	}
	done := startRun(t, ctx, cancel, o)
	if err := waitReady(o.Stderr, done, readyLimit); err != nil {
		cancel()
		_ = waitRunResult(t, done, "ownership order failed readiness")
		t.Fatal(err)
	}
	record("readiness announced")
	cancel()
	if runErr := waitRunResult(t, done, "ownership order"); runErr != nil {
		t.Fatalf("error=%#v", runErr)
	}
	want := []string{"server started", "transfer closed", "Vite started", "exact token observed", "authoritative closed", "readiness announced"}
	eventMu.Lock()
	got := append([]string(nil), ordered...)
	eventMu.Unlock()
	if !slices.Equal(got, want) {
		t.Fatalf("ownership order=%v want %v", got, want)
	}
	waitProcessReaped(t, waitFilePID(t, serverPID))
	waitProcessReaped(t, waitFilePID(t, vitePID))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, serverPort, vitePort)
}

func TestRunViteStartFailurePrecedence(t *testing.T) {
	t.Parallel()
	const source = `package main
import("os";"strconv";"time")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); if os.Getenv("FRANK_EXIT_SERVER") == "1" { os.Exit(31) }; time.Sleep(time.Hour) }
`
	for _, tc := range []struct {
		name    string
		code    Code
		prepare func(context.CancelFunc, <-chan event) error
	}{
		{name: "server exit", code: "server_exited", prepare: func(_ context.CancelFunc, events <-chan event) error {
			deadline := time.Now().Add(5 * time.Second)
			for len(events) == 0 {
				if time.Now().After(deadline) {
					return errors.New("server exit event was not published")
				}
				runtime.Gosched()
			}
			return nil
		}},
		{name: "cancellation", code: "start_failed", prepare: func(cancel context.CancelFunc, _ <-chan event) error { cancel(); return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			serverPort, vitePort := distinctPorts(t)
			pidFile := filepath.Join(t.TempDir(), "server.pid")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			env := []string{"FRANK_SERVER_PID=" + pidFile}
			if tc.name == "server exit" {
				env = append(env, "FRANK_EXIT_SERVER=1")
			}
			root := helperProject(t, source, env...)
			o, _ := lifecycleOptions(t, root, serverPort, vitePort)
			var temp string
			o.tempCreated = func(path string) { temp = path }
			o.viteCommand = func(int, string) (string, []string) { return filepath.Join(t.TempDir(), "missing-vite"), nil }
			var callbackErr error
			o.beforeViteStart = func(events <-chan event) {
				if _, callbackErr = waitFilePIDBounded(pidFile, 5*time.Second); callbackErr != nil {
					cancel()
					return
				}
				callbackErr = tc.prepare(cancel, events)
				if callbackErr != nil {
					cancel()
				}
			}
			err := Run(ctx, o)
			if callbackErr != nil {
				t.Fatal(callbackErr)
			}
			if err == nil || err.Code != tc.code {
				t.Fatalf("error=%#v", err)
			}
			if tc.name == "server exit" && err.Exit != 31 {
				t.Fatalf("server exit=%d", err.Exit)
			}
			if tc.name == "cancellation" && (err.Message != "development startup was cancelled" || !errors.Is(err, context.Canceled)) {
				t.Fatalf("cancellation primary=%#v", err)
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("internal Vite start error was not preserved: %v", err.Cause)
			}
			waitProcessReaped(t, waitFilePID(t, pidFile))
			assertTempRemoved(t, temp)
			assertAddressesReusable(t, serverPort, vitePort)
		})
	}
}

func TestRunServerStartFailureCleansCustody(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	root := helperProject(t, `package main
import("os";"strconv")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600) }
`, "FRANK_SERVER_PID="+pidFile)
	port := freePort(t)
	o := fixtureOptions(root, port)
	o.Stdout, o.Stderr = outputFiles(t)
	var temp string
	o.tempCreated = func(path string) { temp = path }
	var transferCloses atomic.Int32
	o.closeTransfer = func(file *os.File) error { transferCloses.Add(1); return file.Close() }
	o.beforeServerStart = func(binary string, _ *net.TCPListener) {
		if err := os.Remove(binary); err != nil {
			t.Errorf("remove built server: %v", err)
		}
	}
	err := Run(context.Background(), o)
	if err == nil || err.Code != "start_failed" || transferCloses.Load() != 1 {
		t.Fatalf("error=%#v transfer closes=%d", err, transferCloses.Load())
	}
	if _, statErr := os.Stat(pidFile); !os.IsNotExist(statErr) {
		t.Fatalf("server child unexpectedly started: %v", statErr)
	}
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, port)
}

func TestRunPrematureAuthoritativeCloseFailsClosed(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	root := helperProject(t, `package main
import("net/http";"os";"strconv")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); token:=os.Getenv("FRANK_DEV_READY_TOKEN"); http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil) }
`, "FRANK_SERVER_PID="+pidFile)
	port := freePort(t)
	o := fixtureOptions(root, port)
	o.Stdout, o.Stderr = outputFiles(t)
	var temp string
	o.tempCreated = func(path string) { temp = path }
	o.beforeServerStart = func(_ string, listener *net.TCPListener) {
		if err := listener.Close(); err != nil {
			t.Errorf("premature close: %v", err)
		}
	}
	o.startupTimeout = 10 * time.Second
	err := Run(context.Background(), o)
	if err == nil || err.Code != "cleanup_failed" {
		t.Fatalf("error=%#v", err)
	}
	output, readErr := os.ReadFile(o.Stderr.Name())
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(output, []byte("frank: ready:")) {
		t.Fatalf("premature close announced readiness: %q", output)
	}
	waitProcessReaped(t, waitFilePID(t, pidFile))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, port)
}

func TestRunTransferClosesBeforeChildrenStarted(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	root := helperProject(t, `package main
import("os";"strconv";"time")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); time.Sleep(time.Hour) }
`, "FRANK_SERVER_PID="+pidFile)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	port := freePort(t)
	o := fixtureOptions(root, port)
	o.Stdout, o.Stderr = outputFiles(t)
	var temp string
	o.tempCreated = func(path string) { temp = path }
	var closes atomic.Int32
	o.closeTransfer = func(file *os.File) error { closes.Add(1); return file.Close() }
	var callbackErr error
	o.afterChildrenStarted = func() {
		_, callbackErr = waitFilePIDBounded(pidFile, 5*time.Second)
		if callbackErr != nil {
			cancel()
			return
		}
		if got := closes.Load(); got != 1 {
			callbackErr = fmt.Errorf("transfer closes before children callback=%d", got)
		}
		cancel()
	}
	err := Run(ctx, o)
	if callbackErr != nil {
		t.Fatal(callbackErr)
	}
	if err == nil || err.Code != "start_failed" || closes.Load() != 1 {
		t.Fatalf("error=%#v transfer closes=%d", err, closes.Load())
	}
	waitProcessReaped(t, waitFilePID(t, pidFile))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, port)
}

func TestRunCustodyBackedReadinessResponses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, handler string
		wantSuccess   bool
	}{
		{name: "stale token", handler: `w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte("stale"))`},
		{name: "oversized token", handler: `w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(strings.Repeat("x",len(token)+1)))`},
		{name: "hung response", handler: `select{}`},
		{name: "delayed eventual readiness", handler: `for { if _,err:=os.Stat(os.Getenv("FRANK_READINESS_TRIGGER")); err==nil { break }; time.Sleep(10*time.Millisecond) };w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))`, wantSuccess: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pidFile := filepath.Join(t.TempDir(), "server.pid")
			trigger := filepath.Join(t.TempDir(), "readiness.trigger")
			root := helperProject(t, `package main
import("net/http";"os";"strconv";"strings";"time")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); token:=os.Getenv("FRANK_DEV_READY_TOKEN"); _=token; _=strings.Builder{}; _=time.Second; http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){`+tc.handler+`}); http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil) }
`, "FRANK_SERVER_PID="+pidFile, "FRANK_READINESS_TRIGGER="+trigger)
			port := freePort(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			o := fixtureOptions(root, port)
			o.Stdout, o.Stderr = outputFiles(t)
			if !tc.wantSuccess {

				o.startupTimeout = 2 * time.Second
				o.afterServerStart = func() { _, _ = waitFilePIDBounded(pidFile, 30*time.Second) }
			}
			var temp string
			o.tempCreated = func(path string) { temp = path }
			var err *Error
			if tc.wantSuccess {
				done := startRunAfterBuild(t, ctx, cancel, o)
				_ = waitFilePID(t, pidFile)
				if writeErr := os.WriteFile(trigger, nil, 0o600); writeErr != nil {
					cancel()
					_ = waitRunResult(t, done, tc.name+" failed trigger")
					t.Fatal(writeErr)
				}
				if readyErr := waitReady(o.Stderr, done, readyLimit); readyErr != nil {
					cancel()
					_ = waitRunResult(t, done, tc.name+" failed readiness")
					t.Fatal(readyErr)
				}
				cancel()
				err = waitRunResult(t, done, tc.name)
				if err != nil {
					t.Fatalf("successful readiness cleanup: %#v", err)
				}
			} else {
				err = Run(ctx, o)
				if err == nil || err.Code != "startup_timeout" {
					t.Fatalf("error=%#v", err)
				}
			}
			waitProcessReaped(t, waitFilePID(t, pidFile))
			assertTempRemoved(t, temp)
			assertAddressesReusable(t, port)
		})
	}
}
