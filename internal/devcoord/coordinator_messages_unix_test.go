//go:build darwin || linux

package devcoord

import (
	"context"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestRunExplainsAPrivateDirectoryItCannotMake(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		folders []string
		reason  string
	}{
		{"not a folder", []string{filepath.Join(root, "missing"), file}, "not a directory"},
		{"missing", []string{root, filepath.Join(root, "missing")}, "no such file or directory"},
		{"inside the project", []string{root}, "every temporary folder is inside the project root"},
	} {
		t.Run(test.name, func(t *testing.T) {

			o, _ := endingOptions(t)
			o.Root, o.Random, o.temporaryFolders = root, nil, test.folders
			assertOutcome(t, Run(context.Background(), o), codeBuildFailed, "cannot create private build directory: "+test.reason+"; set TMPDIR to a folder outside the project that you can write to")
			assertAddressesReusable(t, o.Config.ServerPort)
		})
	}
}

func TestRunNamesAPrivateDirectoryItCannotRemove(t *testing.T) {

	folder := filepath.Join(t.TempDir(), "cache\n")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeTools(t, map[string]string{"go": goBuilding(sleepingServer, "700")})
	prepare := func(t *testing.T) (Options, *string) {
		o, temp := endingOptions(t)
		o.temporaryFolders = []string{folder}
		o.removeAll = func(path string) error { return &fs.PathError{Op: "unlinkat", Path: path, Err: syscall.EACCES} }
		return o, temp
	}
	t.Run("after a failure", func(t *testing.T) {
		o, temp := prepare(t)
		ctx, cancel := context.WithCancel(context.Background())
		o.afterChildrenStarted = cancel
		err := Run(ctx, o)
		assertOutcome(t, err, codeStartFailed, "development startup was cancelled")
		if want := "cannot remove private build directory " + strconv.Quote(*temp) + ": permission denied; remove it yourself"; err.CleanupMessage != want {
			t.Errorf("cleanup=%q\n want=%q", err.CleanupMessage, want)
		}
	})
	t.Run("after a process that wouldn't end", func(t *testing.T) {
		o, temp := prepare(t)
		ctx, cancel := context.WithCancel(context.Background())
		o.afterChildrenStarted = cancel
		o.blockReapObservation = true
		o.cleanupHardBound = 1
		err := Run(ctx, o)
		assertOutcome(t, err, codeStartFailed, "development startup was cancelled")
		if want := cleanupFailed + "; private build directory " + strconv.Quote(*temp) + " was kept, because a process that uses it may still run; remove it once that has ended"; err.CleanupMessage != want {
			t.Errorf("cleanup=%q\n want=%q", err.CleanupMessage, want)
		}
	})
	t.Run("alone", func(t *testing.T) {
		var result *Error
		reportDirectory(&result, "cannot remove it", syscall.EACCES)
		assertOutcome(t, result, codeCleanupFailed, "cannot remove it")
	})
}

func TestRunDescribesAServerThatExits(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, message string }{
		{"before it was ready", "the server exited before it was ready (exit status 7); fix what its output reports, then start frank dev again; if it reports nothing, or an address already in use, it must serve on the listener from devlistener.Adopt, as in https://frankgo.dev/docs/development"},
		{"after it was ready, before Vite", "server exited (exit status 7); fix what its output reports, if anything, then start frank dev again"},
		{"after both were ready", "server exited (exit status 7); fix what its output reports, if anything, then start frank dev again"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			end := filepath.Join(t.TempDir(), "end")
			env := []string{"FRANK_END=" + end}
			if test.name == "before it was ready" {
				env = append(env, "FRANK_GATE="+end+".never")
			}
			f := outputSession(t, "", env...)
			signal := func() {
				if err := os.WriteFile(end, nil, 0o600); err != nil {
					t.Error(err)
				}
			}
			switch test.name {
			case "before it was ready":
				signal()
			case "after it was ready, before Vite":
				f.viteScript("exec /bin/sleep 300")
				f.closeAuthoritative = func(listener *net.TCPListener) error { signal(); return listener.Close() }
			}
			s := startSession(t, f.Options)
			if test.name == "after both were ready" {
				if err := waitReady(f.Stderr, s.done, readyLimit); err != nil {
					t.Fatal(err)
				}
				signal()
			}
			var err *Error
			select {
			case err = <-s.done:
			case <-time.After(readyLimit):
				t.Fatal("the session never ended")
			}
			assertOutcome(t, err, "server_exited", test.message)
			if err.Exit != 7 {
				t.Errorf("exit=%d", err.Exit)
			}
			f.assertNothingLeft(t, "server.pid")
		})
	}
}
