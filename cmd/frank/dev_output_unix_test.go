//go:build darwin || linux

package main

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDevReportsThroughAPipeThatWasAlreadyNonBlocking(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "gate")
	t.Setenv("FRANK_COMMAND_GATE", gate)
	s := newDevSession(t)
	source := filepath.Join(s.root, "server", "main.go")
	server, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	exits := strings.Replace(string(server), `http.Serve(listener,mux)`, `go http.Serve(listener,mux); for { if _,err:=os.Stat(os.Getenv("FRANK_COMMAND_GATE")); err==nil { os.Exit(7) }; time.Sleep(10*time.Millisecond) }`, 1)
	exits = strings.Replace(exits, `"strconv";`, `"strconv";"time";`, 1)
	if err := os.WriteFile(source, []byte(exits), 0o600); err != nil {
		t.Fatal(err)
	}
	var ends [2]int
	if err := syscall.Pipe(ends[:]); err != nil {
		t.Fatal(err)
	}
	syscall.CloseOnExec(ends[0])
	syscall.CloseOnExec(ends[1])
	reader, writer := os.NewFile(uintptr(ends[0]), "reader"), os.NewFile(uintptr(ends[1]), "writer")
	defer func() { _ = errors.Join(reader.Close(), writer.Close()) }()

	if err := syscall.SetNonblock(ends[1], true); err != nil {
		t.Fatal(err)
	}
	s.command.Stdout, s.command.Stderr = writer, writer
	s.start(t)
	stderr := bufio.NewReader(reader)
	for line := ""; !strings.HasPrefix(line, "frank: ready:"); {
		if line, err = stderr.ReadString('\n'); err != nil {
			t.Fatalf("frank never said it was ready: stderr=%q: %v", line, err)
		}
	}
	for _, chunk := range [][]byte{bytes.Repeat([]byte("."), 4096), []byte(".")} {
		for err = nil; err == nil || errors.Is(err, syscall.EINTR); {
			_, err = syscall.Write(ends[1], chunk)
		}
		if !errors.Is(err, syscall.EAGAIN) {
			t.Fatalf("fill the pipe: %v", err)
		}
	}
	pid, err := s.appPID()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(writer.Close(), os.WriteFile(gate, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); !errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the application never ended")
		}
	}
	output := make(chan []byte, 1)
	go func() { data, _ := io.ReadAll(stderr); output <- data }()
	err = s.wait(t)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Errorf("frank ended with %v, want exit status 7", err)
	}
	if rest := strings.TrimLeft(strings.TrimSpace(string(<-output)), "."); rest != "frank: server_exited: server exited (exit status 7); fix what its output reports, if anything, then start frank dev again" {
		t.Errorf("stderr after the stall=%q", rest)
	}
	s.assertNothingLeft(t)
}
