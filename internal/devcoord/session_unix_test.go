//go:build darwin || linux

package devcoord

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"frankgo.dev/frank/devlistener"
	"frankgo.dev/frank/internal/devconfig"
)

const sessionLimit = 60 * time.Second

type childPlan struct {
	answer string
	end    string
	after  string
}

type childRecord struct {
	Dir  string
	Args []string
	Env  []string
}

func (r childRecord) lookup(name string) (string, bool) {
	for _, entry := range r.Env {
		if key, value, _ := strings.Cut(entry, "="); key == name {
			return value, true
		}
	}
	return "", false
}

type devSession struct {
	root, viteDir, files string
	serverPort, vitePort int
	options              Options
	temp                 string
	tempMode             os.FileMode
	cancel               context.CancelFunc
	done                 chan struct{}
	result               *Error
}

func runSessionsInOwnProcess(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	for _, name := range []string{"go", "npm"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n. ./"+name+".sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ports := make([]string, 100)
	for i := range ports {
		ports[i] = strconv.Itoa(freePort(t))
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^"+t.Name()+"$", "-test.timeout=5m")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FRANK_SESSION_PORTS="+strings.Join(ports, " "),
		"FRANK_DEV_ADDR=127.0.0.1:1",
		"FRANK_DEV_LISTENER_FD=9",
		"FRANK_DEV_VITE_URL=http://127.0.0.1:1/_frank/dev/stale",
		"FRANK_DEV_READY_TOKEN=stale",
		"DATABASE_URL=postgres://127.0.0.1/app?options=a=b",
		"EMPTY_SETTING=",
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

var sessionPortsTaken atomic.Int32

func sessionPorts(t *testing.T) (int, int) {
	t.Helper()
	reserved := strings.Fields(os.Getenv("FRANK_SESSION_PORTS"))
	if len(reserved) == 0 {
		return distinctPorts(t)
	}
	next := int(sessionPortsTaken.Add(2))
	if next > len(reserved) {
		t.Fatal("no reserved ports left")
	}
	server, serverErr := strconv.Atoi(reserved[next-2])
	vite, viteErr := strconv.Atoi(reserved[next-1])
	if err := errors.Join(serverErr, viteErr); err != nil {
		t.Fatal(err)
	}
	return server, vite
}

func newSession(t *testing.T, server, vite childPlan) *devSession {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &devSession{root: root, viteDir: filepath.Join(root, "web"), files: t.TempDir(), done: make(chan struct{})}

	bin := filepath.Join(s.viteDir, "node_modules", ".bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	s.write(t, filepath.Join(bin, "vite"), "")
	command := func(role string, plan childPlan) string {
		return fmt.Sprintf("exec env GORACE=atexit_sleep_ms=0 FRANK_SESSION_ROLE=%s 'FRANK_SESSION_FILES=%s' FRANK_SESSION_ANSWER=%s FRANK_SESSION_END=%s FRANK_SESSION_AFTER=%s '%s' '-test.run=^TestSessionChild$' -- \"$@\"\n",
			role, s.files, plan.answer, plan.end, plan.after, exe)
	}
	s.write(t, filepath.Join(s.files, "server.sh"), "#!/bin/sh\n"+command("server", server))
	s.write(t, filepath.Join(root, "go.sh"), fmt.Sprintf("printf '%%s\\n' \"$*\" >> '%s/builds'\ncp '%s/server.sh' \"$3\"\nchmod 700 \"$3\"\n", s.files, s.files))
	s.write(t, filepath.Join(s.viteDir, "npm.sh"), command("vite", vite))

	s.serverPort, s.vitePort = sessionPorts(t)
	s.options = fixtureOptions(root, s.serverPort)
	s.options.Config.Vite = &devconfig.Vite{Directory: s.viteDir, Origin: "http://127.0.0.1:" + strconv.Itoa(s.vitePort), Port: s.vitePort}
	s.options.Stdout, s.options.Stderr = outputFiles(t)
	s.options.startupTimeout = sessionLimit
	s.options.tempCreated = func(path string) {
		s.temp = path
		if info, err := os.Stat(path); err != nil {
			t.Errorf("inspect build folder: %v", err)
		} else {
			s.tempMode = info.Mode().Perm()
		}
	}
	return s
}

func (s *devSession) write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s *devSession) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go func() {
		defer close(s.done)
		s.result = Run(ctx, s.options)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-s.done:
		case <-time.After(sessionLimit):
			t.Error("Run did not stop after cancellation")
		}
	})
}

func (s *devSession) waitReady(t *testing.T) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	limit := time.After(sessionLimit)
	for !bytes.Contains(s.read(t, s.options.Stderr.Name()), []byte("frank: ready:")) {
		select {
		case <-s.done:
			t.Fatalf("Run ended before it was ready: %v; %s", s.result, s.output(t))
		case <-limit:
			t.Fatalf("not ready within %s; %s", sessionLimit, s.output(t))
		case <-ticker.C:
		}
	}
}

func (s *devSession) wait(t *testing.T) *Error {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(sessionLimit):
		t.Fatalf("Run did not end within %s; %s", sessionLimit, s.output(t))
	}
	return s.result
}

func (s *devSession) finish(t *testing.T) *Error {
	t.Helper()
	s.wait(t)
	if s.temp == "" {
		t.Error("no build folder was created")
	} else {
		if s.tempMode != 0o700 {
			t.Errorf("build folder mode = %o, want 700", s.tempMode)
		}
		if inside(s.root, s.temp) {
			t.Errorf("build folder %s is inside the project", s.temp)
		}
		assertTempRemoved(t, s.temp)
	}
	assertAddressesReusable(t, s.serverPort, s.vitePort)

	token := strings.Repeat("A", 43)
	if s.recorded("server") {
		token, _ = s.record(t, "server").lookup("FRANK_DEV_READY_TOKEN")
	}
	printed := s.output(t)
	if s.result != nil {
		printed += s.result.Error() + s.result.CleanupMessage
		if s.result.CleanupMessage != "" {
			t.Errorf("cleanup failed after %v: %v", s.result, s.result.Cause)
		}
	}
	if token == "" || strings.Contains(printed, token) {
		t.Errorf("token %q appears in %q", token, printed)
	}
	return s.result
}

func (s *devSession) read(t *testing.T, path string) []byte {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func (s *devSession) output(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("stdout %q, stderr %q", s.read(t, s.options.Stdout.Name()), s.read(t, s.options.Stderr.Name()))
}

func (s *devSession) recorded(role string) bool {
	_, err := os.Stat(filepath.Join(s.files, role+".json"))
	return err == nil
}

func (s *devSession) record(t *testing.T, role string) childRecord {
	t.Helper()
	var record childRecord
	if err := json.Unmarshal(s.read(t, filepath.Join(s.files, role+".json")), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func checkShutdownWork(t *testing.T, run func() *devSession, roles ...string) {
	t.Helper()
	for range 3 {
		s := run()
		if !slices.ContainsFunc(roles, func(role string) bool {
			_, err := os.Stat(filepath.Join(s.files, role+".finished"))
			return err != nil
		}) {
			return
		}
	}
	t.Errorf("%v could not finish their work after SIGTERM in three sessions", roles)
}

func (s *devSession) checkReadyLine(t *testing.T, origins ...string) {
	t.Helper()
	if output := s.read(t, s.options.Stdout.Name()); len(output) != 0 {
		t.Errorf("stdout = %q, want nothing", output)
	}
	output := string(s.read(t, s.options.Stderr.Name()))
	if !strings.HasPrefix(output, "frank: ready: ") || strings.Count(output, "\n") != 1 || !strings.HasSuffix(output, "\n") {
		t.Errorf("stderr = %q, want one ready line", output)
	}
	for _, origin := range origins {
		if !strings.Contains(output, origin) {
			t.Errorf("ready line %q does not name %s", output, origin)
		}
	}
}

func checkEnvironment(t *testing.T, role string, record childRecord, want map[string]string) {
	t.Helper()
	for name, value := range want {
		if got, present := record.lookup(name); !present || got != value {
			t.Errorf("%s %s = %q, present %v; want %q", role, name, got, present, value)
		}
	}
}

func waitForFile(path string) bool {
	deadline := time.Now().Add(sessionLimit)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func TestSessionChild(t *testing.T) {
	role := os.Getenv("FRANK_SESSION_ROLE")
	if role == "" {
		return
	}
	fail := func(status int, err error) {
		fmt.Fprintf(os.Stderr, "session %s: %v\n", role, err)
		os.Exit(status)
	}
	terminated := make(chan os.Signal, 1)
	signal.Notify(terminated, syscall.SIGTERM)

	args := os.Args[slices.Index(os.Args, "--")+1:]
	dir, err := os.Getwd()
	if err != nil {
		fail(101, err)
	}
	content, err := json.Marshal(childRecord{Dir: dir, Args: args, Env: os.Environ()})
	if err != nil {
		fail(102, err)
	}
	file := filepath.Join(os.Getenv("FRANK_SESSION_FILES"), role)
	if err := errors.Join(os.WriteFile(file+".tmp", content, 0o600), os.Rename(file+".tmp", file+".json")); err != nil {
		fail(103, err)
	}

	var listener net.Listener
	path, contentType, body := "/_frank/dev/ready", "application/octet-stream", os.Getenv("FRANK_DEV_READY_TOKEN")
	if role == "server" {
		var adopted bool
		if listener, adopted, err = devlistener.Adopt(); err == nil && !adopted {
			err = errors.New("no listener")
		}
	} else {
		value := func(name string) string { return args[slices.Index(args, name)+1] }
		port, portErr := strconv.Atoi(value("--port"))
		if portErr != nil {
			fail(104, portErr)
		}
		listener, err = netListen(port)
		for deadline := time.Now().Add(sessionLimit); errors.Is(err, syscall.EADDRINUSE) && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
			listener, err = netListen(port)
		}
		base := value("--base")
		path, contentType = base+"@vite/client", "text/javascript"
		body = fmt.Sprintf("const base = %q; createHotContext(base); const protocol = 'vite-hmr';", base)
	}
	if err != nil {
		fail(105, err)
	}

	mode := os.Getenv("FRANK_SESSION_ANSWER")
	var requests atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		if mode == "never" || mode == "late" && requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_, _ = io.WriteString(w, body)
	})
	served := make(chan error, 1)
	go func() { served <- http.Serve(listener, mux) }()

	ending := make(chan bool, 1)
	if end := os.Getenv("FRANK_SESSION_END"); end != "" {
		go func() {
			ending <- waitForFile(filepath.Join(os.Getenv("FRANK_SESSION_FILES"), os.Getenv("FRANK_SESSION_AFTER")))
		}()
	}
	select {
	case <-terminated:

		time.Sleep(50 * time.Millisecond)
		if err := os.WriteFile(file+".finished", nil, 0o600); err != nil {
			fail(106, err)
		}
		os.Exit(0)
	case <-ending:
		status, err := strconv.Atoi(os.Getenv("FRANK_SESSION_END"))
		if err == nil {
			os.Exit(status)
		}
		fail(107, errors.Join(syscall.Kill(os.Getpid(), syscall.SIGKILL), <-served))
	case err := <-served:
		fail(108, err)
	case <-time.After(2 * sessionLimit):
		fail(109, errors.New("abandoned"))
	}
}

func TestRunSessions(t *testing.T) {
	if os.Getenv("FRANK_SESSION_PORTS") == "" {
		t.Parallel()
		runSessionsInOwnProcess(t)
		return
	}
	before := os.Environ()
	untouched := map[string]string{"DATABASE_URL": os.Getenv("DATABASE_URL"), "EMPTY_SETTING": "", "PATH": os.Getenv("PATH")}

	var firstToken, secondToken string
	t.Run("endings", func(t *testing.T) {
		t.Run("server and Vite", func(t *testing.T) {
			t.Parallel()
			checkShutdownWork(t, func() *devSession {
				s := newSession(t, childPlan{answer: "late"}, childPlan{answer: "late"})
				s.options.Random = nil
				s.start(t)
				s.waitReady(t)
				s.cancel()
				if err := s.finish(t); err != nil {
					t.Fatalf("normal stop: %#v", err)
				}
				s.checkReadyLine(t, s.options.Config.ServerOrigin, s.options.Config.Vite.Origin)
				if got, want := string(s.read(t, filepath.Join(s.files, "builds"))), "build -o "+filepath.Join(s.temp, "server")+" ./server\n"; got != want {
					t.Errorf("builds = %q, want %q", got, want)
				}

				server, vite := s.record(t, "server"), s.record(t, "vite")
				if server.Dir != s.root || len(server.Args) != 0 {
					t.Errorf("server ran in %s with %q, want %s without arguments", server.Dir, server.Args, s.root)
				}
				token, _ := server.lookup("FRANK_DEV_READY_TOKEN")
				viteURL, _ := server.lookup("FRANK_DEV_VITE_URL")
				base := strings.TrimPrefix(viteURL, s.options.Config.Vite.Origin) + "/"
				owned := map[string]string{"FRANK_DEV_ADDR": "127.0.0.1:" + strconv.Itoa(s.serverPort), "FRANK_DEV_LISTENER_FD": "3"}
				checkEnvironment(t, "server", server, owned)
				checkEnvironment(t, "server", server, untouched)

				wantArgs := []string{"exec", "--no", "--", "vite", "--host", "127.0.0.1", "--port", strconv.Itoa(s.vitePort), "--strictPort", "--base", base}
				if vite.Dir != s.viteDir || !slices.Equal(vite.Args, wantArgs) {
					t.Errorf("npm ran in %s with %q, want %s with %q", vite.Dir, vite.Args, s.viteDir, wantArgs)
				}
				if fd, present := vite.lookup("FRANK_DEV_LISTENER_FD"); present {
					t.Errorf("Vite was told about listener %q", fd)
				}
				checkEnvironment(t, "Vite", vite, map[string]string{"FRANK_DEV_ADDR": owned["FRANK_DEV_ADDR"], "FRANK_DEV_VITE_URL": viteURL, "FRANK_DEV_READY_TOKEN": token})
				checkEnvironment(t, "Vite", vite, untouched)

				identifier := strings.TrimSuffix(strings.TrimPrefix(base, "/_frank/dev/"), "/")
				checkRandomText(t, "token", token, 32)
				checkRandomText(t, "Vite identifier", identifier, 16)
				if strings.Contains(token, identifier) {
					t.Errorf("Vite identifier %q is part of the token", identifier)
				}
				firstToken = token
				return s
			}, "server", "vite")
		})
		t.Run("server only", func(t *testing.T) {
			t.Parallel()
			s := newSession(t, childPlan{}, childPlan{})
			s.options.Config.Vite = nil
			s.options.Random = nil
			s.start(t)
			s.waitReady(t)
			s.cancel()
			if err := s.finish(t); err != nil {
				t.Fatalf("normal stop: %#v", err)
			}
			s.checkReadyLine(t, s.options.Config.ServerOrigin)
			server := s.record(t, "server")
			checkEnvironment(t, "server", server, map[string]string{"FRANK_DEV_VITE_URL": ""})
			if s.recorded("vite") {
				t.Error("npm ran without a Vite configuration")
			}
			secondToken, _ = server.lookup("FRANK_DEV_READY_TOKEN")
		})
		t.Run("child output", func(t *testing.T) {
			t.Parallel()
			s := newSession(t, childPlan{}, childPlan{})
			for name, path := range map[string]string{"server": filepath.Join(s.files, "server.sh"), "Vite": filepath.Join(s.viteDir, "npm.sh")} {
				s.write(t, path, "#!/bin/sh\necho "+name+" output\necho "+name+" warning >&2\n"+string(s.read(t, path)))
			}
			s.start(t)
			s.waitReady(t)
			s.cancel()
			if err := s.finish(t); err != nil {
				t.Fatalf("normal stop: %#v", err)
			}
			stdout := strings.Split(string(s.read(t, s.options.Stdout.Name())), "\n")
			slices.Sort(stdout)
			if want := []string{"", "Vite output", "server output"}; !slices.Equal(stdout, want) {
				t.Errorf("stdout lines = %q, want %q", stdout, want)
			}
			for _, warning := range []string{"server warning\n", "Vite warning\n"} {
				if stderr := string(s.read(t, s.options.Stderr.Name())); strings.Count(stderr, warning) != 1 {
					t.Errorf("stderr = %q, want %q once", stderr, warning)
				}
			}
		})
		t.Run("stopped during the build", func(t *testing.T) {
			t.Parallel()
			s := newSession(t, childPlan{}, childPlan{})
			building := filepath.Join(s.files, "building")
			s.write(t, filepath.Join(s.root, "go.sh"), ": > '"+building+"'\nexec sleep 60\n")
			s.start(t)
			if !waitForFile(building) {
				t.Fatal("the build did not start")
			}
			s.cancel()

			if err := s.finish(t); err == nil || err.Code != codeBuildFailed || !errors.Is(err.Cause, context.Canceled) {
				t.Fatalf("error = %#v, want a cancelled build", err)
			}
			if s.recorded("server") || s.recorded("vite") {
				t.Error("a child started after the build was stopped")
			}
		})
		t.Run("failed build", func(t *testing.T) {
			t.Parallel()
			s := newSession(t, childPlan{}, childPlan{})
			s.write(t, filepath.Join(s.root, "go.sh"), "printf 'out\\377'\nprintf 'main.go:3:1: broken\\n' >&2\nexit 2\n")
			s.start(t)
			if err := s.finish(t); err == nil || err.Code != codeBuildFailed || err.Exit != 1 {
				t.Fatalf("error = %#v", err)
			}
			if got := s.read(t, s.options.Stdout.Name()); string(got) != "out\xff" {
				t.Errorf("stdout = %q", got)
			}
			if got := s.read(t, s.options.Stderr.Name()); string(got) != "main.go:3:1: broken\n" {
				t.Errorf("stderr = %q", got)
			}
			if s.recorded("server") || s.recorded("vite") {
				t.Error("a child started after the build failed")
			}
		})
		for _, ending := range []struct {
			name, build string
			code        Code
		}{
			{"build folder remains after a failed build", "exit 1\n", codeBuildFailed},
			{"build folder remains after a normal stop", "", codeCleanupFailed},
		} {
			t.Run(ending.name, func(t *testing.T) {
				t.Parallel()
				if os.Geteuid() == 0 {
					t.Skip("root can remove any folder")
				}
				s := newSession(t, childPlan{}, childPlan{})
				if ending.build != "" {
					s.write(t, filepath.Join(s.root, "go.sh"), ending.build)
				}
				s.options.tempCreated = func(path string) {
					s.temp = path
					locked := filepath.Join(path, "locked")
					if err := errors.Join(os.MkdirAll(filepath.Join(locked, "file"), 0o700), os.Chmod(locked, 0o500)); err != nil {
						t.Errorf("lock build folder: %v", err)
					}
				}
				s.start(t)
				if ending.build == "" {
					s.waitReady(t)
					s.cancel()
				}
				err := s.wait(t)
				if removeErr := errors.Join(os.Chmod(filepath.Join(s.temp, "locked"), 0o700), os.RemoveAll(s.temp)); removeErr != nil {
					t.Error(removeErr)
				}
				if err == nil || err.Code != ending.code || err.Exit != 1 {
					t.Fatalf("error = %#v, want %s", err, ending.code)
				}
				if ending.code != codeCleanupFailed && err.CleanupMessage == "" {
					t.Error("the leftover folder was not reported")
				}
				assertAddressesReusable(t, s.serverPort, s.vitePort)
			})
		}
		t.Run("npm cannot start", func(t *testing.T) {
			t.Parallel()
			checkShutdownWork(t, func() *devSession {
				s := newSession(t, childPlan{answer: "never"}, childPlan{})
				s.options.Config.Vite.Directory = filepath.Join(s.root, "missing")
				s.options.beforeViteStart = func(<-chan event) { waitForFile(filepath.Join(s.files, "server.json")) }
				s.start(t)
				if err := s.finish(t); err == nil || err.Code != codeStartFailed || err.Exit != 1 {
					t.Fatalf("error = %#v", err)
				}
				return s
			}, "server")
		})
		t.Run("server never ready", func(t *testing.T) {
			t.Parallel()
			s := newSession(t, childPlan{answer: "never"}, childPlan{})
			s.options.startupTimeout = 300 * time.Millisecond
			s.start(t)
			checkStartupTimeout(t, s, "the server at")
		})
		t.Run("Vite never ready", func(t *testing.T) {
			t.Parallel()

			for window := 400 * time.Millisecond; ; window *= 4 {
				s := newSession(t, childPlan{}, childPlan{answer: "never"})
				s.options.startupTimeout = window
				s.options.afterServerStart = func() { waitForFile(filepath.Join(s.files, "server.json")) }
				s.start(t)
				if err := s.finish(t); err != nil && err.Code == codeStartupTimeout && !strings.HasPrefix(err.Message, "Vite ") && window < 20*time.Second {
					continue
				}
				checkStartupTimeout(t, s, "Vite at")
				return
			}
		})
		for _, tc := range []struct {
			name, role, end string
			ready           bool
		}{
			{"server exits 0 before ready", "server", "0", false},
			{"server is killed after ready", "server", "signal", true},
			{"Vite exits 0 before ready", "vite", "0", false},
			{"Vite is killed after ready", "vite", "signal", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				other := map[string]string{"server": "vite", "vite": "server"}[tc.role]
				ending := childPlan{answer: "never", end: tc.end, after: other + ".json"}
				if tc.ready {
					ending = childPlan{end: tc.end, after: "ready"}
				}
				plans := map[string]childPlan{tc.role: ending}
				checkShutdownWork(t, func() *devSession {
					s := newSession(t, plans["server"], plans["vite"])
					s.start(t)
					if tc.ready {
						s.waitReady(t)
						s.write(t, filepath.Join(s.files, "ready"), "")
					}
					err := s.finish(t)
					if err == nil || err.Code != Code(tc.role+"_exited") || err.Exit != 1 {
						t.Fatalf("error = %#v, want %s_exited with exit 1", err, tc.role)
					}
					if announced := bytes.Contains(s.read(t, s.options.Stderr.Name()), []byte("ready")); announced != tc.ready {
						t.Errorf("ready announced = %v, want %v", announced, tc.ready)
					}
					return s
				}, other)
			})
		}
	})

	if after := os.Environ(); !slices.Equal(before, after) {
		t.Error("Run changed its own environment")
	}
	if firstToken == secondToken {
		t.Errorf("two runs used the same token %q", firstToken)
	}
}

func checkRandomText(t *testing.T, name, value string, size int) {
	t.Helper()
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(decoded) < size {
		t.Errorf("%s %q holds %d bytes (%v), want at least %d", name, value, len(decoded), err, size)
	}
}

func checkStartupTimeout(t *testing.T, s *devSession, missing string) {
	t.Helper()
	err := s.finish(t)
	if err == nil || err.Code != codeStartupTimeout || err.Exit != 1 || !strings.HasPrefix(err.Message, missing+" ") {
		t.Fatalf("error = %#v, want a startup timeout naming %s", err, missing)
	}
	if output := s.read(t, s.options.Stderr.Name()); bytes.Contains(output, []byte("ready")) {
		t.Errorf("stderr = %q", output)
	}
}

func TestRunWithoutRandomDataStartsNothing(t *testing.T) {
	t.Parallel()
	for _, available := range []int{0, 31, 32, 47} {
		t.Run(strconv.Itoa(available)+" bytes", func(t *testing.T) {
			t.Parallel()
			s := newSession(t, childPlan{}, childPlan{})
			s.options.Random = bytes.NewReader(make([]byte, available))
			s.options.tempCreated = func(string) { t.Error("the build was prepared") }
			s.options.VerifyIdentity = func(context.Context, string) *Error {
				t.Error("the build ran")
				return failure("version_unavailable", "", nil)
			}
			if err := Run(context.Background(), s.options); err == nil || err.Code != codeRandomFailed || err.Exit != 1 {
				t.Fatalf("error = %#v", err)
			}
			assertAddressesReusable(t, s.serverPort, s.vitePort)
		})
	}
}

func TestChildOutcomeBecomesExitStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		script string
		want   int
		how    string
	}{
		{"exit 0", 1, "exit status 0"},
		{"exit 7", 7, "exit status 7"},
		{"kill -TERM $$", 1, "signal: terminated"},
		{"kill -KILL $$", 1, "signal: killed"},
	} {
		t.Run(tc.script, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), sessionLimit)
			defer cancel()
			outcome := exec.CommandContext(ctx, "/bin/sh", "-c", tc.script).Run()
			if ctx.Err() != nil {
				t.Fatal("the fixture did not end")
			}
			for _, kind := range []childKind{childServer, childVite} {
				got := eventError(event{child: &child{name: kind}, err: outcome})
				if got.Exit != tc.want || got.Code != Code(string(kind)+"_exited") {
					t.Errorf("%s ending with %v = %s, exit %d; want exit %d", kind, outcome, got.Code, got.Exit, tc.want)
				}
				if want := string(kind) + " exited (" + tc.how + "); fix what its output reports, if anything, then start frank dev again"; got.Message != want {
					t.Errorf("message=%q\n want=%q", got.Message, want)
				}
			}
		})
	}
}

func TestBuildFolderStaysOutsideTheProject(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"Library/Caches", ".cache", "tmp"} {
		if err := os.MkdirAll(filepath.Join(root, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", root)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, ".cache"))
	t.Setenv("TMPDIR", filepath.Join(root, "tmp"))
	folder, err := outsideTemp(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(folder); err != nil {
			t.Error(err)
		}
	})
	if strings.HasPrefix(folder, root) {
		t.Fatalf("build folder %s is inside the project %s", folder, root)
	}

	port := freePort(t)
	options := fixtureOptions("/", port)
	options.Stdout, options.Stderr = outputFiles(t)
	options.tempCreated = func(path string) { t.Errorf("build folder %s is inside the project", path) }
	if err := Run(context.Background(), options); err == nil || err.Code != codeBuildFailed || err.Exit != 1 {
		t.Fatalf("without an outside folder: %#v", err)
	}
	assertAddressesReusable(t, port)
}
