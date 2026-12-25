//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"frankgo.dev/frank/internal/buildidentity"
	"frankgo.dev/frank/internal/devcoord"
)

type devSession struct {
	command *exec.Cmd
	root    string
	pidFile string
	cache   string
	port    int
	ended   chan struct{}
	err     error
}

func newDevSession(t *testing.T) *devSession {
	t.Helper()
	root, pidFile, port := commandDevFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cli := filepath.Join(t.TempDir(), "frank")
	build := exec.CommandContext(ctx, "go", "build", "-mod=mod", "-o", cli, "frankgo.dev/frank/cmd/frank")
	build.Dir = root
	build.Env = append(os.Environ(), "GOPROXY=off", "GOWORK=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build project-pinned CLI: %v\n%s", err, output)
	}
	home := t.TempDir()
	cache := filepath.Join(home, "Library", "Caches")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(cli, "dev", "--project-root", root)
	command.Env = append(append(os.Environ(), "HOME="+home, "XDG_CACHE_HOME="+cache), goCaches(t)...)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	s := &devSession{command: command, root: root, pidFile: pidFile, cache: cache, port: port}
	return s
}

func (s *devSession) start(t *testing.T) {
	t.Helper()
	if err := s.command.Start(); err != nil {
		t.Fatal(err)
	}
	s.ended = make(chan struct{})
	go func() { defer close(s.ended); s.err = s.command.Wait() }()
	t.Cleanup(func() {
		_ = s.command.Process.Signal(os.Interrupt)
		select {
		case <-s.ended:
		case <-time.After(30 * time.Second):
			_ = s.command.Process.Kill()
			<-s.ended
		}
		if !t.Failed() {
			return
		}

		pid, err := s.appPID()
		if err != nil {
			return
		}
		program, err := exec.Command("/bin/ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
		if err == nil && strings.Contains(string(program), s.cache) {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})
}

func goCaches(t *testing.T) []string {
	t.Helper()
	paths, err := exec.Command("go", "env", "GOCACHE", "GOPATH").Output()
	if err != nil {
		t.Fatal(err)
	}
	goCache, goPath, _ := strings.Cut(strings.TrimSpace(string(paths)), "\n")
	return []string{"GOCACHE=" + goCache, "GOPATH=" + goPath}
}

func (s *devSession) appPID() (int, error) {
	data, err := os.ReadFile(s.pidFile)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(data)))
}

func (s *devSession) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-s.ended:
		return s.err
	case <-time.After(2 * time.Minute):
		t.Fatal("frank did not end")
		return nil
	}
}

func (s *devSession) assertNothingLeft(t *testing.T) {
	t.Helper()
	pid, err := s.appPID()
	if err != nil {
		t.Fatalf("the application never ran: %v", err)
	}
	if err := syscall.Kill(-pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the application is still running: %v", err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(s.port))
	if err != nil {
		t.Errorf("the port is still taken: %v", err)
	} else if err := listener.Close(); err != nil {
		t.Error(err)
	}
	if left, err := filepath.Glob(filepath.Join(s.cache, "frank-dev-*")); err != nil || len(left) != 0 {
		t.Errorf("private directories left: %v %v", left, err)
	}
}

func TestDevSignalsLeaveNothingBehind(t *testing.T) {
	for _, test := range []struct {
		name    string
		signals []syscall.Signal
	}{
		{"closed terminal", []syscall.Signal{syscall.SIGHUP}},
		{"quit", []syscall.Signal{syscall.SIGQUIT}},
		{"interrupt then closed terminal", []syscall.Signal{syscall.SIGINT, syscall.SIGHUP}},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := newDevSession(t)
			stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := stderr.Close(); err != nil {
					t.Error(err)
				}
			}()
			s.command.Stderr = stderr
			s.start(t)
			output := func() []byte {
				data, err := os.ReadFile(stderr.Name())
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			for deadline := time.Now().Add(6 * time.Minute); !bytes.Contains(output(), []byte("frank: ready:")); {
				if time.Now().After(deadline) {
					_ = s.command.Process.Signal(os.Interrupt)
					t.Fatalf("frank was never ready: %v: %s", s.wait(t), output())
				}
				time.Sleep(10 * time.Millisecond)
			}
			for _, sent := range test.signals {
				if err := s.command.Process.Signal(sent); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.wait(t); err != nil {
				t.Errorf("frank ended with %v: %s", err, output())
			}
			s.assertNothingLeft(t)
		})
	}
}

func TestDevClosedOutputPipeLeavesNothingBehind(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "gate")
	t.Setenv("FRANK_COMMAND_GATE", gate)
	s := newDevSession(t)

	source := filepath.Join(s.root, "server", "main.go")
	server, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	const adopt = "listener,adopted,err:="
	gated := strings.Replace(string(server), adopt, `for { if _,err:=os.Stat(os.Getenv("FRANK_COMMAND_GATE")); err==nil { break }; time.Sleep(10*time.Millisecond) }; `+adopt, 1)
	gated = strings.Replace(gated, `"strconv";`, `"strconv";"time";`, 1)
	if err := os.WriteFile(source, []byte(gated), 0o600); err != nil {
		t.Fatal(err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	s.command.Stderr = writer
	s.start(t)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(6 * time.Minute); ; {
		if _, err := s.appPID(); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = s.command.Process.Signal(os.Interrupt)
			t.Fatalf("the application never started: %v", s.wait(t))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := errors.Join(reader.Close(), os.WriteFile(gate, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	err = s.wait(t)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Errorf("frank ended with %v, want exit status 1", err)
	}
	s.assertNothingLeft(t)
}

func TestDevKeepsHangupIgnoredUnderNohup(t *testing.T) {
	root, _, _ := commandDevFixture(t)
	run := func() (ignored bool) {
		var stdout, stderr bytes.Buffer
		if exit := runDev(context.Background(), []string{"--project-root", root}, &stdout, &stderr, dependencies{development: func(context.Context, devcoord.Options) *devcoord.Error {
			ignored = signal.Ignored(syscall.SIGHUP)
			return nil
		}}); exit != 0 {
			t.Fatalf("exit=%d stderr=%q", exit, stderr.String())
		}
		return ignored
	}

	const ignore = "FRANK_TEST_IGNORE_HANGUP"
	if os.Getenv(ignore) != "" {
		signal.Ignore(syscall.SIGHUP)
		if !run() {
			t.Error("SIGHUP is no longer ignored")
		}
		return
	}
	if run() {
		t.Error("SIGHUP is ignored in an ordinary session")
	}
	command := exec.Command(os.Args[0], "-test.run=^TestDevKeepsHangupIgnoredUnderNohup$")
	command.Env = append(os.Environ(), ignore+"=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Errorf("under nohup: %v\n%s", err, output)
	}
}

func TestDevNamesAMissingConfig(t *testing.T) {
	var stdout, stderr bytes.Buffer
	exit := runDev(context.Background(), []string{"--project-root", t.TempDir()}, &stdout, &stderr, dependencies{startedAs: "frank"})
	if want := "frank: invalid_config: no frank.toml was found in the project root\n  run \"frank help dev\" to see what to put there\n  if yours is somewhere else, pass its folder to --project-root\n"; exit != 1 || stderr.String() != want {
		t.Fatalf("exit=%d stderr=%q", exit, stderr.String())
	}
}

func TestDevUsageShowsAnExample(t *testing.T) {
	const required = "--project-root is required"
	const only = "dev takes only --project-root and one folder, as two separate arguments"
	project := t.TempDir()
	t.Chdir(project)
	starts := map[string]string{"frank": "frank", "/bin/frank": "go run frankgo.dev/frank/cmd/frank@latest"}
	for _, test := range []struct {
		args []string
		want string
	}{
		{nil, required},
		{[]string{"--project-root"}, required},
		{[]string{"--project-root", ""}, required},
		{[]string{"--project-root="}, required},
		{[]string{"--project-root=."}, only},
		{[]string{"."}, only},
		{[]string{"--unknown", "."}, only},
		{[]string{"--project-root", ".", "extra"}, only},
		{[]string{"--project-root", ".", "--project-root", "."}, only},
	} {
		t.Run(strings.Join(test.args, " "), func(t *testing.T) {
			for startedAs, start := range starts {
				var stdout, stderr bytes.Buffer
				exit := runDev(context.Background(), test.args, &stdout, &stderr, dependencies{startedAs: startedAs})
				if want := "frank: usage: " + test.want + "\n  example: " + start + " dev --project-root .\n"; exit != 2 || stdout.Len() != 0 || stderr.String() != want {
					t.Fatalf("exit=%d stdout=%q stderr=%q\n want=%q", exit, stdout.String(), stderr.String(), want)
				}
			}
		})
	}
}

func TestDevExplainsAVersionProblem(t *testing.T) {
	withoutFrank := filepath.Join(t.TempDir(), "server")
	if err := os.WriteFile(withoutFrank, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	project := buildidentity.Identity{Path: frankModule, Version: "v0.2.0", Sum: "h1:a"}
	replaced := project
	replaced.ReplacementPresent, replaced.ReplacementPath = true, "/private/secret"
	const tool = "tool frankgo.dev/frank/cmd/frank\n"
	const differ = "version_mismatch: Frank CLI version v0 and project version v0.2.0 differ\n"
	for _, test := range []struct {
		name, goMod string
		project     buildidentity.Identity
		cliErr      error
		projectErr  error
		want        string
	}{
		{"published", "", project, nil, nil, differ + "  run the project's own version instead:\n    go run frankgo.dev/frank/cmd/frank@v0.2.0 dev --project-root ..\n"},
		{"replaced, with a tool", tool, replaced, nil, nil, differ + "  run the project's own version instead:\n    go -C .. tool frank dev --project-root .\n"},
		{"replaced, without a tool", "", replaced, nil, nil, differ + "  first add frank to the project's go.mod as a tool:\n    go -C .. get -tool frankgo.dev/frank/cmd/frank@v0.2.0\n  then run it:\n    go -C .. tool frank dev --project-root .\n"},
		{"a frank without a version", "", project, buildidentity.ErrUnavailable, nil, "version_unavailable: Frank CLI and project module identities could not be verified\n  this frank was built without its version\n  run the project's own version instead:\n    go run frankgo.dev/frank/cmd/frank@v0.2.0 dev --project-root ..\n"},
		{"a server without Frank", "", project, nil, buildidentity.ErrUnavailable, "version_unavailable: dev.server_package \"./server\" doesn't use Frank; it must be the program that serves your app\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, _, _ := commandDevFixture(t)
			writeProjectFile(t, root, "go.mod", "module example.com/shop\n"+test.goMod)
			t.Chdir(filepath.Join(root, "server"))
			deps := testDependencies(nil)
			running := deps.runningIdentity
			deps.runningIdentity = func() (buildidentity.Identity, buildidentity.Source, error) {
				identity, source, _ := running()
				return identity, source, test.cliErr
			}
			deps.readArtifactIdentity = func(context.Context, string) (buildidentity.Identity, error) {
				return test.project, test.projectErr
			}
			deps.development = func(ctx context.Context, options devcoord.Options) *devcoord.Error {
				binary := filepath.Join(root, "missing")
				if test.projectErr != nil {
					binary = withoutFrank
				}
				err := options.VerifyIdentity(ctx, binary)
				if err != nil && test.projectErr != nil && !errors.Is(err, test.projectErr) {
					t.Errorf("cause=%v", err.Cause)
				}
				return err
			}
			var stdout, stderr bytes.Buffer
			exit := runDev(context.Background(), []string{"--project-root", ".."}, &stdout, &stderr, deps)
			if exit != 1 || stdout.Len() != 0 || stderr.String() != "frank: "+test.want {
				t.Errorf("exit=%d stdout=%q stderr=%q\n want=%q", exit, stdout.String(), stderr.String(), test.want)
			}
		})
	}
}
