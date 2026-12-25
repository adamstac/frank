//go:build darwin || linux

package devcoord

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"frankgo.dev/frank/internal/devconfig"
)

const portBlock = 100

var (
	portsMu   sync.Mutex
	portsLeft []int

	portBlocks []net.Listener
)

func freePort(t *testing.T) int {
	t.Helper()
	portsMu.Lock()
	defer portsMu.Unlock()
	for range 2000 {
		if len(portsLeft) == 0 {
			first := 20000 + portBlock*rand.IntN(12000/portBlock)
			block, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", first))
			if err != nil {
				continue
			}
			portBlocks = append(portBlocks, block)
			for p := first + 1; p < first+portBlock; p++ {
				portsLeft = append(portsLeft, p)
			}
		}
		p := portsLeft[0]
		portsLeft = portsLeft[1:]
		connection, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", p), time.Second)
		if err == nil {
			if err := connection.Close(); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			return p
		}
	}
	t.Fatal("no free loopback port in 20000-31999")
	return 0
}

func helperProject(t *testing.T, source string, env ...string) string {
	t.Helper()
	root := t.TempDir()

	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	module := "module fixture\n\ngo 1.25\n\nrequire frankgo.dev/frank v0.0.0\nreplace frankgo.dev/frank => " + filepath.ToSlash(filepath.Join(workingDirectory, "..", "..")) + "\n"
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(module), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "server"), 0o700); err != nil {
		t.Fatal(err)
	}
	source = strings.ReplaceAll(source, `http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil)`, `serveCustody(http.DefaultServeMux)`)
	if err := os.WriteFile(filepath.Join(root, "server", "main.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	custody := `package main
import (
 "net/http"
 "os"
 "time"
 "frankgo.dev/frank/devlistener"
)
func init() {
 if os.Getenv("FRANK_FIRST_LAUNCH") != "" { os.Exit(86) }
 time.AfterFunc(5*time.Minute, func() { os.Exit(87) }) // ends a server whose test run was stopped
}
func serveCustody(handler http.Handler) { listener, adopted, err := devlistener.Adopt(); if err != nil || !adopted { return }; _ = http.Serve(listener, handler) }
`
	if err := os.WriteFile(filepath.Join(root, "server", "custody.go"), []byte(custody), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(env) > 0 {
		var fixture strings.Builder
		fixture.WriteString("package main\nimport \"os\"\nfunc init() {\n")
		for _, entry := range env {
			name, value, _ := strings.Cut(entry, "=")
			fmt.Fprintf(&fixture, "os.Setenv(%q, %q)\n", name, value)
		}
		fixture.WriteString("}\n")
		if err := os.WriteFile(filepath.Join(root, "server", "env.go"), []byte(fixture.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func fixtureOptions(root string, port int) Options {
	return Options{
		Root:                root,
		Config:              devconfig.Config{ServerPackage: "./server", ServerOrigin: "http://127.0.0.1:" + strconv.Itoa(port), ServerPort: port},
		Random:              bytes.NewReader(make([]byte, 48)),
		verifyBuiltIdentity: func(_ context.Context, path string) *Error { return firstLaunch(root, path) },
	}
}

func launchOnce(path string) error {
	command := exec.Command(path)
	command.Env = append(os.Environ(), "FRANK_FIRST_LAUNCH=1")
	err := command.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 86 {
		return fmt.Errorf("the first launch didn't end where it should: %v", err)
	}
	return nil
}

func standIn(t *testing.T, bin, name, script string) {
	t.Helper()
	path := filepath.Join(bin, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n[ -z \"$FRANK_FIRST_LAUNCH\" ] || exit 86\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := launchOnce(path); err != nil {
		t.Fatal(err)
	}
}

func firstLaunch(root, path string) *Error {
	if _, err := os.Stat(filepath.Join(root, "server", "custody.go")); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := launchOnce(path); err != nil {
		return failure("first_launch_failed", err.Error(), err)
	}
	return nil
}

func outputFiles(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	out, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	errout, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := out.Close(); err != nil {
			t.Errorf("close stdout fixture: %v", err)
		}
		if err := errout.Close(); err != nil {
			t.Errorf("close stderr fixture: %v", err)
		}
	})
	return out, errout
}

func TestIdentityGatePrecedesListenerTransferAndServerStart(t *testing.T) {
	t.Parallel()
	for _, code := range []Code{codeVersionUnavailable, codeVersionMismatch} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			root := helperProject(t, "package main\nfunc main() {}\n")
			port := freePort(t)
			vitePort := freePort(t)
			o := fixtureOptions(root, port)
			o.Config.Vite = &devconfig.Vite{Directory: root, Origin: "http://127.0.0.1:" + strconv.Itoa(vitePort), Port: vitePort}
			o.verifyBuiltIdentity = func(context.Context, string) *Error {
				if code == codeVersionUnavailable {
					return failure(code, "Frank CLI and project module identities could not be verified", errors.New("/private/secret"))
				}
				return failure(code, "Frank CLI and project module identities differ", nil)
			}
			o.Stdout, o.Stderr = outputFiles(t)
			var temp string
			o.tempCreated = func(path string) { temp = path }
			o.beforeServerStart = func(string, *net.TCPListener) { t.Fatal("server start reached") }
			o.afterServerStart = func() { t.Fatal("server started") }
			o.beforeViteStart = func(<-chan event) { t.Fatal("Vite start reached") }
			err := Run(context.Background(), o)
			if err == nil || err.Code != code || strings.Contains(err.Message, "/private/secret") {
				t.Fatalf("error=%#v", err)
			}
			assertTempRemoved(t, temp)
			assertAddressesReusable(t, port, vitePort)
		})
	}
}

func TestIdentityFailureRemainsPrimaryWhenListenerCleanupFails(t *testing.T) {
	t.Parallel()
	root := helperProject(t, "package main\nfunc main() {}\n")
	o := fixtureOptions(root, freePort(t))
	o.verifyBuiltIdentity = func(context.Context, string) *Error {
		return failure(codeVersionMismatch, "Frank CLI and project module identities differ", nil)
	}
	o.Stdout, o.Stderr = outputFiles(t)
	o.closeAuthoritative = func(*net.TCPListener) error { return errors.New("private listener cleanup cause") }
	err := Run(context.Background(), o)
	if err == nil || err.Code != codeVersionMismatch || err.CleanupMessage != "development process cleanup failed" || !strings.Contains(err.Cause.Error(), "private listener cleanup cause") {
		t.Fatalf("error=%#v", err)
	}
}

func TestBuildFailurePrecedesIdentityVerification(t *testing.T) {
	t.Parallel()
	root := helperProject(t, "package main\nfunc broken( {\n")
	o := fixtureOptions(root, freePort(t))
	o.Stdout, o.Stderr = outputFiles(t)
	identityReads := 0
	o.verifyBuiltIdentity = func(context.Context, string) *Error {
		identityReads++
		return failure(codeVersionUnavailable, "must not run", nil)
	}
	err := Run(context.Background(), o)
	if err == nil || err.Code != codeBuildFailed || identityReads != 0 {
		t.Fatalf("error=%#v identity reads=%d", err, identityReads)
	}
}

func TestRunAuthoritativeListenerDeniesCompetingBind(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	root := helperProject(t, `package main
import("os";"strconv")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); os.Exit(19) }
`, "FRANK_SERVER_PID="+pidFile)
	p := freePort(t)
	o := fixtureOptions(root, p)
	o.Stdout, o.Stderr = outputFiles(t)
	var temp string
	o.tempCreated = func(path string) { temp = path }
	o.afterPreflight = func() {
		held, bindErr := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(p))
		if bindErr == nil {
			if err := held.Close(); err != nil {
				t.Errorf("close unexpected competing listener: %v", err)
			}
			t.Error("competing bind succeeded while parent retained listener")
		}
	}
	err := Run(context.Background(), o)
	if err == nil || err.Code != "server_exited" || err.Exit != 19 {
		t.Fatalf("error=%#v", err)
	}
	waitProcessReaped(t, waitFilePID(t, pidFile))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, p)
}

func TestRunChildDescriptorTablesContainOnlyIntendedServerFD3(t *testing.T) {
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	serverPort, vitePort := distinctPorts(t)
	serverPID, vitePID := filepath.Join(t.TempDir(), "server.pid"), filepath.Join(t.TempDir(), "vite.pid")
	t.Setenv("FRANK_SERVER_PID", serverPID)
	t.Setenv("FRANK_VITE_PID", vitePID)
	root := helperProject(t, `package main
import("net/http";"os";"strconv";"syscall";"frankgo.dev/frank/devlistener")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); port,_:=strconv.Atoi(os.Getenv("FRANK_EXPECT_NO_LISTENER")); for fd:=4; fd<4096; fd++ { if a,e:=syscall.Getsockname(fd); e==nil { if v,ok:=a.(*syscall.SockaddrInet4); ok && v.Port==port { os.Exit(40) } } }; listener,adopted,err:=devlistener.Adopt(); if err!=nil||!adopted { os.Exit(41) }; token:=os.Getenv("FRANK_DEV_READY_TOKEN"); handler:=http.NewServeMux(); handler.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); http.Serve(listener,handler) }
`)
	wrapperDir := t.TempDir()
	wrapperSource := filepath.Join(wrapperDir, "go-wrapper.go")
	wrapper := filepath.Join(wrapperDir, "go")
	source := `package main
import("os";"strconv";"syscall")
func main(){ port,_:=strconv.Atoi(os.Getenv("FRANK_EXPECT_NO_LISTENER")); entries,err:=os.ReadDir("/dev/fd"); if err!=nil { entries,err=os.ReadDir("/proc/self/fd") }; if err!=nil { os.Exit(43) }; for _,entry:=range entries { fd,e:=strconv.Atoi(entry.Name()); if e!=nil||fd<3 { continue }; if a,e:=syscall.Getsockname(fd); e==nil { if v,ok:=a.(*syscall.SockaddrInet4); ok && v.Port==port { os.Exit(42) } } }; real:=os.Getenv("FRANK_REAL_GO"); syscall.Exec(real,append([]string{real},os.Args[1:]...),os.Environ()) }
`
	if err := os.WriteFile(wrapperSource, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	buildWrapper := exec.Command(realGo, "build", "-o", wrapper, wrapperSource)
	if output, err := buildWrapper.CombinedOutput(); err != nil {
		t.Fatalf("build Go descriptor-table wrapper: %v: %s", err, output)
	}
	t.Setenv("FRANK_REAL_GO", realGo)
	t.Setenv("FRANK_EXPECT_NO_LISTENER", strconv.Itoa(serverPort))
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o, _ := lifecycleOptions(t, root, serverPort, vitePort)
	o.Stdout, o.Stderr = outputFiles(t)
	var temp string
	o.tempCreated = func(path string) { temp = path }
	done := startRun(t, ctx, cancel, o)
	if readyErr := waitReady(o.Stderr, done, readyLimit); readyErr != nil {
		cancel()
		_ = waitRunResult(t, done, "descriptor table failed readiness")
		t.Fatal(readyErr)
	}
	cancel()
	if err := waitRunResult(t, done, "descriptor table"); err != nil {
		t.Fatalf("descriptor-table cleanup: %#v", err)
	}
	waitProcessReaped(t, waitFilePID(t, serverPID))
	waitProcessReaped(t, waitFilePID(t, vitePID))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, serverPort, vitePort)
}

func TestRunRetainsAuthoritativeListenerAfterChildClosesCustody(t *testing.T) {
	t.Parallel()
	closed := filepath.Join(t.TempDir(), "child-closed")
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	root := helperProject(t, `package main
import("os";"strconv";"time";"frankgo.dev/frank/devlistener")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); listener, adopted, err := devlistener.Adopt(); if err != nil || !adopted { os.Exit(20) }; if listener.Close() != nil { os.Exit(21) }; os.WriteFile(os.Getenv("FRANK_CHILD_CLOSED"),[]byte("closed"),0600); time.Sleep(time.Hour) }
`, "FRANK_CHILD_CLOSED="+closed, "FRANK_SERVER_PID="+pidFile)
	p := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := fixtureOptions(root, p)
	o.Stdout, o.Stderr = outputFiles(t)
	var temp string
	o.tempCreated = func(path string) { temp = path }
	var callbackErr error
	o.afterChildrenStarted = func() {
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(closed); err == nil {
				break
			}
			if time.Now().After(deadline) {
				callbackErr = errors.New("child did not close its adopted listener")
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		competing, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(p))
		if err == nil {
			if err := competing.Close(); err != nil {
				callbackErr = fmt.Errorf("close unexpected competing listener: %w", err)
			} else {
				callbackErr = errors.New("competing bind succeeded after child closed while parent retained custody")
			}
		}
		cancel()
	}
	if err := Run(ctx, o); err == nil || err.Code != "start_failed" {
		t.Fatalf("error=%#v", err)
	}
	if callbackErr != nil {
		t.Fatal(callbackErr)
	}
	waitProcessReaped(t, waitFilePID(t, pidFile))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, p)
}

func TestRunTransferCloseFailurePreservesCancellation(t *testing.T) {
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
	closeCalls := 0
	var callbackErr error
	o.closeTransfer = func(file *os.File) error {
		closeCalls++
		_, callbackErr = waitFilePIDBounded(pidFile, 5*time.Second)
		closeErr := file.Close()
		cancel()
		return errors.Join(errors.New("injected transfer close failure"), closeErr)
	}
	err := Run(ctx, o)
	if callbackErr != nil {
		t.Fatal(callbackErr)
	}
	if err == nil || err.Code != "start_failed" || err.Message != "development startup was cancelled" || err.CleanupMessage == "" {
		t.Fatalf("error=%#v", err)
	}
	if closeCalls != 1 {
		t.Fatalf("transfer close calls=%d", closeCalls)
	}
	waitProcessReaped(t, waitFilePID(t, pidFile))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, port)
}

func TestRunAuthoritativeCloseFailurePreservesCancellation(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	root := helperProject(t, `package main
import("net/http";"os";"strconv")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); token:=os.Getenv("FRANK_DEV_READY_TOKEN"); http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil) }
`, "FRANK_SERVER_PID="+pidFile)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	port := freePort(t)
	o := fixtureOptions(root, port)
	o.Stdout, o.Stderr = outputFiles(t)
	var temp string
	o.tempCreated = func(path string) { temp = path }
	closeCalls := 0
	o.closeAuthoritative = func(listener *net.TCPListener) error {
		closeCalls++
		closeErr := listener.Close()
		cancel()
		return errors.Join(errors.New("injected authoritative close failure"), closeErr)
	}
	err := Run(ctx, o)
	if err == nil || err.Code != "start_failed" || err.Message != "development startup was cancelled" || err.CleanupMessage == "" {
		t.Fatalf("error=%#v", err)
	}
	if closeCalls != 1 {
		t.Fatalf("authoritative close calls=%d", closeCalls)
	}
	waitProcessReaped(t, waitFilePID(t, pidFile))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, port)
}

func TestRunRealCommandRawSeparationSteadyCancellationAndAPINoNPM(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	t.Setenv("FRANK_SERVER_PID", pidFile)
	root := helperProject(t, `package main
import("net/http";"os";"strconv")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); os.Stdout.Write([]byte{0xff,'o'}); os.Stderr.Write([]byte{'e',0xfe}); token:=os.Getenv("FRANK_DEV_READY_TOKEN"); http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,r *http.Request){w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil) }
`)
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "npm-observed")
	standIn(t, bin, "npm", "echo called > "+log+"\nexit 99\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, errout := outputFiles(t)
	ctx, cancel := context.WithCancel(context.Background())
	port := freePort(t)
	o := fixtureOptions(root, port)
	o.Stdout, o.Stderr = out, errout
	var temp string
	o.tempCreated = func(path string) { temp = path }
	done := startRun(t, ctx, cancel, o)
	if readyErr := waitReady(errout, done, readyLimit); readyErr != nil {
		cancel()
		_ = waitRunResult(t, done, "raw stream failed readiness")
		t.Fatal(readyErr)
	}
	cancel()
	if err := waitRunResult(t, done, "steady API cancellation"); err != nil {
		t.Fatal(err)
	}
	ob, _ := os.ReadFile(out.Name())
	eb, _ := os.ReadFile(errout.Name())
	if !bytes.Equal(ob, []byte{0xff, 'o'}) || !bytes.Contains(eb, []byte{'e', 0xfe}) {
		t.Fatalf("stdout=%v stderr=%v", ob, eb)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("API-only run invoked npm")
	}
	waitProcessReaped(t, waitFilePID(t, pidFile))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, port)
}

func TestRunFinalDeadlineRaceIsTimeout(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	root := helperProject(t, `package main
import("net/http";"os";"strconv")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); token:=os.Getenv("FRANK_DEV_READY_TOKEN"); http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,r *http.Request){w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil) }
`, "FRANK_SERVER_PID="+pidFile)
	port := freePort(t)
	o := fixtureOptions(root, port)
	o.Stdout, o.Stderr = outputFiles(t)
	o.startupTimeout = time.Hour
	base := time.Now()
	var clockCalls atomic.Int32
	o.now = func() time.Time {
		if clockCalls.Add(1) == 1 {
			return base
		}
		return base.Add(2 * time.Hour)
	}
	var temp string
	o.tempCreated = func(path string) { temp = path }
	err := Run(context.Background(), o)
	if err == nil || err.Code != "startup_timeout" {
		t.Fatalf("error=%#v", err)
	}
	waitProcessReaped(t, waitFilePID(t, pidFile))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, port)
}

func TestRunPendingStartupParentCancellationIsNotTimeout(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	root := helperProject(t, `package main
import("os";"strconv";"time")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); time.Sleep(time.Hour) }
`, "FRANK_SERVER_PID="+pidFile)
	ctx, cancel := context.WithCancel(context.Background())
	port := freePort(t)
	o := fixtureOptions(root, port)
	o.Stdout, o.Stderr = outputFiles(t)
	var temp string
	o.tempCreated = func(path string) { temp = path }
	var callbackErr error
	o.afterChildrenStarted = func() {
		_, callbackErr = waitFilePIDBounded(pidFile, 5*time.Second)
		cancel()
	}
	o.startupTimeout = time.Hour
	err := Run(ctx, o)
	if err == nil || err.Code != "start_failed" || err.Message != "development startup was cancelled" || err.Exit != 1 {
		t.Fatalf("error=%#v", err)
	}
	if callbackErr != nil {
		t.Fatal(callbackErr)
	}
	waitProcessReaped(t, waitFilePID(t, pidFile))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, port)
}

func TestRunRetainsTempUntilDirectChildReapConfirmed(t *testing.T) {
	t.Parallel()
	root := helperProject(t, `package main
import "time"
func main(){ time.Sleep(time.Hour) }
`)
	ctx, cancel := context.WithCancel(context.Background())
	o := fixtureOptions(root, freePort(t))
	o.Stdout, o.Stderr = outputFiles(t)
	var temp string
	o.tempCreated = func(path string) { temp = path }
	o.afterChildrenStarted = cancel
	o.blockReapObservation = true
	o.cleanupHardBound = 20 * time.Millisecond
	err := Run(ctx, o)
	if err == nil || err.Code != "start_failed" || err.CleanupMessage == "" {
		t.Fatalf("primary/cleanup error=%#v", err)
	}
	if _, statErr := os.Stat(temp); statErr != nil {
		t.Fatalf("retained temp %q: %v", temp, statErr)
	}
	if removeErr := os.RemoveAll(temp); removeErr != nil {
		t.Fatal(removeErr)
	}

	ctx, cancel = context.WithCancel(context.Background())
	o = fixtureOptions(root, freePort(t))
	o.Stdout, o.Stderr = outputFiles(t)
	o.tempCreated = func(path string) { temp = path }
	o.afterChildrenStarted = cancel
	if err := Run(ctx, o); err == nil || err.Code != "start_failed" || err.CleanupMessage != "" {
		t.Fatalf("normal reap error=%#v", err)
	}
	if _, statErr := os.Stat(temp); !os.IsNotExist(statErr) {
		t.Fatalf("normally reaped temp retained: %v", statErr)
	}
}

func TestRunReadinessDiagnosticWriteFailureIsStable(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	root := helperProject(t, `package main
import("net/http";"os";"strconv")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); token:=os.Getenv("FRANK_DEV_READY_TOKEN"); http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,r *http.Request){w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil) }
`, "FRANK_SERVER_PID="+pidFile)
	readOnly, err := os.Open(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := readOnly.Close(); err != nil {
			t.Errorf("close read-only diagnostic stream: %v", err)
		}
	})
	port := freePort(t)
	o := fixtureOptions(root, port)
	o.Stdout, _ = outputFiles(t)
	o.Stderr = readOnly
	var temp string
	o.tempCreated = func(path string) { temp = path }
	runErr := Run(context.Background(), o)
	if runErr == nil || runErr.Code != "stream_failed" {
		t.Fatalf("error=%#v", runErr)
	}
	waitProcessReaped(t, waitFilePID(t, pidFile))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, port)
}

func TestRunBuildExactlyOnce(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	count := filepath.Join(t.TempDir(), "count")
	leaderPID := filepath.Join(t.TempDir(), "leader.pid")
	script := "echo $$ > '" + leaderPID + "'\necho x >> '" + count + "'\nexit 7\n"
	standIn(t, bin, "go", script)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	port := freePort(t)
	o := fixtureOptions(root, port)
	o.Stdout, o.Stderr = outputFiles(t)
	var temp string
	o.tempCreated = func(path string) { temp = path }
	runErr := Run(context.Background(), o)
	if runErr == nil || runErr.Code != "build_failed" {
		t.Fatalf("error=%#v", runErr)
	}
	b, readErr := os.ReadFile(count)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if strings.Count(string(b), "x") != 1 {
		t.Fatalf("build count=%q", b)
	}
	waitProcessReaped(t, waitFilePID(t, leaderPID))
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, port)
}

func TestRunBuildHardBoundRetainsTempAndNormalReapRemovesIt(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	standIn(t, bin, "go", "exec sleep 300\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	run := func(block bool) (*Error, string) {
		ctx, cancel := context.WithCancel(context.Background())
		o := fixtureOptions(root, freePort(t))
		o.Stdout, o.Stderr = outputFiles(t)
		var temp string
		o.tempCreated = func(path string) {
			temp = path
			cancel()
		}
		o.blockBuildReap = block
		o.buildReapHardBound = 20 * time.Millisecond
		return Run(ctx, o), temp
	}

	err, temp := run(true)
	if err == nil || err.Code != "build_failed" || err.CleanupMessage == "" {
		t.Fatalf("unreaped build error=%#v", err)
	}
	if _, statErr := os.Stat(temp); statErr != nil {
		t.Fatalf("unreaped build temp %q not retained: %v", temp, statErr)
	}
	if removeErr := os.RemoveAll(temp); removeErr != nil {
		t.Fatal(removeErr)
	}

	err, temp = run(false)
	if err == nil || err.Code != "build_failed" || err.CleanupMessage != "" {
		t.Fatalf("reaped build error=%#v", err)
	}
	if _, statErr := os.Stat(temp); !os.IsNotExist(statErr) {
		t.Fatalf("reaped build temp retained: %v", statErr)
	}
}

func TestRunBuildLeaderAndDescendantEscalate(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	leaderPIDFile := filepath.Join(t.TempDir(), "leader.pid")
	descendantPIDFile := filepath.Join(t.TempDir(), "descendant.pid")
	script := "echo $$ > '" + leaderPIDFile + "'\ntrap '' TERM\nsh -c 'trap \"\" TERM; echo $$ > \"" + descendantPIDFile + "\"; exec sleep 30' &\nwait\n"
	standIn(t, bin, "go", script)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(context.Background())
	port := freePort(t)
	o := fixtureOptions(root, port)
	o.Stdout, o.Stderr = outputFiles(t)
	var temp string
	o.tempCreated = func(path string) { temp = path }
	done := startRun(t, ctx, cancel, o)
	leaderPID, leaderErr := waitFilePIDBounded(leaderPIDFile, 5*time.Second)
	descendantPID, descendantErr := waitFilePIDBounded(descendantPIDFile, 5*time.Second)
	if waitErr := errors.Join(leaderErr, descendantErr); waitErr != nil {
		cancel()
		_ = waitRunResult(t, done, "build descendant failed PID observation")
		t.Fatal(waitErr)
	}
	cancel()
	if err := waitRunResult(t, done, "build descendant cancellation"); err == nil || err.Code != "build_failed" {
		t.Fatalf("error=%#v", err)
	}
	waitProcessReaped(t, leaderPID)
	waitProcessTerminated(t, descendantPID)
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, port)
}
