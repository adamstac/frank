package devlistener_test

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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

	for _, tc := range []struct {
		name string
		env  []string
	}{
		{name: "no Frank variables"},
		{name: "stale companions", env: []string{"FRANK_DEV_READY_TOKEN=stale", "FRANK_DEV_VITE_URL=stale"}},
		{name: "manual address", env: []string{"FRANK_DEV_ADDR=127.0.0.1:8080"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAdoptProcess$")
			cmd.Env = append(withoutCustodyEnv(os.Environ()), append(tc.env, "FRANK_ADOPT_HELPER=absent")...)
			cmd.ExtraFiles = []*os.File{file}
			if output, runErr := cmd.CombinedOutput(); runErr != nil {
				t.Fatalf("run error=%v output=%q", runErr, output)
			}
		})
	}
}

func TestAdoptSubprocessContracts(t *testing.T) {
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
		name          string
		file          *os.File
		env           []string
		ok            bool
		prevalidation bool
	}{
		{name: "exact success and usable copy", file: tcpFile, env: custodyEnv(tcp.Addr().String()), ok: true},
		{name: "missing descriptor", env: custodyEnv(tcp.Addr().String())},
		{name: "regular file", file: regular, env: custodyEnv(tcp.Addr().String())},
		{name: "Unix wrong family", file: unixFile, env: custodyEnv(tcp.Addr().String())},
		{name: "datagram wrong type", file: udpFile, env: custodyEnv(tcp.Addr().String())},
		{name: "bound but not listening", file: boundFile, env: custodyEnv("127.0.0.1:" + strconv.Itoa(boundPort))},
		{name: "connected stream", file: connectedFile, env: custodyEnv(connected.LocalAddr().String())},
		{name: "wrong address", file: wrongFile, env: custodyEnv(tcp.Addr().String())},
		{name: "marker empty", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_LISTENER_FD", ""), prevalidation: true},
		{name: "marker malformed", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_LISTENER_FD", "03"), prevalidation: true},
		{name: "address missing", file: tcpFile, env: removeEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_ADDR"), prevalidation: true},
		{name: "address empty", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_ADDR", ""), prevalidation: true},
		{name: "address malformed", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_ADDR", "localhost:80"), prevalidation: true},
		{name: "Vite missing", file: tcpFile, env: removeEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_VITE_URL"), prevalidation: true},
		{name: "Vite malformed", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_VITE_URL", "https://127.0.0.1:3000/x"), prevalidation: true},
		{name: "token missing", file: tcpFile, env: removeEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_READY_TOKEN"), prevalidation: true},
		{name: "token empty", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_READY_TOKEN", ""), prevalidation: true},
		{name: "token malformed", file: tcpFile, env: replaceEnv(custodyEnv(tcp.Addr().String()), "FRANK_DEV_READY_TOKEN", "not-a-token"), prevalidation: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAdoptProcess$")
			mode := "failure"
			if tc.ok {
				mode = "success"
			} else if tc.prevalidation {
				mode = "prevalidation"
			}
			cmd.Env = append(withoutCustodyEnv(os.Environ()), append(tc.env, "FRANK_ADOPT_HELPER="+mode)...)
			if tc.file != nil {
				cmd.ExtraFiles = []*os.File{tc.file}
			}
			output, runErr := cmd.CombinedOutput()
			if runErr != nil {
				t.Fatalf("run error=%v output=%q", runErr, output)
			}
		})
	}
}

func TestAdoptQueuedConnectionStillReturnsUsableListener(t *testing.T) {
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
	cmd := exec.Command(os.Args[0], "-test.run=^TestAdoptProcess$")
	cmd.Env = append(withoutCustodyEnv(os.Environ()), append(custodyEnv(listener.Addr().String()), "FRANK_ADOPT_HELPER=success")...)
	cmd.ExtraFiles = []*os.File{file}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("queued-connection adoption: %v: %q", err, output)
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
	if mode == "failure" || mode == "prevalidation" {
		if err == nil || !adopted || listener != nil {
			os.Exit(8)
		}
		statErr := syscall.Fstat(3, &syscall.Stat_t{})
		if mode == "prevalidation" && statErr != nil {
			os.Exit(9)
		}
		if mode == "failure" && statErr == nil {
			os.Exit(10)
		}
		if mode == "failure" && suppliedSocket != "" {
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
