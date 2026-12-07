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
	startupLimit = 15 * time.Second
	buildLimit   = 30 * time.Second
	requestLimit = 500 * time.Millisecond
	pollInterval = 50 * time.Millisecond
	termGrace    = 750 * time.Millisecond
	killGrace    = 2 * time.Second
	maxBody      = 1 << 20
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
	now                  func() time.Time
	tempCreated          func(string)
	cleanupHardBound     time.Duration
	blockReapObservation bool
	buildReapHardBound   time.Duration
	blockBuildReap       bool
	closeTransfer        func(*os.File) error
	closeAuthoritative   func(*net.TCPListener) error
	beforeServerStart    func(string, *net.TCPListener)
	afterServerStart     func()
	beforeViteStart      func(<-chan event)
	probeDial            func(context.Context, string, string) (net.Conn, error)
	verifyBuiltIdentity  func(context.Context, string) *Error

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
	if o.now == nil {
		o.now = time.Now
	}
	if o.verifyBuiltIdentity == nil {
		o.verifyBuiltIdentity = verifyIdentity
	}
	addresses := []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(o.Config.ServerPort))}
	if o.Config.Vite != nil {
		addresses = append(addresses, net.JoinHostPort("127.0.0.1", strconv.Itoa(o.Config.Vite.Port)))
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: o.Config.ServerPort})
	if err != nil {
		return failure(codeAddressInUse, "configured development address is unavailable", err)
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
			return failure(codeAddressInUse, "configured development address is unavailable", err)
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
	temp, err := outsideTemp(o.Root)
	if err != nil {
		return failure(codeBuildFailed, "cannot create private build directory", err)
	}
	if o.tempCreated != nil {
		o.tempCreated(temp)
	}
	removeTemp := true
	defer func() {
		if !removeTemp {
			joinCleanup(&result, errors.New("private build directory retained because a direct child was not confirmed reaped"))
			return
		}
		if err := os.RemoveAll(temp); err != nil {
			if result == nil {
				result = failure(codeCleanupFailed, "cannot remove private build directory", err)
			} else {
				joinCleanup(&result, err)
			}
		}
	}()
	binary := filepath.Join(temp, "server")
	build := runBuild(parent, o.Root, binary, o.Config.ServerPackage, o.Stdout, o.Stderr, o)
	if build.err != nil {
		removeTemp = build.reaped
		return failure(codeBuildFailed, "server build failed", build.err)
	}
	if identityErr := o.verifyBuiltIdentity(parent, binary); identityErr != nil {
		return identityErr
	}
	events := make(chan event, 16)
	children := []*child{}
	transfer, err := listener.File()
	if err != nil {
		return failure(codeStartFailed, "server listener could not be transferred", err)
	}
	if o.beforeServerStart != nil {
		o.beforeServerStart(binary, listener)
	}
	server, err := start(childServer, binary, nil, o.Root, env, o.Stdout, o.Stderr, events, transfer)
	if err != nil {
		result = failure(codeStartFailed, "server could not start", err)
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
			result = eventError(ev)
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
		args := []string{"exec", "--", "vite", "--host", "127.0.0.1", "--port", strconv.Itoa(o.Config.Vite.Port), "--strictPort", "--base", base}
		name := "npm"
		if o.viteCommand != nil {
			name, args = o.viteCommand(o.Config.Vite.Port, base)
		}
		if o.beforeViteStart != nil {
			o.beforeViteStart(events)
		}
		vite, e := start(childVite, name, args, o.Config.Vite.Directory, viteEnv, o.Stdout, o.Stderr, events)
		if e != nil {
			if ev, ok := bufferedOutcome(events); ok {
				result = eventError(ev)
				result.Cause = errors.Join(result.Cause, fmt.Errorf("start Vite: %w", e))
			} else if parent.Err() != nil {
				result = failure(codeStartFailed, "development startup was cancelled", errors.Join(parent.Err(), fmt.Errorf("start Vite: %w", e)))
			} else {
				result = failure(codeStartFailed, "Vite could not start", e)
			}
			removeTemp = cleanup(children, events, &result, o)
			return result
		}
		children = append(children, vite)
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
	serverReady, viteReady := false, o.Config.Vite == nil
	for !serverReady || !viteReady {
		select {
		case ev := <-events:
			observe(ev)
			result = eventError(ev)
			removeTemp = cleanup(children, events, &result, o)
			return result
		case <-parent.Done():

			if ev, ok := bufferedOutcome(events); ok {
				result = eventError(ev)
			} else {
				result = failure(codeStartFailed, "development startup was cancelled", parent.Err())
			}
			removeTemp = cleanup(children, events, &result, o)
			return result
		case <-readyCtx.Done():
			if ev, ok := bufferedOutcome(events); ok {
				result = eventError(ev)
			} else if parent.Err() != nil {
				result = failure(codeStartFailed, "development startup was cancelled", parent.Err())
			} else {
				missing := "server"
				if serverReady {
					missing = "Vite"
				}
				result = failure(codeStartupTimeout, missing+" did not become ready", readyCtx.Err())
			}
			removeTemp = cleanup(children, events, &result, o)
			return result
		case service := <-readiness:
			if service == "server" {
				if ev, ok := bufferedOutcome(events); ok {
					result = eventError(ev)
					removeTemp = cleanup(children, events, &result, o)
					return result
				}
				listenerOpen = false
				closeErr := o.closeAuthoritative(listener)
				if ev, ok := bufferedOutcome(events); ok {
					result = eventError(ev)
				} else if parent.Err() != nil {
					result = failure(codeStartFailed, "development startup was cancelled", parent.Err())
				} else if !o.now().Before(startupDeadline) {
					result = failure(codeStartupTimeout, "startup deadline elapsed before readiness commit", context.DeadlineExceeded)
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
			serverReady = serverReady || service == "server"
			viteReady = viteReady || service == "vite"
		}
	}
	cancelReady()
	pollers.Wait()

	if ev, ok := bufferedOutcome(events); ok {
		result = eventError(ev)
		removeTemp = cleanup(children, events, &result, o)
		return result
	}
	if parent.Err() != nil {
		result = failure(codeStartFailed, "development startup was cancelled", parent.Err())
		removeTemp = cleanup(children, events, &result, o)
		return result
	}
	if !o.now().Before(startupDeadline) {
		result = failure(codeStartupTimeout, "startup deadline elapsed before readiness commit", context.DeadlineExceeded)
		removeTemp = cleanup(children, events, &result, o)
		return result
	}
	announcement := "frank: ready: server " + o.Config.ServerOrigin
	if viteURL != "" {
		announcement += "; vite " + viteURL
	}
	if _, err := o.Stderr.WriteString(announcement + "\n"); err != nil {
		result = failure(codeStreamFailed, "cannot write coordinator output", err)
		removeTemp = cleanup(children, events, &result, o)
		return result
	}
	for {
		select {
		case ev := <-events:
			observe(ev)
			result = eventError(ev)
		case <-parent.Done():
			if ev, ok := bufferedOutcome(events); ok {
				result = eventError(ev)
			}
		}
		break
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

func outsideTemp(root string) (string, error) {
	candidates := []string{}
	if cache, err := os.UserCacheDir(); err == nil {
		candidates = append(candidates, cache)
	}
	candidates = append(candidates, "/tmp", os.TempDir())
	for _, base := range candidates {
		abs, err := filepath.Abs(base)
		if err != nil {
			continue
		}
		canonicalBase, err := filepath.EvalSymlinks(abs)
		if err != nil || inside(root, canonicalBase) {
			continue
		}
		if err := os.MkdirAll(canonicalBase, 0o700); err != nil {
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
	}
	return "", errors.New("no temporary directory outside project root")
}
func inside(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}

type buildResult struct {
	err    error
	reaped bool
}

func runBuild(parent context.Context, dir, output, pkg string, stdout, stderr *os.File, o Options) buildResult {
	ctx, cancel := context.WithTimeout(parent, buildLimit)
	defer cancel()
	cmd := exec.Command("go", "build", "-o", output, pkg)
	cmd.Dir = dir
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return buildResult{err: err, reaped: true}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return buildResult{err: err, reaped: true}
	case <-ctx.Done():
		termErr := signalGroup(cmd.Process.Pid, false)
		t := time.NewTimer(termGrace)
		defer t.Stop()
		var waitErr error
		waited := false
		termWait := (<-chan error)(done)
		if o.blockBuildReap {
			termWait = nil
		}
		select {
		case err := <-termWait:
			waitErr, waited = err, true
		case <-t.C:
		}

		if waited {
			<-t.C
		}
		killErr := signalGroup(cmd.Process.Pid, true)
		if isGone(termErr) {
			termErr = nil
		}
		if isGone(killErr) {
			killErr = nil
		}
		if waited {
			return buildResult{err: errors.Join(ctx.Err(), waitErr, termErr, killErr), reaped: true}
		}
		hardBound := o.buildReapHardBound
		if hardBound == 0 {
			hardBound = killGrace
		}
		hard := time.NewTimer(hardBound)
		defer hard.Stop()
		wait := (<-chan error)(done)
		if o.blockBuildReap {
			wait = nil
		}
		select {
		case err := <-wait:
			return buildResult{err: errors.Join(ctx.Err(), err, termErr, killErr), reaped: true}
		case <-hard.C:
			return buildResult{err: errors.Join(ctx.Err(), errors.New("build reap exceeded hard bound"), termErr, killErr), reaped: false}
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
		if e := signalGroup(c.cmd.Process.Pid, false); e != nil && !isGone(e) {
			joinCleanup(primary, e)
		}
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
	for _, c := range children {
		if e := signalGroup(c.cmd.Process.Pid, true); e != nil && !isGone(e) {
			joinCleanup(primary, e)
		}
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
				break
			}
		}
		if all {
			return true
		}
		select {
		case ev := <-events:
			if !o.blockReapObservation {
				observe(ev)
			}
		case <-hard.C:
			joinCleanup(primary, errors.New("post-KILL reap/stream handling exceeded hard bound"))
			return false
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
