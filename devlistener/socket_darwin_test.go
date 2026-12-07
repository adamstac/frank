//go:build darwin

package devlistener

import (
	"errors"
	"syscall"
	"testing"
)

func TestInspectAcceptedFDSerializesForkAndDescriptorOwnership(t *testing.T) {
	closeFailure := errors.New("close failed")
	for _, tc := range []struct {
		name      string
		acceptErr error
		closeErr  error
		wantErr   error
		wantOrder string
	}{
		{name: "accepted", wantOrder: "lock,accept,cloexec,close,unlock"},
		{name: "accepted close failure", closeErr: closeFailure, wantErr: closeFailure, wantOrder: "lock,accept,cloexec,close,unlock"},
		{name: "empty queue", acceptErr: syscall.EAGAIN, wantOrder: "lock,accept,unlock"},
		{name: "accept failure", acceptErr: syscall.EINVAL, wantErr: syscall.EINVAL, wantOrder: "lock,accept,unlock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			order := ""
			record := func(operation string) {
				if order != "" {
					order += ","
				}
				order += operation
			}
			operations := acceptOperations{
				lock:        func() { record("lock") },
				unlock:      func() { record("unlock") },
				accept:      func(fd int) (int, error) { record("accept"); return fd + 1, tc.acceptErr },
				closeOnExec: func(int) { record("cloexec") },
				close:       func(int) error { record("close"); return tc.closeErr },
			}
			err := inspectAcceptedFD(3, operations)
			if !errors.Is(err, tc.wantErr) || order != tc.wantOrder {
				t.Fatalf("error=%v order=%q; want error=%v order=%q", err, order, tc.wantErr, tc.wantOrder)
			}
		})
	}
}
