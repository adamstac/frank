//go:build darwin || linux

package devcoord

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"frankgo.dev/frank/internal/devconfig"
)

func TestDevcoordProcessHelper(t *testing.T) {
	if os.Getenv("FRANK_TEST_HELPER") != "1" {
		return
	}
	if os.Getenv("FRANK_EXPECT_NO_LISTENER") != "" {
		if _, present := os.LookupEnv("FRANK_DEV_LISTENER_FD"); present {
			os.Exit(92)
		}
		port, _ := strconv.Atoi(os.Getenv("FRANK_EXPECT_NO_LISTENER"))
		found, err := hasSocketPort(port, -1)
		if err != nil || found {
			os.Exit(93)
		}
	}
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	if len(args) != 4 {
		os.Exit(90)
	}
	port, _ := strconv.Atoi(args[2])
	base := args[3]
	writePID(os.Getenv("FRANK_VITE_PID"), os.Getpid())
	mode := os.Getenv("FRANK_VITE_MODE")
	if mode == "partial-exit" {

		for {
			if _, err := os.Stat(os.Getenv("FRANK_SERVER_PID")); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		os.Exit(23)
	}
	http.HandleFunc(base+"@vite/client", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprintf(w, "const base=%q; createHotContext(base); const transport='vite-hmr'", base)
	})
	ln, err := netListen(port)

	for deadline := time.Now().Add(2 * time.Second); errors.Is(err, syscall.EADDRINUSE) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
		ln, err = netListen(port)
	}
	if err != nil {
		os.Exit(91)
	}
	go http.Serve(ln, nil)
	if trigger := os.Getenv("FRANK_VITE_EXIT_TRIGGER"); trigger != "" {
		for {
			if _, err := os.Stat(trigger); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		code, _ := strconv.Atoi(os.Getenv("FRANK_EXIT_CODE"))
		os.Exit(code)
	}
	select {}
}

func hasSocketPort(port, allowedFD int) (bool, error) {
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		entries, err = os.ReadDir("/proc/self/fd")
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || fd < 3 {
			continue
		}
		if fd == allowedFD {
			continue
		}
		address, err := syscall.Getsockname(fd)
		if err != nil {
			continue
		}
		if inet, ok := address.(*syscall.SockaddrInet4); ok && inet.Port == port {
			return true, nil
		}
	}
	return false, nil
}

func netListen(port int) (net.Listener, error) {
	return net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
}

func writePID(path string, pid int) {
	if path != "" {
		_ = os.WriteFile(path, []byte(strconv.Itoa(pid)), 0o600)
	}
}

func lifecycleOptions(t *testing.T, root string, serverPort, vitePort int, env ...string) (Options, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	o := fixtureOptions(root, serverPort)
	o.Config.Vite = &devconfig.Vite{Directory: root, Origin: "http://127.0.0.1:" + strconv.Itoa(vitePort), Port: vitePort}
	o.Stdout, o.Stderr = outputFiles(t)
	o.startupTimeout = 5 * time.Second
	o.viteCommand = func(port int, base string) (string, []string) {
		args := append([]string{"FRANK_TEST_HELPER=1", "GORACE=atexit_sleep_ms=0"}, env...)
		return "/usr/bin/env", append(args, exe, "-test.run=^TestDevcoordProcessHelper$", "--", "vite", strconv.Itoa(port), base)
	}
	return o, exe
}

func waitFilePID(t *testing.T, path string) int {
	t.Helper()
	pid, err := waitFilePIDBounded(path, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func waitFilePIDBounded(path string, timeout time.Duration) (int, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err == nil && pid > 0 {
				return pid, nil
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return 0, fmt.Errorf("PID file %s was not written within %s", path, timeout)
}

func waitProcessReaped(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if err != nil {
			t.Fatalf("inspect direct child %d: %v", pid, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("direct child %d was not reaped", pid)
}

func waitProcessTerminated(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		terminated := processTerminated(ctx, pid)
		cancel()
		if terminated {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("descendant %d remained executable", pid)
}

func assertTempRemoved(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("temporary build directory retained: %v", err)
	}
}

func TestRunViteExitDuringPartialStartupCleansServer(t *testing.T) {
	t.Parallel()
	serverPID, vitePID := filepath.Join(t.TempDir(), "server.pid"), filepath.Join(t.TempDir(), "vite.pid")
	root := helperProject(t, `package main
import("os";"strconv";"time")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); time.Sleep(time.Hour) }
`, "FRANK_SERVER_PID="+serverPID)
	serverPort, vitePort := distinctPorts(t)
	o, _ := lifecycleOptions(t, root, serverPort, vitePort, "FRANK_SERVER_PID="+serverPID, "FRANK_VITE_PID="+vitePID, "FRANK_VITE_MODE=partial-exit")
	var temp string
	o.tempCreated = func(p string) { temp = p }
	var start time.Time
	o.afterChildrenStarted = func() { start = time.Now() }
	err := Run(context.Background(), o)
	if err == nil || err.Code != "vite_exited" || err.Exit != 23 {
		t.Fatalf("error=%#v", err)
	}
	spid, vpid := waitFilePID(t, serverPID), waitFilePID(t, vitePID)
	waitProcessReaped(t, spid)
	waitProcessReaped(t, vpid)
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, serverPort, vitePort)
	if time.Since(start) > 5*time.Second {
		t.Fatal("Run exceeded lifecycle bound")
	}
}

func TestRunServerExitAfterReadyCleansVite(t *testing.T) {
	t.Parallel()
	for _, code := range []int{0, 17} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			t.Parallel()
			serverPID, vitePID := filepath.Join(t.TempDir(), "server.pid"), filepath.Join(t.TempDir(), "vite.pid")
			trigger := filepath.Join(t.TempDir(), "exit.trigger")
			root := helperProject(t, fmt.Sprintf(`package main
import("fmt";"net/http";"os";"strconv";"time")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); token:=os.Getenv("FRANK_DEV_READY_TOKEN"); http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); go http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil); for { if _,err:=os.Stat(os.Getenv("FRANK_EXIT_TRIGGER")); err==nil { break }; time.Sleep(10*time.Millisecond) }; fmt.Print(""); os.Exit(%d) }
`, code), "FRANK_SERVER_PID="+serverPID, "FRANK_EXIT_TRIGGER="+trigger)
			serverPort, vitePort := distinctPorts(t)
			o, _ := lifecycleOptions(t, root, serverPort, vitePort, "FRANK_VITE_PID="+vitePID)
			var temp string
			o.tempCreated = func(p string) { temp = p }
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan *Error, 1)
			go func() { done <- Run(ctx, o) }()
			if err := waitReady(o.Stderr, readyLimit); err != nil {
				cancel()
				_ = waitRunResult(t, done, "server exit failed readiness")
				t.Fatal(err)
			}
			if err := os.WriteFile(trigger, nil, 0o600); err != nil {
				cancel()
				_ = waitRunResult(t, done, "server exit failed trigger")
				t.Fatal(err)
			}
			err := waitRunResult(t, done, "server exit after ready")
			cancel()
			want := 1
			if code > 0 {
				want = code
			}
			if err == nil || err.Code != "server_exited" || err.Exit != want {
				t.Fatalf("error=%#v", err)
			}
			waitProcessReaped(t, waitFilePID(t, serverPID))
			waitProcessReaped(t, waitFilePID(t, vitePID))
			assertTempRemoved(t, temp)
			assertAddressesReusable(t, serverPort, vitePort)
		})
	}
}

func TestRunViteExitAfterReadyCleansServer(t *testing.T) {
	t.Parallel()
	for _, code := range []int{0, 29} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			t.Parallel()
			serverPID, vitePID := filepath.Join(t.TempDir(), "server.pid"), filepath.Join(t.TempDir(), "vite.pid")
			trigger := filepath.Join(t.TempDir(), "exit.trigger")
			root := helperProject(t, `package main
import("net/http";"os";"strconv")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); token:=os.Getenv("FRANK_DEV_READY_TOKEN"); http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil) }
`, "FRANK_SERVER_PID="+serverPID)
			serverPort, vitePort := distinctPorts(t)
			o, _ := lifecycleOptions(t, root, serverPort, vitePort, "FRANK_VITE_PID="+vitePID, "FRANK_EXIT_CODE="+strconv.Itoa(code), "FRANK_VITE_EXIT_TRIGGER="+trigger)
			var temp string
			o.tempCreated = func(p string) { temp = p }
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan *Error, 1)
			go func() { done <- Run(ctx, o) }()
			if err := waitReady(o.Stderr, readyLimit); err != nil {
				cancel()
				_ = waitRunResult(t, done, "Vite exit failed readiness")
				t.Fatal(err)
			}
			if err := os.WriteFile(trigger, nil, 0o600); err != nil {
				cancel()
				_ = waitRunResult(t, done, "Vite exit failed trigger")
				t.Fatal(err)
			}
			err := waitRunResult(t, done, "vite exit after ready")
			cancel()
			want := 1
			if code > 0 {
				want = code
			}
			if err == nil || err.Code != "vite_exited" || err.Exit != want {
				t.Fatalf("error=%#v", err)
			}
			waitProcessReaped(t, waitFilePID(t, serverPID))
			waitProcessReaped(t, waitFilePID(t, vitePID))
			assertTempRemoved(t, temp)
			assertAddressesReusable(t, serverPort, vitePort)
		})
	}
}

func TestRunServerLeaderExitReapsOwnedDescendant(t *testing.T) {
	t.Parallel()
	serverPID := filepath.Join(t.TempDir(), "server.pid")
	descendantPID := filepath.Join(t.TempDir(), "descendant.pid")
	vitePID := filepath.Join(t.TempDir(), "vite.pid")
	trigger := filepath.Join(t.TempDir(), "exit.trigger")
	root := helperProject(t, `package main
import("net/http";"os";"os/exec";"strconv";"time")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); child:=exec.Command("sh","-c","trap '' TERM; exec sleep 30"); if child.Start()!=nil { os.Exit(40) }; os.WriteFile(os.Getenv("FRANK_DESC_PID"),[]byte(strconv.Itoa(child.Process.Pid)),0600); token:=os.Getenv("FRANK_DEV_READY_TOKEN"); http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); go http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil); for { if _,err:=os.Stat(os.Getenv("FRANK_EXIT_TRIGGER")); err==nil { break }; time.Sleep(10*time.Millisecond) }; os.Exit(37) }
`, "FRANK_SERVER_PID="+serverPID, "FRANK_DESC_PID="+descendantPID, "FRANK_EXIT_TRIGGER="+trigger)
	ctx, cancel := context.WithCancel(context.Background())
	serverPort, vitePort := distinctPorts(t)
	o, _ := lifecycleOptions(t, root, serverPort, vitePort, "FRANK_VITE_PID="+vitePID)
	var temp string
	o.tempCreated = func(path string) { temp = path }
	done := make(chan *Error, 1)
	go func() { done <- Run(ctx, o) }()
	if err := waitReady(o.Stderr, readyLimit); err != nil {
		cancel()
		_ = waitRunResult(t, done, "leader exit failed readiness")
		t.Fatal(err)
	}
	spid := waitFilePID(t, serverPID)
	dpid := waitFilePID(t, descendantPID)
	vpid := waitFilePID(t, vitePID)
	if err := os.WriteFile(trigger, nil, 0o600); err != nil {
		cancel()
		_ = waitRunResult(t, done, "leader exit failed trigger")
		t.Fatal(err)
	}
	runErr := waitRunResult(t, done, "leader exit with descendant")
	cancel()
	if runErr == nil || runErr.Code != "server_exited" || runErr.Exit != 37 {
		t.Fatalf("error=%#v", runErr)
	}
	waitProcessReaped(t, spid)
	waitProcessTerminated(t, dpid)
	waitProcessReaped(t, vpid)
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, serverPort, vitePort)
}

func TestRunRuntimeIgnoredTermAndDescendantEscalate(t *testing.T) {
	t.Parallel()
	serverPID, descendantPID, vitePID := filepath.Join(t.TempDir(), "server.pid"), filepath.Join(t.TempDir(), "desc.pid"), filepath.Join(t.TempDir(), "vite.pid")
	root := helperProject(t, `package main
import("net/http";"os";"os/exec";"os/signal";"strconv";"syscall")
func main(){ signal.Ignore(syscall.SIGTERM); os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); c:=exec.Command("sh","-c","trap '' TERM; exec sleep 30"); c.Start(); os.WriteFile(os.Getenv("FRANK_DESC_PID"),[]byte(strconv.Itoa(c.Process.Pid)),0600); token:=os.Getenv("FRANK_DEV_READY_TOKEN"); http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil) }
`, "FRANK_SERVER_PID="+serverPID, "FRANK_DESC_PID="+descendantPID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverPort, vitePort := distinctPorts(t)
	o, _ := lifecycleOptions(t, root, serverPort, vitePort, "FRANK_VITE_PID="+vitePID)
	var temp string
	o.tempCreated = func(p string) { temp = p }
	done := make(chan *Error, 1)
	go func() { done <- Run(ctx, o) }()
	spid := waitFilePID(t, serverPID)
	dpid := waitFilePID(t, descendantPID)
	vpid := waitFilePID(t, vitePID)

	if err := waitReady(o.Stderr, 10*time.Second); err != nil {
		cancel()
		_ = waitRunResult(t, done, "ignored TERM readiness failure")
		t.Fatal(err)
	}
	start := time.Now()
	cancel()
	if err := waitRunResult(t, done, "ignored TERM and descendant"); err != nil {
		t.Fatalf("error=%#v", err)
	}
	waitProcessReaped(t, spid)
	waitProcessTerminated(t, dpid)
	waitProcessReaped(t, vpid)
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, serverPort, vitePort)
	if time.Since(start) > 4*time.Second {
		t.Fatal("cleanup exceeded bound")
	}
}

func TestRunRepeatedCancellationIsIdempotent(t *testing.T) {
	t.Parallel()
	serverPID, vitePID := filepath.Join(t.TempDir(), "server.pid"), filepath.Join(t.TempDir(), "vite.pid")
	root := helperProject(t, `package main
import("net/http";"os";"strconv")
func main(){ os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600); token:=os.Getenv("FRANK_DEV_READY_TOKEN"); http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil) }
`, "FRANK_SERVER_PID="+serverPID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverPort, vitePort := distinctPorts(t)
	o, _ := lifecycleOptions(t, root, serverPort, vitePort, "FRANK_VITE_PID="+vitePID)
	var temp string
	o.tempCreated = func(p string) { temp = p }
	done := make(chan *Error, 1)
	go func() { done <- Run(ctx, o) }()
	spid := waitFilePID(t, serverPID)
	vpid := waitFilePID(t, vitePID)

	if err := waitReady(o.Stderr, 10*time.Second); err != nil {
		cancel()
		_ = waitRunResult(t, done, "repeated cancellation readiness failure")
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		cancel()
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("error=%#v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("repeated cancellation deadlocked")
	}
	waitProcessReaped(t, spid)
	waitProcessReaped(t, vpid)
	assertTempRemoved(t, temp)
	assertAddressesReusable(t, serverPort, vitePort)
}
