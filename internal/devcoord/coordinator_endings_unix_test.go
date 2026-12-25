//go:build darwin || linux

package devcoord

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode"

	"frankgo.dev/frank/internal/devconfig"
)

const sleepingServer = "#!/bin/sh\nexec /bin/sleep 300\n"

func fakeTools(t *testing.T, scripts map[string]string) {
	t.Helper()
	bin := t.TempDir()
	for name, script := range scripts {
		standIn(t, bin, name, script)
	}
	t.Setenv("PATH", bin)
}

func goBuilding(program string, mode string) string {
	return "/bin/cat > \"$3\" <<'PROGRAM'\n" + program + "PROGRAM\n/bin/chmod " + mode + " \"$3\"\n"
}

func endingOptions(t *testing.T) (Options, *string) {
	t.Helper()
	o := fixtureOptions(t.TempDir(), freePort(t))
	o.Stdout, o.Stderr = outputFiles(t)
	temp := new(string)
	o.tempCreated = func(path string) { *temp = path }
	return o, temp
}

func withVite(t *testing.T, o *Options, directory string) {
	t.Helper()
	port := freePort(t)
	o.Config.Vite = &devconfig.Vite{Directory: directory, Origin: "http://127.0.0.1:" + strconv.Itoa(port), Port: port}
}

func assertOutcome(t *testing.T, err *Error, code Code, message string) {
	t.Helper()
	if err == nil || err.Code != code || err.Message != message {
		t.Fatalf("error=%#v\n want %s: %s", err, code, message)
	}
	if strings.IndexFunc(err.Message, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		t.Fatalf("message is not one printable line: %q", err.Message)
	}
}

func waitContent(t *testing.T, path, want string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), want) {
			return string(data)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never contained %q", path, want)
	return ""
}

func TestRunBuildLimitExplainsItself(t *testing.T) {
	fakeTools(t, map[string]string{"go": "exec /bin/sleep 300\n"})
	o, temp := endingOptions(t)
	o.buildTimeout = 50 * time.Millisecond
	err := Run(context.Background(), o)
	assertOutcome(t, err, codeBuildFailed, `server build took longer than 5 minutes and was stopped; run go build -o /dev/null "./server" in the project root once, then start frank dev again`)
	assertTempRemoved(t, *temp)
	assertAddressesReusable(t, o.Config.ServerPort)
}

func TestRunSaysOnceThatTheBuildIsStillRunning(t *testing.T) {
	finish := filepath.Join(t.TempDir(), "finish")
	t.Setenv("FRANK_FINISH", finish)
	fakeTools(t, map[string]string{"go": "while [ ! -e \"$FRANK_FINISH\" ]; do /bin/sleep 0.05; done\nexit 7\n"})
	o, _ := endingOptions(t)
	o.buildNoticeAfter = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := startRun(t, ctx, cancel, o)
	const want = "frank: building: the server build is still running and may take up to 5 minutes\n"
	waitContent(t, o.Stderr.Name(), want)
	if err := os.WriteFile(finish, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	assertOutcome(t, waitRunResult(t, done, "slow build"), codeBuildFailed, "server build failed; fix the errors that go printed, then start frank dev again")
	if output := waitContent(t, o.Stderr.Name(), want); output != want {
		t.Fatalf("stderr=%q", output)
	}
}

func TestRunSaysNothingMoreAboutACancelledBuild(t *testing.T) {
	fakeTools(t, map[string]string{"go": "exec /bin/sleep 300\n"})
	o, _ := endingOptions(t)
	ctx, cancel := context.WithCancel(context.Background())

	o.tempCreated = func(string) { cancel() }
	o.buildNoticeAfter = time.Millisecond
	assertOutcome(t, Run(ctx, o), codeBuildFailed, "server build was interrupted")
	if output, err := os.ReadFile(o.Stderr.Name()); err != nil || len(output) != 0 {
		t.Fatalf("stderr=%q: %v", output, err)
	}
}

func fillPipe(t *testing.T, pipe *os.File) {
	t.Helper()
	raw, err := pipe.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var writeErr error

	if err := raw.Write(func(fd uintptr) bool {
		for _, size := range []int{4096, 1} {
			chunk := bytes.Repeat([]byte("."), size)
			for writeErr = nil; writeErr == nil || errors.Is(writeErr, syscall.EINTR); {
				_, writeErr = syscall.Write(int(fd), chunk)
			}
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(writeErr, syscall.EAGAIN) {
		t.Fatalf("fill pipe: %v", writeErr)
	}
}

func TestRunStopsACancelledBuildWhileStderrIsStalled(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "go.pid")
	t.Setenv("FRANK_GO_PID", pidFile)
	fakeTools(t, map[string]string{"go": "echo $$ > \"$FRANK_GO_PID\"\nexec /bin/sleep 300\n"})
	o, temp := endingOptions(t)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	fillPipe(t, writer)
	o.Stderr = writer
	o.buildNoticeAfter = time.Millisecond
	noticing := make(chan struct{})
	o.beforeOwnLine = func(string) { close(noticing) }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { _ = writer.Close() })
	done := startRun(t, ctx, cancel, o)
	t.Cleanup(func() { _ = reader.Close() })
	pid := waitFilePID(t, pidFile)
	select {
	case <-noticing:
	case <-time.After(30 * time.Second):
		t.Fatal("the build notice was never due")
	}
	cancel()
	waitProcessReaped(t, pid)

	output := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(reader)
		output <- string(data)
	}()
	assertOutcome(t, waitRunResult(t, done, "stalled stderr"), codeBuildFailed, "server build was interrupted")
	assertTempRemoved(t, *temp)
	assertAddressesReusable(t, o.Config.ServerPort)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimLeft(<-output, "."); got != "frank: building: the server build is still running and may take up to 5 minutes\n" {
		t.Fatalf("stderr after the stall=%q", got)
	}
}

func TestRunInterruptedBuildLeavesNoWorkDirectory(t *testing.T) {
	record := filepath.Join(t.TempDir(), "work")
	t.Setenv("FRANK_WORK", record)
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("GOTMPDIR", "")

	fakeTools(t, map[string]string{"go": "build=\"${GOTMPDIR:-$TMPDIR}/go-build1\"\nlink=\"$TMPDIR/go-link-1\"\n/bin/mkdir \"$build\" \"$link\"\nprintf '%s\\n' \"$build\" \"$link\" > \"$FRANK_WORK\"\nexec /bin/sleep 300\n"})
	o, temp := endingOptions(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startRun(t, ctx, cancel, o)
	works := strings.Fields(waitContent(t, record, "go-link-1\n"))
	for _, work := range works {
		if _, err := os.Stat(work); err != nil {
			t.Errorf("work directory was not made: %v", err)
		}
	}
	cancel()
	assertOutcome(t, waitRunResult(t, done, "interrupted build"), codeBuildFailed, "server build was interrupted")
	for _, work := range works {
		if _, err := os.Stat(work); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("interrupted build left its work directory %s: %v", work, err)
		}
	}
	assertTempRemoved(t, *temp)
}

func TestRunOnlyTheBuildGetsThePrivateTemporaryDirectory(t *testing.T) {
	records := t.TempDir()
	t.Setenv("FRANK_RECORDS", records)
	goTemp, systemTemp := t.TempDir(), t.TempDir()
	t.Setenv("GOTMPDIR", goTemp)
	t.Setenv("TMPDIR", systemTemp)
	record := func(child string) string {
		return "printf '%s\\n' \"$GOTMPDIR\" \"$TMPDIR\" end > \"$FRANK_RECORDS/" + child + "\"\n"
	}
	fakeTools(t, map[string]string{
		"go": record("build") + goBuilding("#!/bin/sh\n"+record("server")+"exec /bin/sleep 300\n", "700"),

		"npm": record("vite") + "while [ ! -s \"$FRANK_RECORDS/server\" ]; do /bin/sleep 0.05; done\nexit 3\n",
	})
	o, temp := endingOptions(t)
	withVite(t, &o, o.Root)
	o.startupTimeout = time.Minute
	if err := Run(context.Background(), o); err == nil || err.Code != "vite_exited" {
		t.Fatalf("error=%#v", err)
	}
	original := goTemp + "\n" + systemTemp + "\nend\n"
	for child, want := range map[string]string{"build": *temp + "\n" + *temp + "\nend\n", "server": original, "vite": original} {
		if got := waitContent(t, filepath.Join(records, child), "end\n"); got != want {
			t.Errorf("%s GOTMPDIR and TMPDIR=%q, want %q", child, got, want)
		}
	}
	assertTempRemoved(t, *temp)
}

func TestRunCancelledWhileReadingIdentity(t *testing.T) {
	fakeTools(t, map[string]string{"go": goBuilding(sleepingServer, "700")})
	o, temp := endingOptions(t)
	ctx, cancel := context.WithCancel(context.Background())
	o.VerifyIdentity = func(ctx context.Context, path string) *Error {
		cancel()
		return failure("version_unavailable", "", nil)
	}
	assertOutcome(t, Run(ctx, o), codeStartFailed, "development startup was cancelled")
	assertTempRemoved(t, *temp)
}

func TestRunRejectsALibraryPackage(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "server"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"go.mod": "module fixture\n\ngo 1.25\n", "server/server.go": "package server\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	o, temp := endingOptions(t)
	o.Root = root
	assertOutcome(t, Run(context.Background(), o), codeBuildFailed, `dev.server_package "./server" is not a program; it must be package main`)
	assertTempRemoved(t, *temp)
}

func TestRunJudgesARefusedKillAfterReaping(t *testing.T) {
	fakeTools(t, map[string]string{"go": goBuilding(sleepingServer, "700")})
	for _, test := range []struct {
		name          string
		refusals      int
		neverReaped   bool
		bound         time.Duration
		wantKills     int
		wantReported  bool
		wantPermitted bool
	}{
		{name: "accepted", bound: time.Minute, wantKills: 1},
		{name: "refused once then gone", refusals: 1, bound: time.Minute, wantKills: 2},
		{name: "refused a few times then gone", refusals: 4, bound: time.Minute, wantKills: 5},
		{name: "survivor refuses until the bound", refusals: math.MaxInt, bound: 500 * time.Millisecond, wantKills: 2, wantReported: true, wantPermitted: true},
		{name: "refused and never reaped", refusals: math.MaxInt, neverReaped: true, bound: 20 * time.Millisecond, wantKills: 1, wantReported: true, wantPermitted: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			o, temp := endingOptions(t)
			ctx, cancel := context.WithCancel(context.Background())
			o.afterChildrenStarted = cancel
			o.blockReapObservation = test.neverReaped
			o.cleanupHardBound = test.bound
			kills := 0

			o.signalGroup = func(pid int, kill bool) error {
				err := signalGroup(pid, kill)
				if kill {
					kills++
				}
				if !kill || kills <= test.refusals {
					return syscall.EPERM
				}
				return err
			}
			err := Run(ctx, o)
			assertOutcome(t, err, codeStartFailed, "development startup was cancelled")
			survivor := test.wantReported && !test.neverReaped
			if kills < test.wantKills || kills > test.wantKills && !survivor {
				t.Errorf("KILL was sent %d times, want %d", kills, test.wantKills)
			}
			if reported := err.CleanupMessage != ""; reported != test.wantReported {
				t.Errorf("cleanup failure reported=%v, want %v: %v", reported, test.wantReported, err.Cause)
			}
			if got := errors.Is(err, syscall.EPERM); got != test.wantPermitted {
				t.Errorf("refusal kept as cause=%v, want %v: %v", got, test.wantPermitted, err.Cause)
			}
			if test.neverReaped {
				if err := os.RemoveAll(*temp); err != nil {
					t.Fatal(err)
				}
			}
			assertTempRemoved(t, *temp)
		})
	}
}

func TestRunNeverLetsNPMFetchVite(t *testing.T) {
	const missing = "Vite isn't in node_modules; install the project's packages, for example with npm ci or npm install, in the folder whose package.json lists Vite; if they are installed, check dev.vite.directory in frank.toml; if your app doesn't use Vite, remove [dev.vite]"

	for _, test := range []struct {
		name    string
		files   []string
		message string
	}{
		{"no package.json", nil, missing},
		{"lockfile beside package.json", []string{"project/web\n/package.json", "project/web\n/package-lock.json"}, missing},
		{"package.json and lockfile in the root", []string{"project/package.json", "project/package-lock.json", "project/web\n/package.json"}, missing},
		{"installed", []string{"project/web\n/node_modules/.bin/vite"}, "vite exited (exit status 3); fix what its output reports, if anything, then start frank dev again"},
		{"hoisted", []string{"project/node_modules/.bin/vite"}, "vite exited (exit status 3); fix what its output reports, if anything, then start frank dev again"},
		{"hoisted above the root", []string{"node_modules/.bin/vite"}, "vite exited (exit status 3); fix what its output reports, if anything, then start frank dev again"},
	} {
		t.Run(test.name, func(t *testing.T) {
			record := filepath.Join(t.TempDir(), "arguments")
			t.Setenv("FRANK_NPM", record)
			fakeTools(t, map[string]string{
				"go":  goBuilding(sleepingServer, "700"),
				"npm": "echo \"$@\" > \"$FRANK_NPM\"\nexit 3\n",
			})
			o, temp := endingOptions(t)
			above := o.Root
			o.Root = filepath.Join(above, "project")

			web := filepath.Join(o.Root, "web\n")
			if err := os.MkdirAll(web, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, file := range test.files {
				path := filepath.Join(above, file)
				if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, nil, 0o700)); err != nil {
					t.Fatal(err)
				}
			}
			withVite(t, &o, web)
			err := Run(context.Background(), o)
			assertOutcome(t, err, "vite_exited", test.message)
			if err.Exit != 3 {
				t.Errorf("exit=%d", err.Exit)
			}
			want := "exec --no "
			if test.message == missing {
				want += "--offline --cache " + filepath.Join(*temp, "npm") + " "
			}
			want += "-- vite --host 127.0.0.1 --port " + strconv.Itoa(o.Config.Vite.Port) + " --strictPort --base /_frank/dev/"
			if arguments := waitContent(t, record, "\n"); !strings.HasPrefix(arguments, want) {
				t.Errorf("npm arguments=%q, want %q", arguments, want)
			}
			assertTempRemoved(t, *temp)
		})
	}
}

func TestRunNamesTheAddressItCannotUse(t *testing.T) {
	for _, service := range []string{"server", "vite"} {
		t.Run(service, func(t *testing.T) {
			o, _ := endingOptions(t)
			withVite(t, &o, o.Root)
			port, setting := o.Config.ServerPort, "dev.server_origin"
			if service == "vite" {
				port, setting = o.Config.Vite.Port, "dev.vite.origin"
			}
			address := "127.0.0.1:" + strconv.Itoa(port)
			occupied, err := net.Listen("tcp4", address)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := occupied.Close(); err != nil {
					t.Error(err)
				}
			}()
			assertOutcome(t, Run(context.Background(), o), codeAddressInUse, address+" is already in use; stop the program that uses it, or give "+setting+" another port in frank.toml")
		})
	}
	denied := &net.OpError{Op: "listen", Err: os.NewSyscallError("bind", syscall.EACCES)}
	assertOutcome(t, listenFailure("dev.server_origin", "127.0.0.1:80", denied), codeAddressInUse, "cannot listen on 127.0.0.1:80: permission denied; a port below 1024 needs special rights, so use a higher one in frank.toml; a sandbox can block every port, so run frank dev outside it")
}

func TestRunNamesTheProgramItCannotStart(t *testing.T) {
	t.Run("go", func(t *testing.T) {
		fakeTools(t, nil)
		o, _ := endingOptions(t)
		assertOutcome(t, Run(context.Background(), o), codeBuildFailed, "server build could not start: go was not found on PATH; install it, or add its folder to PATH")
	})
	t.Run("npm", func(t *testing.T) {
		fakeTools(t, map[string]string{"go": goBuilding(sleepingServer, "700")})
		o, _ := endingOptions(t)
		withVite(t, &o, o.Root)
		assertOutcome(t, Run(context.Background(), o), codeStartFailed, "Vite could not start: npm was not found on PATH; install npm, which usually comes with Node.js, or add its folder to PATH")
	})
	t.Run("server", func(t *testing.T) {
		fakeTools(t, map[string]string{"go": goBuilding("not a program\n", "700")})
		o, _ := endingOptions(t)
		assertOutcome(t, Run(context.Background(), o), codeStartFailed, `server could not start: exec format error; go built it for another system, so run "unset GOOS GOARCH", or "go env -u GOOS GOARCH" if you set them with go env -w`)
	})
}

func TestRunNamesNoMissingViteAfterReady(t *testing.T) {
	trigger := filepath.Join(t.TempDir(), "exit")
	t.Setenv("FRANK_VITE_EXIT_TRIGGER", trigger)
	t.Setenv("FRANK_EXIT_CODE", "29")
	root := helperProject(t, `package main
import("net/http";"os")
func main(){ token:=os.Getenv("FRANK_DEV_READY_TOKEN"); http.HandleFunc("/_frank/dev/ready",func(w http.ResponseWriter,_ *http.Request){w.Header().Set("Content-Type","application/octet-stream");w.Write([]byte(token))}); http.ListenAndServe(os.Getenv("FRANK_DEV_ADDR"),nil) }
`)
	serverPort, vitePort := distinctPorts(t)
	o, _ := lifecycleOptions(t, root, serverPort, vitePort)
	o.startupTimeout = 0
	ctx, cancel := context.WithCancel(context.Background())
	done := startRun(t, ctx, cancel, o)
	if err := waitReady(o.Stderr, done, readyLimit); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trigger, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := waitRunResult(t, done, "Vite exit after ready")
	assertOutcome(t, err, "vite_exited", "vite exited (exit status 29); fix what its output reports, if anything, then start frank dev again")
	if err.Exit != 29 {
		t.Errorf("exit=%d", err.Exit)
	}
}
