// Package devcoord owns the bounded Unix development-process lifecycle.
package devcoord

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"frankgo.dev/frank/internal/buildidentity"
	"frankgo.dev/frank/internal/devconfig"
)

const (
	startupLimit  = time.Minute
	startupNotice = 10 * time.Second
	buildLimit    = 5 * time.Minute
	buildNotice   = 10 * time.Second
	requestLimit  = 500 * time.Millisecond
	pollInterval  = 50 * time.Millisecond
	groupPoll     = 5 * time.Millisecond
	termGrace     = 750 * time.Millisecond
	killGrace     = 2 * time.Second
	maxBody       = 1 << 20
)

// Code identifies a stable coordinator outcome category.
type Code string

const (
	codeUnsupportedPlatform Code = "unsupported_platform"
	codeAddressInUse        Code = "address_in_use"
	codeRandomFailed        Code = "random_failed"
	codeBuildFailed         Code = "build_failed"
	codeStartFailed         Code = "start_failed"
	codeStartupTimeout      Code = "startup_timeout"
	codeStreamFailed        Code = "stream_failed"
	codeCleanupFailed       Code = "cleanup_failed"
	codeVersionUnavailable  Code = "version_unavailable"
	codeVersionMismatch     Code = "version_mismatch"
)

type childKind string

const (
	childServer childKind = "server"
	childVite   childKind = "vite"
)

type serviceKind string

const (
	serviceServer serviceKind = "server"
	serviceVite   serviceKind = "vite"
)

// Error is a stable coordinator failure suitable for command-level mapping.
type Error struct {
	// Code identifies the stable failure category.
	Code Code
	// Message is the safe primary diagnostic.
	Message string
	// Cause retains the internal wrapped cause and is not terminal-safe.
	Cause error
	// Exit is the command exit status.
	Exit int
	// CleanupMessage is a stable, safe secondary diagnostic. Cleanup causes
	// remain internal and are never suitable for terminal output.
	CleanupMessage string
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }
func (e *Error) Unwrap() error { return e.Cause }

// Options supplies validated development configuration and coordinator I/O.
type Options struct {
	Root           string
	Config         devconfig.Config
	Stdout, Stderr *os.File
	Random         io.Reader

	afterPreflight       func()
	afterChildrenStarted func()
	startupTimeout       time.Duration
	startupNotice        <-chan time.Time
	beforeOwnLine        func(string)
	removeAll            func(string) error
	temporaryFolders     []string
	now                  func() time.Time
	tempCreated          func(string)
	cleanupHardBound     time.Duration
	blockReapObservation bool
	buildReapHardBound   time.Duration
	buildTimeout         time.Duration
	buildNoticeAfter     time.Duration
	blockBuildReap       bool
	closeTransfer        func(*os.File) error
	closeAuthoritative   func(*net.TCPListener) error
	beforeServerStart    func(string, *net.TCPListener)
	afterServerStart     func()
	beforeViteStart      func(<-chan event)
	probeDial            func(context.Context, string, string) (net.Conn, error)
	verifyBuiltIdentity  func(context.Context, string) *Error
	signalGroup          func(int, bool) error

	viteCommand func(port int, base string) (string, []string)
}

// Run owns the bounded build, launch, readiness, supervision, and cleanup
// lifecycle until cancellation or a terminal child outcome.
func Run(parent context.Context, o Options) (result *Error) {
	if !platformSupported() {
		return failure(codeUnsupportedPlatform, "development coordination is unsupported on this platform", nil)
	}
	if o.Random == nil {
		o.Random = rand.Reader
	}
	if o.Stdout == nil {
		o.Stdout = os.Stdout
	}
	if o.Stderr == nil {
		o.Stderr = os.Stderr
	}
	if o.closeTransfer == nil {
		o.closeTransfer = (*os.File).Close
	}
	if o.closeAuthoritative == nil {
		o.closeAuthoritative = (*net.TCPListener).Close
	}
	if o.removeAll == nil {
		o.removeAll = os.RemoveAll
	}
	if o.now == nil {
		o.now = time.Now
	}
	if o.verifyBuiltIdentity == nil {
		o.verifyBuiltIdentity = verifyIdentity
	}
	if o.signalGroup == nil {
		o.signalGroup = signalGroup
	}
	addresses := []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(o.Config.ServerPort))}
	if o.Config.Vite != nil {
		addresses = append(addresses, net.JoinHostPort("127.0.0.1", strconv.Itoa(o.Config.Vite.Port)))
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: o.Config.ServerPort})
	if err != nil {
		return listenFailure(addresses[0], err)
	}
	listenerOpen := true
	defer func() {
		if listenerOpen {
			listenerOpen = false
			if err := o.closeAuthoritative(listener); err != nil && !errors.Is(err, net.ErrClosed) {
				joinCleanup(&result, fmt.Errorf("close authoritative server listener: %w", err))
			}
		}
	}()
	if o.Config.Vite != nil {
		l, err := net.Listen("tcp4", addresses[1])
		if err != nil {
			return listenFailure(addresses[1], err)
		}
		if err := l.Close(); err != nil {
			return failure(codeCleanupFailed, "cannot close Vite preflight listener", err)
		}
	}
	if o.afterPreflight != nil {
		o.afterPreflight()
	}
	token, err := randomText(o.Random, 32)
	if err != nil {
		return failure(codeRandomFailed, "cannot create launch identity", err)
	}
	baseID, err := randomText(o.Random, 16)
	if err != nil {
		return failure(codeRandomFailed, "cannot create launch identity", err)
	}
	base := "/_frank/dev/" + baseID + "/"
	viteURL := ""
	if o.Config.Vite != nil {
		viteURL = o.Config.Vite.Origin + strings.TrimSuffix(base, "/")
	}
	env := ownedEnv(os.Environ(), map[string]string{"FRANK_DEV_ADDR": addresses[0], "FRANK_DEV_LISTENER_FD": "3", "FRANK_DEV_VITE_URL": viteURL, "FRANK_DEV_READY_TOKEN": token})
	viteEnv := withoutEnv(env, "FRANK_DEV_LISTENER_FD")
	temp, err := outsideTemp(o.Root, o.temporaryFolders)
	if err != nil {
		return failure(codeBuildFailed, "cannot create private build directory: "+directoryReason(err), err)
	}
	if o.tempCreated != nil {
		o.tempCreated(temp)
	}
	removeTemp := true
	defer func() {
		if !removeTemp {
			reportDirectory(&result, fmt.Sprintf("private build directory %q was kept, because a process that uses it may still run", temp), errors.New("a child was not confirmed ended"))
			return
		}
		if err := o.removeAll(temp); err != nil {
			reportDirectory(&result, fmt.Sprintf("cannot remove private build directory %q: %s", temp, systemReason(err)), err)
		}
	}()
	lines, ended := make(chan ownLine, 3), make(chan struct{})
	defer close(ended)
	go writeOwnLines(o.Stderr, lines, ended, o.beforeOwnLine)
	binary := filepath.Join(temp, "server")
	build := runBuild(parent, binary, lines, o)
	if build.err != nil {
		removeTemp = build.ended
		return failure(codeBuildFailed, build.message, build.err)
	}
	if programErr := checkProgram(binary, o.Config.ServerPackage); programErr != nil {
		return programErr
	}
	if identityErr := o.verifyBuiltIdentity(parent, binary); identityErr != nil {
		if parent.Err() != nil {
			return failure(codeStartFailed, "development startup was cancelled", errors.Join(parent.Err(), identityErr))
		}
		return identityErr
	}
	events := make(chan event, 16)
	children := []*child{}
	transfer, err := listener.File()
	if err != nil {
		return failure(codeStartFailed, "server listener could not be transferred: "+systemReason(err), err)
	}
	if o.beforeServerStart != nil {
		o.beforeServerStart(binary, listener)
	}
	serverReady, viteReady := false, o.Config.Vite == nil
	server, err := start(childServer, binary, nil, o.Root, env, o.Stdout, o.Stderr, events, transfer)
	if err != nil {
		result = failure(codeStartFailed, "server could not start: "+startReason("server", err), err)
		if closeErr := o.closeTransfer(transfer); closeErr != nil {
			joinCleanup(&result, fmt.Errorf("close server listener transfer after start failure: %w", closeErr))
		}
		return result
	}
	if o.afterServerStart != nil {
		o.afterServerStart()
	}
	if closeErr := o.closeTransfer(transfer); closeErr != nil {
		if ev, ok := bufferedOutcome(events); ok {
			result = startupExit(ev, o, serverReady, viteReady)
			joinCleanup(&result, fmt.Errorf("close server listener transfer: %w", closeErr))
		} else if parent.Err() != nil {
			result = failure(codeStartFailed, "development startup was cancelled", parent.Err())
			joinCleanup(&result, fmt.Errorf("close server listener transfer: %w", closeErr))
		} else {
			result = failure(codeCleanupFailed, "server listener transfer could not be closed", closeErr)
		}
		removeTemp = cleanup([]*child{server}, events, &result, o)
		return result
	}
	children = append(children, server)
	startupTimeout := o.startupTimeout
	if startupTimeout == 0 {
		startupTimeout = startupLimit
	}
	startupDeadline := o.now().Add(startupTimeout)
	readyCtx, cancelReady := context.WithDeadline(parent, startupDeadline)
	readiness := make(chan serviceKind, 2)
	var pollers sync.WaitGroup
	defer func() { cancelReady(); pollers.Wait() }()
	pollers.Add(1)
	go func() {
		defer pollers.Done()
		pollReadiness(readyCtx, serviceServer, func(ctx context.Context) bool {
			return probeServerWithDial(ctx, o.Config.ServerOrigin+"/_frank/dev/ready", token, o.probeDial)
		}, readiness)
	}()
	if o.Config.Vite != nil {
		args := []string{"exec", "--no"}
		if viteMissing(o.Config.Vite.Directory) {

			args = append(args, "--offline", "--cache", filepath.Join(temp, "npm"))
		}
		args = append(args, "--", "vite", "--host", "127.0.0.1", "--port", strconv.Itoa(o.Config.Vite.Port), "--strictPort", "--base", base)
		name := "npm"
		if o.viteCommand != nil {
			name, args = o.viteCommand(o.Config.Vite.Port, base)
		}
		if o.beforeViteStart != nil {
			o.beforeViteStart(events)
		}
		viteOut, viteErr, copies, e := relayStreams(o.Stdout, o.Stderr)
		defer copies.finish()
		var vite *child
		if e == nil {
			vite, e = start(childVite, name, args, o.Config.Vite.Directory, viteEnv, viteOut, viteErr, events)
		}
		closeErr := copies.closeWriters()
		if e != nil {
			if ev, ok := bufferedOutcome(events); ok {
				result = startupExit(ev, o, serverReady, viteReady)
				result.Cause = errors.Join(result.Cause, fmt.Errorf("start Vite: %w", e))
			} else if parent.Err() != nil {
				result = failure(codeStartFailed, "development startup was cancelled", errors.Join(parent.Err(), fmt.Errorf("start Vite: %w", e)))
			} else {
				result = failure(codeStartFailed, "Vite could not start: "+startReason("npm", e), e)
			}
			if closeErr != nil {
				joinCleanup(&result, fmt.Errorf("close Vite output: %w", closeErr))
			}
			removeTemp = cleanup(children, events, &result, o)
			return result
		}
		children = append(children, vite)
		if closeErr != nil {
			result = failure(codeCleanupFailed, "Vite's output pipe could not be closed", closeErr)
			removeTemp = cleanup(children, events, &result, o)
			return result
		}
		pollers.Add(1)
		go func() {
			defer pollers.Done()
			pollReadiness(readyCtx, serviceVite, func(ctx context.Context) bool {
				return probeViteWithDial(ctx, o.Config.Vite.Origin+base+"@vite/client", base, o.probeDial)
			}, readiness)
		}()
	}
	if o.afterChildrenStarted != nil {
		o.afterChildrenStarted()
	}
	notice := o.startupNotice
	if notice == nil {
		timer := time.NewTimer(startupNotice)
		defer timer.Stop()
		notice = timer.C
	}
	for !serverReady || !viteReady {
		select {
		case ev := <-events:
			observe(ev)
			result = startupExit(ev, o, serverReady, viteReady)
			removeTemp = cleanup(children, events, &result, o)
			return result
		case <-parent.Done():

			if ev, ok := bufferedOutcome(events); ok {
				result = startupExit(ev, o, serverReady, viteReady)
			} else {
				result = failure(codeStartFailed, "development startup was cancelled", parent.Err())
			}
			removeTemp = cleanup(children, events, &result, o)
			return result
		case <-readyCtx.Done():
			if ev, ok := bufferedOutcome(events); ok {
				result = startupExit(ev, o, serverReady, viteReady)
			} else if parent.Err() != nil {
				result = failure(codeStartFailed, "development startup was cancelled", parent.Err())
			} else {
				message := unready(o.Config, serverReady, viteReady) + " did not become ready within 1 minute"
				if !serverReady {
					message += "; if the server isn't just slow, check that it serves on the listener from devlistener.Adopt and answers /_frank/dev/ready"
				}
				result = failure(codeStartupTimeout, message, readyCtx.Err())
			}
			removeTemp = cleanup(children, events, &result, o)
			return result
		case <-notice:
			lines <- ownLine{text: "frank: starting: still waiting for " + unready(o.Config, serverReady, viteReady) + "; startup may take up to 1 minute\n", until: readyCtx.Done()}
		case service := <-readiness:
			serverReady = serverReady || service == "server"
			viteReady = viteReady || service == "vite"
			if service == "server" {
				if ev, ok := bufferedOutcome(events); ok {
					result = startupExit(ev, o, serverReady, viteReady)
					removeTemp = cleanup(children, events, &result, o)
					return result
				}
				listenerOpen = false
				closeErr := o.closeAuthoritative(listener)
				if ev, ok := bufferedOutcome(events); ok {
					result = startupExit(ev, o, serverReady, viteReady)
				} else if parent.Err() != nil {
					result = failure(codeStartFailed, "development startup was cancelled", parent.Err())
				} else if !o.now().Before(startupDeadline) {
					result = failure(codeStartupTimeout, "startup took longer than 1 minute", context.DeadlineExceeded)
				} else if closeErr != nil {
					result = failure(codeCleanupFailed, "authoritative server listener could not be closed", closeErr)
				}
				if result != nil {
					if closeErr != nil && result.Code != codeCleanupFailed {
						joinCleanup(&result, fmt.Errorf("close authoritative server listener: %w", closeErr))
					}
					removeTemp = cleanup(children, events, &result, o)
					return result
				}
			}
		}
	}
	cancelReady()
	pollers.Wait()

	if ev, ok := bufferedOutcome(events); ok {
		result = startupExit(ev, o, serverReady, viteReady)
		removeTemp = cleanup(children, events, &result, o)
		return result
	}
	if parent.Err() != nil {
		result = failure(codeStartFailed, "development startup was cancelled", parent.Err())
		removeTemp = cleanup(children, events, &result, o)
		return result
	}
	if !o.now().Before(startupDeadline) {
		result = failure(codeStartupTimeout, "startup took longer than 1 minute", context.DeadlineExceeded)
		removeTemp = cleanup(children, events, &result, o)
		return result
	}
	announcement := "frank: ready: server " + o.Config.ServerOrigin
	if viteURL != "" {
		announcement += "; vite " + viteURL
	}
	announceFailed := make(chan error, 1)
	lines <- ownLine{text: announcement + "\n", failed: announceFailed}
	select {
	case err := <-announceFailed:
		result = failure(codeStreamFailed, "cannot write coordinator output", err)
	case ev := <-events:
		observe(ev)
		result = eventError(ev)
	case <-parent.Done():
		if ev, ok := bufferedOutcome(events); ok {
			result = eventError(ev)
		} else if len(announceFailed) > 0 {
			result = failure(codeStreamFailed, "cannot write coordinator output", <-announceFailed)
		}
	}
	removeTemp = cleanup(children, events, &result, o)
	return result
}

func verifyIdentity(ctx context.Context, path string) *Error {
	cliIdentity, _, cliErr := buildidentity.Running()
	targetIdentity, targetErr := buildidentity.ReadFile(ctx, path)
	return identityFailure(cliIdentity, cliErr, targetIdentity, targetErr)
}

func identityFailure(cliIdentity buildidentity.Identity, cliErr error, targetIdentity buildidentity.Identity, targetErr error) *Error {
	identityErr := buildidentity.Verify(cliIdentity, cliErr, targetIdentity, targetErr)
	if errors.Is(identityErr, buildidentity.ErrUnavailable) {
		return failure(codeVersionUnavailable, "Frank CLI and project module identities could not be verified", errors.Join(cliErr, targetErr))
	}
	if errors.Is(identityErr, buildidentity.ErrMismatch) {
		return failure(codeVersionMismatch, "Frank CLI and project module identities differ; use the project-pinned go tool frank", nil)
	}
	return nil
}

var errOnlyInside = errors.New("no temporary directory outside project root")

func outsideTemp(root string, candidates []string) (string, error) {
	if candidates == nil {
		if cache, err := os.UserCacheDir(); err == nil {
			candidates = append(candidates, cache)
		}
		candidates = append(candidates, "/tmp", os.TempDir())
	}
	refused := errOnlyInside
	for _, base := range candidates {
		abs, err := filepath.Abs(base)
		if err != nil {
			continue
		}
		canonicalBase, err := filepath.EvalSymlinks(abs)
		if err != nil {
			refused = err
			continue
		}
		if inside(root, canonicalBase) {
			continue
		}
		if err := os.MkdirAll(canonicalBase, 0o700); err != nil {
			refused = err
			continue
		}
		d, err := os.MkdirTemp(canonicalBase, "frank-dev-")
		if err == nil {
			created, resolveErr := filepath.EvalSymlinks(d)
			if resolveErr != nil || inside(root, created) {
				removeErr := os.RemoveAll(d)
				if resolveErr != nil {
					return "", errors.Join(fmt.Errorf("resolve private build directory: %w", resolveErr), removeErr)
				}
				if removeErr != nil {
					return "", fmt.Errorf("remove private build directory inside project root: %w", removeErr)
				}
				continue
			}
			if e := os.Chmod(d, 0o700); e != nil {
				return "", errors.Join(fmt.Errorf("chmod private build directory: %w", e), os.RemoveAll(d))
			}
			return created, nil
		}
		refused = err
	}
	return "", refused
}
func inside(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}

type buildResult struct {
	err     error
	message string
	ended   bool
}

func runBuild(parent context.Context, output string, lines chan<- ownLine, o Options) buildResult {
	pkg := o.Config.ServerPackage
	limit, noticeAfter := buildLimit, buildNotice
	if o.buildTimeout != 0 {
		limit = o.buildTimeout
	}
	if o.buildNoticeAfter != 0 {
		noticeAfter = o.buildNoticeAfter
	}
	ctx, cancel := context.WithTimeout(parent, limit)
	defer cancel()
	cmd := exec.Command("go", "build", "-o", output, pkg)
	cmd.Dir = o.Root

	private := filepath.Dir(output)
	cmd.Env = append(cmd.Environ(), "GOTMPDIR="+private, "TMPDIR="+private)
	cmd.Stdout = o.Stdout
	cmd.Stderr = o.Stderr
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return buildResult{err: err, message: "server build could not start: " + startReason("go", err), ended: true}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	notice := time.NewTimer(noticeAfter)
	defer notice.Stop()
	for {
		select {
		case err := <-done:
			if err == nil {
				return buildResult{ended: true}
			}

			hard, cancelHard := context.WithTimeout(context.Background(), killGrace)
			defer cancelHard()
			endErr := endGroup(hard, cmd.Process.Pid)
			return buildResult{err: errors.Join(err, endErr), message: buildFailure(err), ended: endErr == nil}
		case <-ctx.Done():
			result := stopBuild(cmd, done, ctx.Err(), o)
			result.message = "server build was interrupted"
			if parent.Err() == nil {
				result.message = fmt.Sprintf("server build took longer than %d minutes and was stopped; run go build -o /dev/null %q in the project root once, then start frank dev again", buildLimit/time.Minute, pkg)
			}
			return result
		case <-notice.C:
			if len(done) == 0 {
				lines <- ownLine{text: fmt.Sprintf("frank: building: the server build is still running and may take up to %d minutes\n", buildLimit/time.Minute), until: ctx.Done()}
			}
		}
	}
}

func stopBuild(cmd *exec.Cmd, done <-chan error, cause error, o Options) buildResult {

	_ = signalGroup(cmd.Process.Pid, false)

	time.Sleep(termGrace)
	bound := o.buildReapHardBound
	if bound == 0 {
		bound = killGrace
	}
	hard, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	endErr := endGroup(hard, cmd.Process.Pid)
	if o.blockBuildReap {
		done = nil
	}
	select {
	case err := <-done:
		return buildResult{err: errors.Join(cause, err, endErr), ended: endErr == nil}
	case <-hard.Done():
		return buildResult{err: errors.Join(cause, errors.New("build reap exceeded hard bound"), endErr)}
	}
}

func endGroup(ctx context.Context, pid int) error {
	poll := time.NewTicker(groupPoll)
	defer poll.Stop()
	for {
		err := signalGroup(pid, true)
		if groupEnded(pid, err) {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(errors.New("build process group outlived its hard bound"), err)
		case <-poll.C:
		}
	}
}

type event struct {
	child *child
	err   error
}
type child struct {
	name   childKind
	cmd    *exec.Cmd
	reaped bool
}

func start(label childKind, name string, args []string, dir string, env []string, stdout, stderr *os.File, events chan<- event, extraFiles ...*os.File) (*child, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = env
	configureProcessGroup(cmd)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.ExtraFiles = extraFiles
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &child{name: label, cmd: cmd}
	go func() { events <- event{child: c, err: cmd.Wait()} }()
	return c, nil
}

func bufferedOutcome(events <-chan event) (event, bool) {
	select {
	case ev := <-events:
		observe(ev)
		return ev, true
	default:
		return event{}, false
	}
}

func observe(ev event) {
	ev.child.reaped = true
}

func cleanup(children []*child, events <-chan event, primary **Error, o Options) bool {

	for _, c := range children {
		_ = o.signalGroup(c.cmd.Process.Pid, false)
	}
	grace := time.NewTimer(termGrace)
graceLoop:
	for {
		select {
		case ev := <-events:
			if !o.blockReapObservation {
				observe(ev)
			}
		case <-grace.C:
			break graceLoop
		}
	}

	refused := map[*child]error{}
	for _, c := range children {
		if e := o.signalGroup(c.cmd.Process.Pid, true); e != nil && !isGone(e) {
			refused[c] = e
		}
	}
	var again <-chan time.Time
	if len(refused) > 0 {
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		again = ticker.C
	}
	hardBound := o.cleanupHardBound
	if hardBound == 0 {
		hardBound = killGrace
	}
	hard := time.NewTimer(hardBound)
	defer hard.Stop()
	for {
		all := true
		for _, c := range children {
			if !c.reaped {
				all = false
			} else if refused[c] != nil {
				if e := o.signalGroup(c.cmd.Process.Pid, true); e == nil || isGone(e) {
					delete(refused, c)
				}
			}
		}
		if all && len(refused) == 0 {
			return true
		}
		select {
		case ev := <-events:
			if !o.blockReapObservation {
				observe(ev)
			}
		case <-again:
		case <-hard.C:
			for _, c := range children {
				if e := refused[c]; e != nil {
					joinCleanup(primary, e)
				}
			}
			if !all {
				joinCleanup(primary, errors.New("post-KILL reap/stream handling exceeded hard bound"))
			}
			return all
		}
	}
}
func joinCleanup(primary **Error, err error) {
	if *primary == nil {
		*primary = failure(codeCleanupFailed, "development process cleanup failed", err)
	} else {
		(*primary).Cause = errors.Join((*primary).Cause, err)
		(*primary).CleanupMessage = "development process cleanup failed"
	}
}

func reportDirectory(primary **Error, message string, err error) {
	if *primary == nil {
		*primary = failure(codeCleanupFailed, message, err)
		return
	}
	earlier := (*primary).CleanupMessage
	joinCleanup(primary, err)
	if earlier != "" {
		message = earlier + "; " + message
	}
	(*primary).CleanupMessage = message
}
func eventError(ev event) *Error {
	code := Code(string(ev.child.name) + "_exited")
	exit := 1
	var ee *exec.ExitError
	if errors.As(ev.err, &ee) && ee.ExitCode() > 0 {
		exit = ee.ExitCode()
	}
	return &Error{Code: code, Message: string(ev.child.name) + " exited", Cause: ev.err, Exit: exit}
}
func failure(code Code, message string, cause error) *Error {
	return &Error{Code: code, Message: message, Cause: cause, Exit: 1}
}
func randomText(r io.Reader, n int) (string, error) {
	b := make([]byte, n)
	if _, e := io.ReadFull(r, b); e != nil {
		return "", e
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
func ownedEnv(parent []string, owned map[string]string) []string {
	out := make([]string, 0, len(parent)+4)
	for _, v := range parent {
		k, _, _ := strings.Cut(v, "=")
		if _, ok := owned[k]; !ok {
			out = append(out, v)
		}
	}
	for _, k := range []string{"FRANK_DEV_ADDR", "FRANK_DEV_LISTENER_FD", "FRANK_DEV_VITE_URL", "FRANK_DEV_READY_TOKEN"} {
		out = append(out, k+"="+owned[k])
	}
	return out
}

func withoutEnv(env []string, key string) []string {
	out := make([]string, 0, len(env))
	for _, value := range env {
		name, _, _ := strings.Cut(value, "=")
		if name != key {
			out = append(out, value)
		}
	}
	return out
}

func client(dial func(context.Context, string, string) (net.Conn, error)) *http.Client {
	client := &http.Client{Timeout: requestLimit, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if dial != nil {
		client.Transport = &http.Transport{DialContext: dial, DisableKeepAlives: true}
	}
	return client
}
func probeServer(ctx context.Context, url, token string) bool {
	return probeServerWithDial(ctx, url, token, nil)
}
func probeServerWithDial(ctx context.Context, url, token string, dial func(context.Context, string, string) (net.Conn, error)) bool {
	req, requestErr := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if requestErr != nil {
		return false
	}
	r, e := client(dial).Do(req)
	if e != nil {
		return false
	}
	if r.StatusCode != 200 || r.Header.Get("Content-Type") != "application/octet-stream" || r.ContentLength > int64(len(token)) {
		if closeErr := r.Body.Close(); closeErr != nil {
			return false
		}
		return false
	}
	b, e := io.ReadAll(io.LimitReader(r.Body, int64(len(token)+1)))
	closeErr := r.Body.Close()
	return e == nil && closeErr == nil && string(b) == token
}
func probeVite(ctx context.Context, url, base string) bool {
	return probeViteWithDial(ctx, url, base, nil)
}
func probeViteWithDial(ctx context.Context, url, base string, dial func(context.Context, string, string) (net.Conn, error)) bool {
	req, requestErr := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if requestErr != nil {
		return false
	}
	r, e := client(dial).Do(req)
	if e != nil {
		return false
	}
	mediaType, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.StatusCode != 200 || mediaErr != nil || (mediaType != "application/javascript" && mediaType != "text/javascript" && mediaType != "application/ecmascript" && mediaType != "text/ecmascript") || r.ContentLength > maxBody {
		if closeErr := r.Body.Close(); closeErr != nil {
			return false
		}
		return false
	}
	b, e := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	closeErr := r.Body.Close()
	body := string(b)
	return e == nil && closeErr == nil && len(b) > 0 && len(b) <= maxBody && strings.Contains(body, fmt.Sprintf("%q", base)) && strings.Contains(body, "createHotContext") && strings.Contains(body, "vite-hmr")
}

func pollReadiness(ctx context.Context, service serviceKind, probe func(context.Context) bool, ready chan<- serviceKind) {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		if probe(ctx) {
			select {
			case ready <- service:
			case <-ctx.Done():
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
