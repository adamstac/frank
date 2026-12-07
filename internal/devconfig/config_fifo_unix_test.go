//go:build darwin || linux

package devconfig

import (
	"syscall"
	"testing"
	"time"
)

func TestLoadRejectsFIFOWithoutBlocking(t *testing.T) {
	root := project(t)
	name := root + "/frank.toml"
	if err := syscall.Mkfifo(name, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := Load(root)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO config accepted")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Load blocked opening FIFO")
	}
}
