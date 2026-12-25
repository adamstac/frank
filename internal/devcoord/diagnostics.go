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
	case errors.Is(err, exec.ErrNotFound):
		return name + " was not found on PATH"
	case errors.Is(err, exec.ErrDot):
		return name + " was found only through a relative PATH entry"
	default:
		return systemReason(err)
	}
}

func listenFailure(address string, err error) *Error {
	if errors.Is(err, syscall.EADDRINUSE) {
		return failure(codeAddressInUse, address+" is already in use", err)
	}
	return failure(codeAddressInUse, "cannot listen on "+address+": "+systemReason(err), err)
}

func checkProgram(path, pkg string) *Error {
	info, err := os.Stat(path)
	if err != nil {
		return failure(codeBuildFailed, "cannot read the built server: "+systemReason(err), err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return failure(codeBuildFailed, fmt.Sprintf("dev.server_package %q is not a program; it must be package main", pkg), nil)
	}
	return nil
}

const viteNotInstalled = "vite exited before it was ready, and Vite isn't in node_modules; install the project's packages first, for example with npm ci or npm install, in the folder whose package.json lists Vite"

const serverNotReady = "the server exited before it was ready; if it reports that the address is already in use, it must take its listener from devlistener.Adopt instead of opening the port itself"

func startupExit(ev event, o Options, serverReady, viteReady bool) *Error {
	result := eventError(ev)
	if ev.child.name == childServer && !serverReady {
		result.Message = serverNotReady
	}
	if ev.child.name == childVite && !viteReady && viteMissing(o.Config.Vite.Directory) {
		result.Message = viteNotInstalled
	}
	return result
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
			return "server build failed, because go was stopped by a signal: " + status.Signal().String()
		}
	}
	return "server build failed"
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
