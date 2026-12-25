//go:build darwin || linux

package devlistener_test

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"frankgo.dev/frank/devlistener"
)

const withoutExitSleep = "GORACE=atexit_sleep_ms=0"

func TestAdoptedDescriptorProcess(t *testing.T) {
	address := os.Getenv("FRANK_DESCRIPTOR_HELPER")
	if address == "" {
		return
	}
	listener, adopted, err := devlistener.Adopt()
	if err != nil || !adopted {
		t.Fatalf("Adopt() = (%v, %v, %v)", listener, adopted, err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if open := descriptorsOn(port); len(open) != 1 {
		t.Fatalf("descriptors on the port after Adopt = %v, want only the listener", open)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if open := descriptorsOn(port); len(open) != 0 {
		t.Fatalf("descriptors on the port after Close = %v", open)
	}
	again, err := net.Listen("tcp4", address)
	for deadline := time.Now().Add(30 * time.Second); errors.Is(err, syscall.EADDRINUSE) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
		again, err = net.Listen("tcp4", address)
	}
	if err != nil {
		t.Fatalf("the port is still taken after Close: %v", err)
	}
	if err := again.Close(); err != nil {
		t.Fatal(err)
	}
}

func descriptorsOn(port int) []int {
	var open []int
	for fd := 3; fd < 256; fd++ {
		address, err := syscall.Getsockname(fd)
		if inet, ok := address.(*syscall.SockaddrInet4); err == nil && ok && inet.Port == port {
			open = append(open, fd)
		}
	}
	return open
}

func TestAdoptLeavesOneDescriptor(t *testing.T) {
	t.Parallel()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	file, err := listener.File()
	if err != nil {
		t.Fatal(errors.Join(err, listener.Close()))
	}
	address := listener.Addr().String()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(errors.Join(err, file.Close(), listener.Close()))
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestAdoptedDescriptorProcess$", "-test.timeout=1m")
	const viteURL = "http://127.0.0.1:5173/_frank/dev/ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	cmd.Env = slices.Concat(withoutCustodyEnv(os.Environ()), replaceEnv(custodyEnv(address), "FRANK_DEV_VITE_URL", viteURL), []string{"FRANK_DESCRIPTOR_HELPER=" + address, withoutExitSleep})
	cmd.ExtraFiles = []*os.File{file}
	output, err := os.Create(t.TempDir() + "/output")
	if err != nil {
		t.Fatal(errors.Join(err, file.Close(), listener.Close()))
	}
	defer func() {
		if err := output.Close(); err != nil {
			t.Error(err)
		}
	}()
	cmd.Stdout, cmd.Stderr = output, output
	if err := errors.Join(cmd.Start(), file.Close(), listener.Close()); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		text, readErr := os.ReadFile(output.Name())
		t.Fatalf("%v\n%s%v", err, text, readErr)
	}
}

func TestAdoptRefusesSocketsOnTheRightPortOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		family  int
		address syscall.Sockaddr
	}{
		{"IPv6 socket on 127.0.0.1", syscall.AF_INET6, &syscall.SockaddrInet6{Addr: [16]byte{10: 0xff, 11: 0xff, 12: 127, 15: 1}}},
		{"127.0.0.2", syscall.AF_INET, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fd, err := syscall.Socket(tc.family, syscall.SOCK_STREAM, 0)
			if errors.Is(err, syscall.EAFNOSUPPORT) {
				t.Skip("this system has no IPv6 sockets")
			}
			if err != nil {
				t.Fatal(err)
			}
			syscall.CloseOnExec(fd)
			file := os.NewFile(uintptr(fd), "listener")
			t.Cleanup(func() {
				if err := file.Close(); err != nil {
					t.Error(err)
				}
			})
			if tc.family == syscall.AF_INET6 {
				if err := syscall.SetsockoptInt(fd, syscall.IPPROTO_IPV6, syscall.IPV6_V6ONLY, 0); err != nil {
					t.Fatal(err)
				}
			}
			err = syscall.Bind(fd, tc.address)
			if errors.Is(err, syscall.EADDRNOTAVAIL) {
				t.Skip("this system has one loopback address")
			}
			if err := errors.Join(err, syscall.Listen(fd, 1)); err != nil {
				t.Fatal(err)
			}
			bound, err := syscall.Getsockname(fd)
			if err != nil {
				t.Fatal(err)
			}
			port := 0
			switch address := bound.(type) {
			case *syscall.SockaddrInet4:
				port = address.Port
			case *syscall.SockaddrInet6:
				port = address.Port
			}
			env := custodyEnv("127.0.0.1:" + strconv.Itoa(port))
			if err := <-startAdoptProcess("failure", append(env, withoutExitSleep), file); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAdoptAcceptsOnlyTheExactMarker(t *testing.T) {
	t.Parallel()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	file, err := listener.File()
	if err != nil {
		t.Fatal(errors.Join(err, listener.Close()))
	}
	t.Cleanup(func() {
		if err := errors.Join(file.Close(), listener.Close()); err != nil {
			t.Error(err)
		}
	})
	results := map[string]<-chan error{}
	for _, marker := range []string{" 3", "3 ", "+3", "4"} {
		env := replaceEnv(custodyEnv(listener.Addr().String()), "FRANK_DEV_LISTENER_FD", marker)
		results[marker] = startAdoptProcess("failure", append(env, withoutExitSleep), file)
	}
	for marker, result := range results {
		if err := <-result; err != nil {
			t.Errorf("marker %q: %v", marker, err)
		}
	}
}
