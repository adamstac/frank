//go:build darwin || linux

package devlistener_test

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"frankgo.dev/frank/devlistener"
)

func TestAdoptMarkerAbsentDoesNotTouchFD3(t *testing.T) {
	t.Setenv("FRANK_DEV_READY_TOKEN", strings.Repeat("A", 43))
	listener, adopted, err := devlistener.Adopt()
	if err != nil || adopted || listener != nil {
		t.Fatalf("Adopt() = (%v, %v, %v)", listener, adopted, err)
	}
}

func TestAdoptMarkerAbsentEnvironmentFallbackMatrixDoesNotTouchLiveFD3(t *testing.T) {
	t.Parallel()
	tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tcp.Close(); err != nil {
			t.Errorf("close absent-marker TCP fixture: %v", err)
		}
	})
	file, err := tcp.File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Errorf("close absent-marker transfer fixture: %v", err)
		}
	})

	cases := []struct {
		name string
		env  []string
	}{
		{name: "no Frank variables"},
		{name: "stale companions", env: []string{"FRANK_DEV_READY_TOKEN=stale", "FRANK_DEV_VITE_URL=stale"}},
		{name: "manual address", env: []string{"FRANK_DEV_ADDR=127.0.0.1:8080"}},
	}
	results := make([]<-chan error, len(cases))
	for i, tc := range cases {
		results[i] = startAdoptProcess("absent", tc.env, file)
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := <-results[i]; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAdoptSubprocessContracts(t *testing.T) {
	t.Parallel()
	tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tcp.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("close TCP fixture: %v", err)
		}
	})
	tcpFile, err := tcp.File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tcpFile.Close(); err != nil {
			t.Errorf("close TCP transfer fixture: %v", err)
		}
	})

	usable, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := usable.Close(); err != nil {
			t.Errorf("close usable-listener fixture: %v", err)
		}
	})
	usableFile, err := usable.File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := usableFile.Close(); err != nil {
			t.Errorf("close usable-listener transfer fixture: %v", err)
		}
	})

	regular, err := os.CreateTemp(t.TempDir(), "regular")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := regular.Close(); err != nil {
			t.Errorf("close regular-file fixture: %v", err)
		}
	})

	wrong, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := wrong.Close(); err != nil {
			t.Errorf("close wrong-address fixture: %v", err)
		}
	})
	wrongFile, err := wrong.File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := wrongFile.Close(); err != nil {
			t.Errorf("close wrong-address transfer fixture: %v", err)
		}
	})

	unixListener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(t.TempDir(), "s"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unixListener.Close(); err != nil {
			t.Errorf("close Unix fixture: %v", err)
		}
	})
	unixFile, err := unixListener.File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unixFile.Close(); err != nil {
			t.Errorf("close Unix transfer fixture: %v", err)
		}
	})

	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := udp.Close(); err != nil {
			t.Errorf("close UDP fixture: %v", err)
		}
	})
	udpFile, err := udp.File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := udpFile.Close(); err != nil {
			t.Errorf("close UDP transfer fixture: %v", err)
		}
	})

	boundFD, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	syscall.CloseOnExec(boundFD)
	if err := syscall.Bind(boundFD, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(errors.Join(err, syscall.Close(boundFD)))
	}
	boundAddress, err := syscall.Getsockname(boundFD)
	if err != nil {
		t.Fatal(errors.Join(err, syscall.Close(boundFD)))
	}
	boundPort := boundAddress.(*syscall.SockaddrInet4).Port
	boundFile := os.NewFile(uintptr(boundFD), "bound-not-listening")
	t.Cleanup(func() {
		if err := boundFile.Close(); err != nil {
			t.Errorf("close bound socket fixture: %v", err)
		}
	})

	peer, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := peer.Close(); err != nil {
			t.Errorf("close connected peer fixture: %v", err)
		}
	})
	connected, err := net.DialTCP("tcp4", nil, peer.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := connected.Close(); err != nil {
			t.Errorf("close connected socket fixture: %v", err)
		}
	})
	connectedFile, err := connected.File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := connectedFile.Close(); err != nil {
			t.Errorf("close connected transfer fixture: %v", err)
		}
	})

	cases := []struct {
		name string
		file *os.File
		env  []string
		ok   bool
		kept bool
	}{
		{name: "exact success and usable copy", file: usableFile, env: custodyEnv(usable.Addr().String()), ok: true},
		{name: "missing descriptor", env: custodyEnv(tcp.Addr().String()), kept: true},
		{name: "regular file", file: regular, env: custodyEnv(tcp.Addr().String()), kept: true},
		{name: "Unix wrong family", file: unixFile, env: custodyEnv(tcp.Addr().String())},
		{name: "unnamed Unix stream", file: unnamedUnixSocket(t, syscall.SOCK_STREAM), env: custodyEnv(tcp.Addr().String())},
		{name: "unnamed Unix datagram", file: unnamedUnixSocket(t, syscall.SOCK_DGRAM), env: custodyEnv(tcp.Addr().String())},
		{name: "datagram wrong type", file: udpFile, env: custodyEnv(tcp.Addr().String())},
		{name: "bound but not listening", file: boundFile, env: custodyEnv("127.0.0.1:" + strconv.Itoa(boundPort))},
		{name: "connected stream", file: connectedFile, env: custodyEnv(connected.LocalAddr().String())},
		{name: "wrong address", file: wrongFile, env: custodyEnv(tcp.Addr().String())},
		{name: "marker empty", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_LISTENER_FD", "")},
		{name: "marker malformed", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_LISTENER_FD", "03")},
		{name: "address missing", file: tcpFile, env: removeEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_ADDR")},
		{name: "address empty", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_ADDR", "")},
		{name: "address malformed", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_ADDR", "localhost:80")},
		{name: "Vite missing", file: tcpFile, env: removeEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_VITE_URL")},
		{name: "Vite malformed", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_VITE_URL", "https://127.0.0.1:3000/x")},
		{name: "token missing", file: tcpFile, env: removeEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_READY_TOKEN")},
		{name: "token empty", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_READY_TOKEN", "")},
		{name: "token malformed", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_READY_TOKEN", "not-a-token")},
		{name: "only the marker, with a Unix socket", file: unixFile, env: []string{"FRANK_DEV_LISTENER_FD=3"}},
		{name: "only the marker, with an unnamed Unix socket", file: unnamedUnixSocket(t, syscall.SOCK_STREAM), env: []string{"FRANK_DEV_LISTENER_FD=3"}},
		{name: "only the marker, with a regular file", file: regular, env: []string{"FRANK_DEV_LISTENER_FD=3"}, kept: true},
		{name: "only the marker, with nothing passed", env: []string{"FRANK_DEV_LISTENER_FD=3"}, kept: true},
	}
	results := make([]<-chan error, len(cases))
	for i, tc := range cases {
		mode := "failure"
		if tc.ok {
			mode = "success"
		} else if tc.kept {
			mode = "kept"
		}
		results[i] = startAdoptProcess(mode, tc.env, tc.file)
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := <-results[i]; err != nil {
				t.Fatal(err)
			}
		})
	}
}

var adoptSlots = make(chan struct{}, 8)

func startAdoptProcess(mode string, env []string, file *os.File) <-chan error {
	cmd := exec.Command(os.Args[0], "-test.run=^TestAdoptProcess$")
	cmd.Env = slices.Concat(withoutCustodyEnv(os.Environ()), env, []string{"FRANK_ADOPT_HELPER=" + mode})
	if file != nil {
		cmd.ExtraFiles = []*os.File{file}
	}
	done := make(chan error, 1)
	go func() {
		adoptSlots <- struct{}{}
		defer func() { <-adoptSlots }()
		output, err := cmd.CombinedOutput()
		if err != nil {
			err = fmt.Errorf("run error=%w output=%q", err, output)
		}
		done <- err
	}()
	return done
}

func TestAdoptQueuedConnectionStillReturnsUsableListener(t *testing.T) {
	t.Parallel()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close queued-connection listener: %v", err)
		}
	})
	file, err := listener.File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Errorf("close queued-connection transfer: %v", err)
		}
	})
	queued, err := net.DialTCP("tcp4", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := queued.Close(); err != nil {
			t.Errorf("close queued connection: %v", err)
		}
	})
	if err := <-startAdoptProcess("success", custodyEnv(listener.Addr().String()), file); err != nil {
		t.Fatalf("queued-connection adoption: %v", err)
	}
}

func TestAdoptProcess(t *testing.T) {
	mode := os.Getenv("FRANK_ADOPT_HELPER")
	if mode == "" {
		return
	}
	var suppliedSocket string
	if address, addressErr := syscall.Getsockname(3); addressErr == nil {
		suppliedSocket = fmt.Sprintf("%#v", address)
	}
	if mode == "kept" {
		time.Sleep(time.Millisecond)
	}
	var before syscall.Stat_t
	statErr := syscall.Fstat(3, &before)
	listener, adopted, err := devlistener.Adopt()
	if mode == "absent" {
		if err != nil || adopted || listener != nil {
			os.Exit(6)
		}
		if statErr := syscall.Fstat(3, &syscall.Stat_t{}); statErr != nil {
			os.Exit(7)
		}
		return
	}
	if mode == "kept" {
		if err == nil || !adopted || listener != nil {
			os.Exit(8)
		}
		var after syscall.Stat_t
		if err := errors.Join(statErr, syscall.Fstat(3, &after)); err != nil || after.Ino != before.Ino || after.Dev != before.Dev {
			fmt.Fprintf(os.Stderr, "FD 3 changed: %v\n", err)
			os.Exit(9)
		}

		time.Sleep(time.Millisecond)
		server, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			os.Exit(11)
		}
		client, err := net.DialTimeout("tcp4", server.Addr().String(), time.Minute)
		if err != nil || errors.Join(client.Close(), server.Close()) != nil {
			os.Exit(11)
		}
		return
	}
	if mode == "failure" {
		if err == nil || !adopted || listener != nil {
			os.Exit(8)
		}
		statErr := syscall.Fstat(3, &syscall.Stat_t{})
		if statErr == nil {
			os.Exit(10)
		}
		if suppliedSocket != "" {
			for fd := 3; fd < 256; fd++ {
				address, addressErr := syscall.Getsockname(fd)
				if addressErr == nil && fmt.Sprintf("%#v", address) == suppliedSocket {
					fmt.Fprintf(os.Stderr, "copied listener descriptor %d remained open\n", fd)
					os.Exit(12)
				}
			}
		}
		return
	}
	if mode == "message" {
		want := os.Getenv("FRANK_ADOPT_WANT")
		if err == nil || !strings.HasPrefix(err.Error(), want) || strings.Contains(err.Error(), "\n") {
			fmt.Fprintf(os.Stderr, "got  %v\nwant %s\n", err, want)
			os.Exit(13)
		}
		return
	}
	if err != nil || !adopted {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if err := syscall.Close(3); !errors.Is(err, syscall.EBADF) {
		fmt.Fprintln(os.Stderr, "raw FD 3 remained open")
		os.Exit(3)
	}
	dialDone := make(chan error, 1)
	go func() {
		connection, err := net.DialTimeout("tcp4", listener.Addr().String(), time.Second)
		if err == nil {
			err = connection.Close()
		}
		dialDone <- err
	}()
	connection, err := listener.Accept()
	if err == nil {
		err = connection.Close()
	}
	if err != nil || <-dialDone != nil {
		os.Exit(4)
	}
	if err := listener.Close(); err != nil {
		os.Exit(5)
	}
}

func unnamedUnixSocket(t *testing.T, kind int) *os.File {
	t.Helper()
	pair, err := syscall.Socketpair(syscall.AF_UNIX, kind, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range pair {
		syscall.CloseOnExec(fd)
	}
	file, peer := os.NewFile(uintptr(pair[0]), "socket"), os.NewFile(uintptr(pair[1]), "peer")
	t.Cleanup(func() {
		if err := errors.Join(file.Close(), peer.Close()); err != nil {
			t.Errorf("close unnamed Unix fixture: %v", err)
		}
	})
	return file
}

const alreadyCalled = "adopt Frank development listener: Adopt was already called in this process; call it once, and pass its listener to the code that needs it"

func TestAdoptOnceProcess(t *testing.T) {
	want := os.Getenv("FRANK_ADOPT_ONCE")
	if want == "" {
		return
	}
	marker := os.Getenv("FRANK_DEV_LISTENER_FD")
	if err := os.Unsetenv("FRANK_DEV_LISTENER_FD"); err != nil {
		t.Fatal(err)
	}
	if listener, adopted, err := devlistener.Adopt(); listener != nil || adopted || err != nil {
		t.Fatalf("Adopt() without the marker = (%v, %v, %v)", listener, adopted, err)
	}
	if err := os.Setenv("FRANK_DEV_LISTENER_FD", marker); err != nil {
		t.Fatal(err)
	}

	const calls = 16
	var listeners [calls]net.Listener
	var texts [calls]string
	var group sync.WaitGroup
	var ready atomic.Int32
	for i := range calls {
		group.Go(func() {
			for ready.Add(1); ready.Load() < calls; {
				runtime.Gosched()
			}
			listener, adopted, err := devlistener.Adopt()
			if !adopted || (listener == nil) == (err == nil) {
				t.Errorf("Adopt() = (%v, %v, %v)", listener, adopted, err)
			}
			listeners[i] = listener
			if err != nil {
				texts[i] = err.Error()
			}
		})
	}
	group.Wait()
	var listener net.Listener
	refused := 0
	for i := range calls {
		if listeners[i] != nil {
			listener = listeners[i]
		}
		if texts[i] == alreadyCalled {
			refused++
		}
	}
	if refused != calls-1 || (listener != nil) != (want == "listener") {
		t.Fatalf("%d of %d calls were refused as repeats, listener=%v, texts=%q", refused, calls, listener, texts)
	}

	other, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil || other != 3 {
		t.Fatalf("socket = %d, %v, want 3", other, err)
	}
	if again, adopted, err := devlistener.Adopt(); again != nil || !adopted || err == nil || err.Error() != alreadyCalled {
		t.Errorf("a later Adopt() = (%v, %v, %v)", again, adopted, err)
	}
	if err := syscall.Close(other); err != nil {
		t.Errorf("Adopt closed another socket: %v", err)
	}
	if listener != nil {
		client, err := net.DialTimeout("tcp4", listener.Addr().String(), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		server, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(client.Close(), server.Close(), listener.Close()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAdoptWorksOnce(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"listener", "bad settings"} {
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			file, err := listener.File()
			if err != nil {
				t.Fatal(errors.Join(err, listener.Close()))
			}
			defer func() {
				if err := errors.Join(file.Close(), listener.Close()); err != nil {
					t.Error(err)
				}
			}()
			env := custodyEnv(listener.Addr().String())
			if want == "bad settings" {
				env = removeEnv(env, "FRANK_DEV_ADDR")
			}
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAdoptOnceProcess$", "-test.timeout=1m")
			cmd.Env = slices.Concat(withoutCustodyEnv(os.Environ()), env, []string{"FRANK_ADOPT_ONCE=" + want, withoutExitSleep})
			cmd.ExtraFiles = []*os.File{file}
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
		})
	}
}

func withoutCustodyEnv(env []string) []string {
	for _, key := range []string{"FRANK_DEV_LISTENER_FD", "FRANK_DEV_ADDR", "FRANK_DEV_VITE_URL", "FRANK_DEV_READY_TOKEN", "FRANK_ADOPT_HELPER"} {
		env = removeEnv(env, key)
	}
	return env
}

func custodyEnv(addr string) []string {
	return []string{"FRANK_DEV_LISTENER_FD=3", "FRANK_DEV_ADDR=" + addr, "FRANK_DEV_VITE_URL=", "FRANK_DEV_READY_TOKEN=" + strings.Repeat("A", 43)}
}

func replaceEnv(env []string, key, value string) []string {
	return append(removeEnv(env, key), key+"="+value)
}

func removeEnv(env []string, key string) []string {
	out := make([]string, 0, len(env))
	for _, value := range env {
		if !strings.HasPrefix(value, key+"=") {
			out = append(out, value)
		}
	}
	return out
}

func TestAdoptSaysWhoCanAdoptTheListener(t *testing.T) {
	t.Parallel()
	regular, err := os.CreateTemp(t.TempDir(), "regular")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := regular.Close(); err != nil {
			t.Errorf("close regular-file fixture: %v", err)
		}
	})
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	syscall.CloseOnExec(fd)
	datagram := os.NewFile(uintptr(fd), "datagram")
	t.Cleanup(func() {
		if err := datagram.Close(); err != nil {
			t.Errorf("close datagram fixture: %v", err)
		}
	})
	const advice = "; only the program that frank dev starts can adopt the listener, so unset FRANK_DEV_LISTENER_FD in others"
	for name, tc := range map[string]struct {
		file *os.File
		env  []string
		want string
	}{
		"variable set by hand":   {regular, []string{"FRANK_DEV_LISTENER_FD=3"}, "validate Frank development listener environment: the FRANK_DEV variables aren't set as frank dev sets them" + advice},
		"descriptor not passed":  {regular, custodyEnv("127.0.0.1:4321"), "adopt Frank development listener FD 3" + advice + ": inspect descriptor: expected a socket"},
		"another kind of socket": {unnamedUnixSocket(t, syscall.SOCK_STREAM), custodyEnv("127.0.0.1:4321"), "validate Frank development listener FD 3" + advice + ": inspect socket family: expected AF_INET"},
		"datagram socket":        {datagram, custodyEnv("127.0.0.1:4321"), "validate Frank development listener FD 3" + advice + ": inspect socket type: expected SOCK_STREAM"},
	} {
		if err := <-startAdoptProcess("message", append(tc.env, "FRANK_ADOPT_WANT="+tc.want), tc.file); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAdoptedSocketFaultsSayWhoCanAdopt(t *testing.T) {
	t.Parallel()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.DialTCP("tcp4", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	const want = "validate Frank development listener FD 3; only the program that frank dev starts can adopt the listener, so unset FRANK_DEV_LISTENER_FD in others: "
	for name, tc := range map[string]struct {
		socket interface {
			File() (*os.File, error)
			Close() error
		}
		want string
	}{
		"other address": {listener, want + "address mismatch"},
		"not listening": {connection, want + "inspect listening state: "},
	} {
		file, err := tc.socket.File()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := errors.Join(file.Close(), tc.socket.Close()); err != nil {
				t.Errorf("close %s fixture: %v", name, err)
			}
		})
		if err := <-startAdoptProcess("message", append(custodyEnv("127.0.0.1:1"), "FRANK_ADOPT_WANT="+tc.want), file); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
