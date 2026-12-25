package devcoord

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"frankgo.dev/frank/internal/devconfig"
)

const systemFault = "; start frank dev again, and if that doesn't help, check your system's limits and permissions"

const cleanupFailed = "development process cleanup failed; check that the server and Vite have ended, and stop them if not"

const serverExample = "https://frankgo.dev/docs/development"

func systemReason(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno.Error()
	}
	return "unknown system error"
}

func directoryReason(err error) string {
	if errors.Is(err, errOnlyInside) {
		return "every temporary folder is inside the project root"
	}
	return systemReason(err)
}

func startReason(name string, err error) string {
	switch {
	case errors.Is(err, exec.ErrNotFound) && name == "npm":
		return "npm was not found on PATH; install npm, which usually comes with Node.js, or add its folder to PATH"
	case errors.Is(err, exec.ErrNotFound):
		return name + " was not found on PATH; install it, or add its folder to PATH"
	case errors.Is(err, exec.ErrDot):
		return name + " was found only through a relative PATH entry; make that entry an absolute path"
	case name == "server" && otherSystem(err):
		return systemReason(err) + `; go built it for another system, so run "unset GOOS GOARCH", or "go env -u GOOS GOARCH" if you set them with go env -w`
	default:
		return systemReason(err) + systemFault
	}
}

func listenFailure(setting, address string, err error) *Error {
	if errors.Is(err, syscall.EADDRINUSE) {
		return failure(codeAddressInUse, address+" is already in use; stop the program that uses it, or give "+setting+" another port in frank.toml", err)
	}
	return failure(codeAddressInUse, "cannot listen on "+address+": "+systemReason(err)+"; a port below 1024 needs special rights, so use a higher one in frank.toml; a sandbox can block every port, so run frank dev outside it", err)
}

func checkProgram(path, pkg string) *Error {
	info, err := os.Stat(path)
	if err != nil {
		return failure(codeBuildFailed, "cannot read the built server: "+systemReason(err)+systemFault, err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return failure(codeBuildFailed, fmt.Sprintf("dev.server_package %q is not a program; it must be package main", pkg), nil)
	}
	return nil
}

const viteNotInstalled = "Vite isn't in node_modules; install the project's packages, for example with npm ci or npm install, in the folder whose package.json lists Vite; if they are installed, check dev.vite.directory in frank.toml; if your app doesn't use Vite, remove [dev.vite]"

func startupExit(ev event, o Options, serverReady, viteReady bool) *Error {
	result := eventError(ev)
	if ev.child.name == childServer && !serverReady {
		result.Message = "the server exited before it was ready (" + ending(ev.err) + "); fix what its output reports, then start frank dev again; if it reports nothing, or an address already in use, it must serve on the listener from devlistener.Adopt, as in " + serverExample
	}
	if ev.child.name == childVite && !viteReady && viteMissing(o.Config.Vite.Directory) {
		result.Message = viteNotInstalled
	}
	return result
}

func ending(err error) string {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return "exit status 0"
	case errors.As(err, &exit):
		return exit.Error()
	default:
		return "exit status unknown"
	}
}

func viteMissing(directory string) bool {
	for {
		if _, err := os.Stat(filepath.Join(directory, "node_modules", ".bin", "vite")); !errors.Is(err, fs.ErrNotExist) {
			return false
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			return true
		}
		directory = parent
	}
}

func buildFailure(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return "server build failed, because go was stopped by a signal: " + status.Signal().String() + "; start frank dev again"
		}
	}
	return "server build failed; fix the errors that go printed, then start frank dev again"
}

func unready(config devconfig.Config, serverReady, viteReady bool) string {
	var names []string
	if !serverReady {
		names = append(names, "the server at "+config.ServerOrigin)
	}
	if !viteReady {
		names = append(names, "Vite at "+config.Vite.Origin)
	}
	return strings.Join(names, " and ")
}

func timeoutMessage(config devconfig.Config, serverReady, viteReady bool) string {
	message := unready(config, serverReady, viteReady) + " did not become ready within 1 minute"
	if !serverReady {
		message += "; if the server isn't just slow, it must serve on the listener from devlistener.Adopt and answer /_frank/dev/ready, as in " + serverExample
	}
	if !viteReady {
		message += "; if Vite isn't just slow, check in its config that server.https is off, that server.proxy doesn't cover every path, and that no plugin holds it up"
	}
	return message
}
