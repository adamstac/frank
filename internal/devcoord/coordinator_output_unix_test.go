//go:build darwin || linux

package devcoord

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
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"frankgo.dev/frank/internal/devconfig"
)

const gatedServer = `package main
import("fmt";"net/http";"os";"strconv";"strings";"time")
func open() bool { gate:=os.Getenv("FRANK_GATE"); if gate=="" { return true }; _,err:=os.Stat(gate); return err==nil }
func main(){
	os.WriteFile(os.Getenv("FRANK_SERVER_STREAMS"),[]byte(streams()),0600)
	os.WriteFile(os.Getenv("FRANK_SERVER_PID"),[]byte(strconv.Itoa(os.Getpid())),0600)
	if end:=os.Getenv("FRANK_END"); end!="" { go func(){ for { if _,err:=os.Stat(end); err==nil { os.Exit(7) }; time.Sleep(10*time.Millisecond) } }() }
	if fill:=os.Getenv("FRANK_FILL"); fill!="" { go func(){
		for !open() { time.Sleep(10*time.Millisecond) }
		failed:=0
		for i:=range 2000 { for _,stream:=range []*os.File{os.Stdout,os.Stderr} { if _,err:=fmt.Fprintf(stream,"app line %04d %s\n",i,strings.Repeat("x",40)); err!=nil { failed++ } } }
		os.WriteFile(fill,[]byte(fmt.Sprintf("%d failed.",failed)),0600)
	}() }
	http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){ if !open() { w.WriteHeader(503); return }; w.Header().Set("Content-Type","application/octet-stream"); w.Write([]byte(os.Getenv("FRANK_DEV_READY_TOKEN"))) })
	http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil)
}
func streams() string { out,_:=os.Stdout.Stat(); errs,_:=os.Stderr.Stat(); return fmt.Sprint(id(out)," ",id(errs)) }
`

const streamID = `package main
import("fmt";"os";"syscall")
func id(info os.FileInfo) string { stat:=info.Sys().(*syscall.Stat_t); return fmt.Sprintf("%d:%d",stat.Dev,stat.Ino) }
`

func identity(t *testing.T, file *os.File) string {
	t.Helper()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
}

func viteOutputMode(mode string) error {
	if path := os.Getenv("FRANK_VITE_STREAMS"); path != "" {
		var out, errs syscall.Stat_t
		if err := errors.Join(syscall.Fstat(1, &out), syscall.Fstat(2, &errs)); err != nil {
			return err
		}
		if mode == "nonblocking" {
			if err := errors.Join(syscall.SetNonblock(1, true), syscall.SetNonblock(2, true)); err != nil {
				return err
			}
		}
		if err := os.WriteFile(path, fmt.Appendf(nil, "%d:%d %d:%d", out.Dev, out.Ino, errs.Dev, errs.Ino), 0o600); err != nil {
			return err
		}
	}
	switch mode {
	case "alternating":
		for i := range 200 {
			fmt.Fprintf(os.Stdout, "out %d\n", i)
			fmt.Fprintf(os.Stderr, "err %d\n", i)
		}
	case "until closed":

		fd, err := syscall.Dup(1)
		if err != nil {
			return err
		}
		out := os.NewFile(uintptr(fd), "copy")
		for {
			if _, err := out.WriteString("vite\n"); err != nil {
				return os.WriteFile(os.Getenv("FRANK_VITE_CLOSED"), []byte(err.Error()+"."), 0o600)
			}
			time.Sleep(10 * time.Millisecond)
		}
	case "leaves a child":

		child := exec.Command("/bin/sh", "-c", `i=0; while [ -e "$0" ] && [ $i -lt 3000 ]; do i=$((i+1)); /bin/sleep 0.1; done`, os.Getenv("FRANK_VITE_STREAMS"))
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := child.Start(); err != nil {
			return err
		}
		fmt.Print("vite: last words")
		os.Exit(9)
	}
	return nil
}

type session struct {
	cancel context.CancelFunc
	done   chan *Error
}

func startSession(t *testing.T, o Options) session {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	return session{cancel, startRun(t, ctx, cancel, o)}
}

func startSessionAfterBuild(t *testing.T, o Options) session {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	return session{cancel, startRunAfterBuild(t, ctx, cancel, o)}
}

func testPipe(t *testing.T) (reader, writer *os.File) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	return reader, writer
}

func closeAfter(t *testing.T, reader *os.File) {
	t.Helper()
	t.Cleanup(func() { _ = reader.Close() })
}

type collector struct {
	mu    sync.Mutex
	data  bytes.Buffer
	ended chan struct{}
}

func collect(reader io.Reader) *collector {
	c := &collector{ended: make(chan struct{})}
	go func() {
		defer close(c.ended)
		buffer := make([]byte, 4096)
		for {
			n, err := reader.Read(buffer)
			c.mu.Lock()
			c.data.Write(buffer[:n])
			c.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return c
}

func (c *collector) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data.String()
}

func (c *collector) wait(t *testing.T, want string) {
	t.Helper()
	for deadline := time.Now().Add(readyLimit); !strings.Contains(c.String(), want); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("output never contained %q: %q", want, c.String())
		}
	}
}

func waitSignal(t *testing.T, signal <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(readyLimit):
		t.Fatalf("%s never happened", what)
	}
}

type outputFixture struct {
	Options
	directory string
	temp      string
}

func (f *outputFixture) path(name string) string { return filepath.Join(f.directory, name) }

func outputSession(t *testing.T, viteMode string, env ...string) *outputFixture {
	t.Helper()
	f := &outputFixture{directory: t.TempDir()}
	env = append(env, "FRANK_SERVER_PID="+f.path("server.pid"), "FRANK_SERVER_STREAMS="+f.path("server.streams"))
	root := helperProject(t, gatedServer, env...)
	if err := os.WriteFile(filepath.Join(root, "server", "id.go"), []byte(streamID), 0o600); err != nil {
		t.Fatal(err)
	}
	serverPort, vitePort := distinctPorts(t)
	f.Options, _ = lifecycleOptions(t, root, serverPort, vitePort, "FRANK_VITE_PID="+f.path("vite.pid"), "FRANK_VITE_STREAMS="+f.path("vite.streams"), "FRANK_VITE_CLOSED="+f.path("vite.closed"), "FRANK_VITE_MODE="+viteMode)
	f.startupTimeout = time.Hour
	f.tempCreated = func(path string) { f.temp = path }
	return f
}

func (f *outputFixture) viteScript(script string) {
	f.viteCommand = func(int, string) (string, []string) { return "/bin/sh", []string{"-c", script} }
}

func (f *outputFixture) assertNothingLeft(t *testing.T, pidFiles ...string) {
	t.Helper()
	for _, name := range pidFiles {
		waitProcessReaped(t, waitFilePID(t, f.path(name)))
	}
	assertTempRemoved(t, f.temp)
	ports := []int{f.Config.ServerPort}
	if f.Config.Vite != nil {
		ports = append(ports, f.Config.Vite.Port)
	}
	assertAddressesReusable(t, ports...)
}

func TestUnreadyNamesEachMissingService(t *testing.T) {
	t.Parallel()
	config := devconfig.Config{ServerOrigin: "http://127.0.0.1:1", Vite: &devconfig.Vite{Origin: "http://127.0.0.1:2"}}
	for _, test := range []struct {
		serverReady, viteReady bool
		want                   string
	}{
		{false, true, "the server at http://127.0.0.1:1"},
		{true, false, "Vite at http://127.0.0.1:2"},
		{false, false, "the server at http://127.0.0.1:1 and Vite at http://127.0.0.1:2"},
	} {
		if got := unready(config, test.serverReady, test.viteReady); got != test.want {
			t.Errorf("unready=%q want %q", got, test.want)
		}
	}
}

func TestRunNamesWhatIsNotReady(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name           string
		vite, serverUp bool
		limit          time.Duration
		missing        string
	}{
		{name: "server", limit: 2 * time.Second, missing: "the server at %server"},
		{name: "Vite", vite: true, serverUp: true, limit: 10 * time.Second, missing: "Vite at %vite"},
		{name: "both", vite: true, limit: 2 * time.Second, missing: "the server at %server and Vite at %vite"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			gate := filepath.Join(t.TempDir(), "never")
			if test.serverUp {
				gate = ""
			}
			f := outputSession(t, "", "FRANK_GATE="+gate)
			f.viteScript("exec /bin/sleep 300")
			replace := strings.NewReplacer("%server", f.Config.ServerOrigin, "%vite", f.Config.Vite.Origin)
			if !test.vite {
				f.Config.Vite = nil
			}
			f.startupTimeout = test.limit
			notice := make(chan time.Time, 1)
			f.startupNotice = notice
			if !test.serverUp {
				notice <- time.Time{}
			}
			f.closeAuthoritative = func(listener *net.TCPListener) error {
				if test.serverUp {
					notice <- time.Time{}
				}
				return listener.Close()
			}
			missing := replace.Replace(test.missing)
			message := missing + " did not become ready within 1 minute"
			if !test.serverUp {
				message += "; if the server isn't just slow, it must serve on the listener from devlistener.Adopt and answer /_frank/dev/ready, as in https://frankgo.dev/docs/development"
			}
			if test.vite {
				message += "; if Vite isn't just slow, check in its config that server.https is off, that server.proxy doesn't cover every path, and that no plugin holds it up"
			}
			assertOutcome(t, Run(context.Background(), f.Options), codeStartupTimeout, message)
			output, err := os.ReadFile(f.Stderr.Name())
			if want := "frank: starting: still waiting for " + missing + "; startup may take up to 1 minute\n"; err != nil || string(output) != want {
				t.Errorf("stderr=%q: %v\n want=%q", output, err, want)
			}
			f.assertNothingLeft(t)
		})
	}
}

func TestRunSaysNothingMoreAboutACancelledStartup(t *testing.T) {
	t.Parallel()
	f := outputSession(t, "", "FRANK_GATE="+filepath.Join(t.TempDir(), "never"))
	notice := make(chan time.Time, 1)
	notice <- time.Time{}
	f.startupNotice = notice
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.beforeOwnLine = func(string) { cancel() }
	assertOutcome(t, Run(ctx, f.Options), codeStartFailed, "development startup was cancelled")
	if output, err := os.ReadFile(f.Stderr.Name()); err != nil || len(output) != 0 {
		t.Errorf("stderr=%q: %v", output, err)
	}
	f.assertNothingLeft(t)
}

func TestRunReportsAnExitDuringStartupBeforeTheLimit(t *testing.T) {
	t.Parallel()
	f := outputSession(t, "", "FRANK_GATE="+filepath.Join(t.TempDir(), "never"))
	f.viteScript("exit 7")
	err := waitRunResult(t, startSessionAfterBuild(t, f.Options).done, "Vite exit during startup")
	if err == nil || err.Code != "vite_exited" || err.Exit != 7 {
		t.Fatalf("error=%#v", err)
	}
	f.assertNothingLeft(t)
}

func TestRunEndsWhileItsOwnLineIsStalled(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"still starting", "ready"} {
		t.Run(line, func(t *testing.T) {
			t.Parallel()
			gate := ""
			if line == "still starting" {
				gate = filepath.Join(t.TempDir(), "never")
			}
			f := outputSession(t, "", "FRANK_GATE="+gate)
			reader, writer := testPipe(t)
			fillPipe(t, writer)
			f.Stderr = writer
			writing := make(chan struct{})
			if line == "ready" {

				var readings atomic.Int32
				f.now = func() time.Time {
					if readings.Add(1) == 3 {
						close(writing)
					}
					return time.Now()
				}
			} else {
				notice := make(chan time.Time, 1)
				notice <- time.Time{}
				f.startupNotice = notice
				f.beforeOwnLine = func(string) { close(writing) }
			}
			s := startSession(t, f.Options)
			closeAfter(t, reader)
			waitSignal(t, writing, "the "+line+" line")

			waitFilePID(t, f.path("server.pid"))
			waitFilePID(t, f.path("vite.pid"))
			s.cancel()
			err := waitRunResult(t, s.done, "stalled stderr")
			if line == "ready" {
				if err != nil {
					t.Fatalf("error=%#v", err)
				}
			} else {
				assertOutcome(t, err, codeStartFailed, "development startup was cancelled")
			}
			f.assertNothingLeft(t, "server.pid", "vite.pid")
		})
	}
}

func TestRunGivesViteItsOwnPipeOnlyInPlaceOfAPipe(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name             string
		outPipe, errPipe bool
	}{{"neither", false, false}, {"stdout", true, false}, {"stderr", false, true}, {"both", true, true}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := outputSession(t, "nonblocking")
			ready := func(s session) error { return waitReady(f.Stderr, s.done, readyLimit) }
			var readers []*os.File
			if test.outPipe {
				reader, writer := testPipe(t)
				collect(reader)
				f.Stdout, readers = writer, append(readers, reader)
			}
			if test.errPipe {
				reader, writer := testPipe(t)
				output := collect(reader)
				f.Stderr, readers = writer, append(readers, reader)
				ready = func(session) error { output.wait(t, "frank: ready:"); return nil }
			}
			s := startSession(t, f.Options)
			for _, reader := range readers {
				closeAfter(t, reader)
			}
			if err := ready(s); err != nil {
				t.Fatal(err)
			}
			own := []string{identity(t, f.Stdout), identity(t, f.Stderr)}
			if got := waitContent(t, f.path("server.streams"), " "); got != strings.Join(own, " ") {
				t.Errorf("the server's streams are %s, want %s", got, own)
			}
			vite := strings.Fields(waitContent(t, f.path("vite.streams"), " "))
			for i, piped := range []bool{test.outPipe, test.errPipe} {
				if direct := vite[i] == own[i]; direct == piped {
					t.Errorf("Vite's stream %d attached directly=%v, although it is a pipe=%v", i+1, direct, piped)
				}
			}
			s.cancel()
			if err := waitRunResult(t, s.done, "streams"); err != nil {
				t.Errorf("error=%#v", err)
			}
			f.assertNothingLeft(t, "server.pid", "vite.pid")
		})
	}
}

func TestRunKeepsTheOrderOfAJoinedStream(t *testing.T) {
	t.Parallel()
	f := outputSession(t, "alternating")
	reader, writer := testPipe(t)
	output := collect(reader)
	f.Stdout, f.Stderr = writer, writer
	s := startSession(t, f.Options)
	closeAfter(t, reader)
	output.wait(t, "frank: ready:")
	s.cancel()
	if err := waitRunResult(t, s.done, "joined stream"); err != nil {
		t.Fatalf("error=%#v", err)
	}
	var want strings.Builder
	for i := range 200 {
		fmt.Fprintf(&want, "out %d\nerr %d\n", i, i)
	}
	if got := output.String(); !strings.HasPrefix(got, want.String()) {
		t.Errorf("Vite's lines are out of order: %q", got)
	}
}

func TestRunLosesNothingWhenViteMakesItsOutputNonBlocking(t *testing.T) {
	t.Parallel()
	gate := filepath.Join(t.TempDir(), "gate")
	result := filepath.Join(t.TempDir(), "result")
	f := outputSession(t, "nonblocking", "FRANK_GATE="+gate, "FRANK_FILL="+result)
	reader, writer := testPipe(t)
	fillPipe(t, writer)
	f.Stdout, f.Stderr = writer, writer
	committed := make(chan struct{})
	f.closeAuthoritative = func(listener *net.TCPListener) error { close(committed); return listener.Close() }
	s := startSessionAfterBuild(t, f.Options)
	closeAfter(t, reader)
	waitContent(t, f.path("vite.streams"), " ")
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	waitSignal(t, committed, "server readiness")
	waitWhileStalled(t, result)
	output := collect(reader)
	if got := waitContent(t, result, "."); got != "0 failed." {
		t.Errorf("the server's writes: %s", got)
	}
	output.wait(t, "frank: ready: server "+f.Config.ServerOrigin+"; vite "+f.Config.Vite.Origin)
	s.cancel()
	if err := waitRunResult(t, s.done, "non-blocking Vite"); err != nil {
		t.Errorf("error=%#v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, output.ended, "the end of the output")
	for i := range 2000 {
		if got := strings.Count(output.String(), fmt.Sprintf("app line %04d %s\n", i, strings.Repeat("x", 40))); got != 2 {
			t.Fatalf("app line %d arrived %d times, want 2", i, got)
		}
	}
	f.assertNothingLeft(t, "server.pid", "vite.pid")
}

func waitWhileStalled(t *testing.T, result string) {
	t.Helper()
	time.Sleep(300 * time.Millisecond)
	if data, err := os.ReadFile(result); err == nil {
		t.Errorf("writes to a stalled pipe finished: %s", data)
	}
}

func TestRunEndsWhenNobodyReadsVite(t *testing.T) {
	t.Parallel()
	f := outputSession(t, "")
	wrote := f.path("wrote")
	f.viteScript("echo 'nobody reads this'; echo done > '" + wrote + "'; exec /bin/sleep 300")
	reader, writer := testPipe(t)
	fillPipe(t, writer)
	f.Stdout = writer
	s := startSessionAfterBuild(t, f.Options)
	closeAfter(t, reader)
	waitContent(t, wrote, "done")
	waitFilePID(t, f.path("server.pid"))
	s.cancel()
	assertOutcome(t, waitRunResult(t, s.done, "unread Vite output"), codeStartFailed, "development startup was cancelled")
	f.assertNothingLeft(t, "server.pid")
}

func TestRunShowsViteAClosedOutput(t *testing.T) {
	t.Parallel()
	f := outputSession(t, "until closed")
	reader, writer := testPipe(t)
	f.Stdout = writer
	s := startSessionAfterBuild(t, f.Options)
	closeAfter(t, reader)
	line := make([]byte, 5)
	if err := reader.SetReadDeadline(time.Now().Add(readyLimit)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(reader, line); err != nil || string(line) != "vite\n" {
		t.Fatalf("Vite wrote %q: %v", line, err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if got := waitContent(t, f.path("vite.closed"), "."); !strings.Contains(got, "broken pipe") {
		t.Errorf("Vite's write failed with %q", got)
	}
	if err := waitReady(f.Stderr, s.done, readyLimit); err != nil {
		t.Fatal(err)
	}
	s.cancel()
	if err := waitRunResult(t, s.done, "closed output"); err != nil {
		t.Errorf("error=%#v", err)
	}
	f.assertNothingLeft(t, "server.pid", "vite.pid")
}

func TestRunDeliversViteUnchangedBeforeItReturns(t *testing.T) {
	t.Parallel()
	f := outputSession(t, "", "FRANK_GATE="+filepath.Join(t.TempDir(), "never"))
	f.viteScript(`printf '\033[32mvite\033[39m \000 \377\376 caf\303\251\r\n'; printf 'last words, no line ending' >&2; exit 9`)
	reader, writer := testPipe(t)
	output := collect(reader)
	f.Stdout, f.Stderr = writer, writer
	s := startSessionAfterBuild(t, f.Options)
	closeAfter(t, reader)
	err := waitRunResult(t, s.done, "failing Vite")
	if err == nil || err.Code != "vite_exited" || err.Exit != 9 {
		t.Errorf("error=%#v", err)
	}

	_, writeErr := writer.WriteString("frank: error\n")
	if err := errors.Join(writeErr, writer.Close()); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, output.ended, "the end of the output")
	if want := "\x1b[32mvite\x1b[39m \x00 \xff\xfe caf\xc3\xa9\r\nlast words, no line endingfrank: error\n"; output.String() != want {
		t.Errorf("output=%q\n  want=%q", output.String(), want)
	}
	f.assertNothingLeft(t)
}

func TestRunEndsWhenSomethingKeepsVitesOutputOpen(t *testing.T) {
	t.Parallel()
	f := outputSession(t, "leaves a child", "FRANK_GATE="+filepath.Join(t.TempDir(), "never"))
	reader, writer := testPipe(t)
	output := collect(reader)
	f.Stdout = writer
	err := waitRunResult(t, startSessionAfterBuild(t, f.Options).done, "kept output")
	closeAfter(t, reader)
	if err == nil || err.Code != "vite_exited" || err.Exit != 9 {
		t.Errorf("error=%#v", err)
	}
	if output.wait(t, "vite: last words"); output.String() != "vite: last words" {
		t.Errorf("output=%q", output.String())
	}
	f.assertNothingLeft(t, "vite.pid")
}

func TestRelaysCloseEveryDescriptor(t *testing.T) {
	const child = "FRANK_TEST_RELAY_LIMIT"
	if os.Getenv(child) == "" {
		t.Parallel()
		command := exec.Command(os.Args[0], "-test.run=^TestRelaysCloseEveryDescriptor$", "-test.v")
		command.Env = append(os.Environ(), child+"=1")
		if output, err := command.CombinedOutput(); err != nil || !bytes.Contains(output, []byte("--- PASS: TestRelaysCloseEveryDescriptor")) {
			t.Fatalf("%v\n%s", err, output)
		}
		return
	}
	_, stdout := testPipe(t)
	_, stderr := testPipe(t)
	open := func() (count int) {
		var stat syscall.Stat_t
		for fd := range 1024 {
			if syscall.Fstat(fd, &stat) == nil {
				count++
			}
		}
		return count
	}
	before := open()
	_, _, both, err := relayStreams(stdout, stderr)
	if err != nil || len(both) != 2 {
		t.Fatalf("relays=%d: %v", len(both), err)
	}
	if err := both.closeWriters(); err != nil {
		t.Error(err)
	}
	both.finish()
	if after := open(); after != before {
		t.Errorf("%d descriptors are open after both relays, want %d", after, before)
	}

	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	highest := max(reader.Fd(), writer.Fd())
	if err := errors.Join(reader.Close(), writer.Close()); err != nil {
		t.Fatal(err)
	}
	lowered := limit
	lowered.Cur = uint64(highest) + 2
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lowered); err != nil {
		t.Fatal(err)
	}
	_, _, one, err := relayStreams(stdout, stderr)
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(err, syscall.EMFILE) || len(one) != 1 {
		t.Fatalf("relays=%d: %v", len(one), err)
	}
	if err := one.closeWriters(); err != nil {
		t.Error(err)
	}
	one.finish()
	if after := open(); after != before {
		t.Errorf("%d descriptors are open after the second pipe failed, want %d", after, before)
	}
}

func stopGroup(t *testing.T, group int, directory string) {
	t.Helper()
	t.Cleanup(func() {
		processes, err := exec.Command("/bin/ps", "-wwAo", "pgid=,command=").Output()
		if err != nil {
			t.Errorf("list processes: %v", err)
		}
		for line := range strings.Lines(string(processes)) {
			number, command, _ := strings.Cut(strings.TrimSpace(line), " ")
			if number == strconv.Itoa(group) && strings.Contains(command, directory) {
				_ = syscall.Kill(-group, syscall.SIGKILL)
				return
			}
		}
	})
}

func TestRunStopsWhatAKilledBuildLeaves(t *testing.T) {
	records := t.TempDir()
	t.Setenv("FRANK_RECORDS", records)

	fakeTools(t, map[string]string{"go": `echo $$ > "$FRANK_RECORDS/go.pid"
/bin/sh -c 'trap "" TERM; echo $$ > "$FRANK_RECORDS/compiler.pid"; end=$(($(/bin/date +%s)+60)); while [ $(/bin/date +%s) -lt $end ]; do i=0; while [ $i -lt 500 ]; do i=$((i+1)); echo x > "$TMPDIR/$i"; done; done' "$FRANK_RECORDS" &
wait
`})
	o, temp := endingOptions(t)
	s := startSession(t, o)
	leader := waitFilePID(t, filepath.Join(records, "go.pid"))
	stopGroup(t, leader, filepath.Dir(records))
	compiler := waitFilePID(t, filepath.Join(records, "compiler.pid"))

	if err := syscall.Kill(leader, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	err := waitRunResult(t, s.done, "killed go")
	waitProcessTerminated(t, compiler)
	assertOutcome(t, err, codeBuildFailed, "server build failed, because go was stopped by a signal: killed; start frank dev again")
	if err.CleanupMessage != "" {
		t.Errorf("cleanup: %v", err.Cause)
	}
	assertTempRemoved(t, *temp)
	assertAddressesReusable(t, o.Config.ServerPort)
}

func TestRunPrintsACompileErrorInFull(t *testing.T) {
	t.Parallel()
	root := helperProject(t, "package main\nfunc main() { missingOne(); missingTwo() }\n")
	o := fixtureOptions(root, freePort(t))
	o.Stdout, o.Stderr = outputFiles(t)
	assertOutcome(t, Run(context.Background(), o), codeBuildFailed, "server build failed; fix the errors that go printed, then start frank dev again")
	output, err := os.ReadFile(o.Stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"undefined: missingOne", "undefined: missingTwo\n"} {
		if !strings.Contains(string(output), want) {
			t.Errorf("stderr=%q lacks %q", output, want)
		}
	}
}

func TestEndGroupDoesNotWaitForAnEmptyGroup(t *testing.T) {
	t.Parallel()
	command := exec.Command("/bin/sh", "-c", "exit 1")
	configureProcessGroup(command)
	if err := command.Run(); err == nil {
		t.Fatal("the leader didn't fail")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := endGroup(ctx, command.Process.Pid); err != nil {
		t.Errorf("group %s: %v", strconv.Itoa(command.Process.Pid), err)
	}
}
