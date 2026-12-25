package main

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"

	"frankgo.dev/frank"
)

const maxChildDiagnostics = 5

const frankModule = "frankgo.dev/frank"

const goLocation = `([A-Za-z0-9_][A-Za-z0-9_.-]*\.go:[1-9][0-9]{0,8})`

var (
	childDiagnosticLine = regexp.MustCompile(`^` + goLocation + `: ([a-z_]+): `)
	firstUse            = regexp.MustCompile(` already (?:used|declared) at ` + goLocation + `$`)
)

var diagnosticCodes = []frank.DiagnosticCode{
	frank.DiagnosticNilMiddleware,
	frank.DiagnosticNilHandler,
	frank.DiagnosticInvalidMethod,
	frank.DiagnosticInvalidPattern,
	frank.DiagnosticInvalidState,
	frank.DiagnosticInvalidGroupPrefix,
	frank.DiagnosticDuplicateRoute,
	frank.DiagnosticDuplicateName,
	frank.DiagnosticRouteConflict,
}

func buildFailureHint(ctx context.Context, request graphRequest, help string, build processResult) string {
	if !hasGoPackage(filepath.Join(request.root, filepath.FromSlash(request.entrypoint))) {
		return fmt.Sprintf("  there is no Go package at %q in the project root\n", request.entrypoint) + noProgramHint(request.entrypoint, help)
	}
	hint := "  run \"" + request.goCommand() + "build " + quoted(request.entrypoint) + "\" to see the full build error\n"
	if build.exit > 0 {
		hint = compilerHint(ctx, request.root, build.stderr) + hint
	}
	return hint
}

func hasGoPackage(directory string) bool {
	entries, err := os.ReadDir(directory)
	if err != nil {
		info, statErr := os.Stat(directory)
		return !errors.Is(statErr, fs.ErrNotExist) && (statErr != nil || info.IsDir())
	}
	return slices.ContainsFunc(entries, func(entry fs.DirEntry) bool {
		return !entry.IsDir() && isBuildFile(entry.Name())
	})
}

func isBuildFile(name string) bool {
	return strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") && !strings.HasPrefix(name, "_") && !strings.HasPrefix(name, ".")
}

func childFailureHint(request graphRequest, stderr []byte) string {
	var hint strings.Builder
	shown := 0
	for line := range bytes.Lines(stderr) {
		if text := childDiagnostic(string(bytes.TrimSuffix(line, []byte("\n")))); text != "" && shown < maxChildDiagnostics {
			hint.WriteString(text)
			shown++
		}
	}
	hint.WriteString("  run \"" + request.goCommand() + "run " + quoted(request.entrypoint) + "\" to see its own error\n")
	return hint.String()
}

func childDiagnostic(line string) string {
	match := childDiagnosticLine.FindStringSubmatch(line)
	if match == nil {
		return ""
	}
	code := frank.DiagnosticCode(match[2])
	if !slices.Contains(diagnosticCodes, code) {
		return ""
	}
	hint := fmt.Sprintf("  --> %s: %s", match[1], code)
	if code == frank.DiagnosticDuplicateRoute || code == frank.DiagnosticDuplicateName {
		if first := firstUse.FindStringSubmatch(line); first != nil {
			hint += ", first used at " + first[1]
		}
	}
	hint += "\n"
	if len(hint) > compilerHintLimit {
		return ""
	}
	return hint
}

func entrypointHint(startedAs string, command command) string {
	return "  an entrypoint is a program that builds the app and writes inspection.Encode's output, and nothing else, to stdout\n" +
		fmt.Sprintf("  run \"%s help %s\" to see one\n", workingStart(startedAs), command)
}

func lacksFrank(ctx context.Context, artifact string) bool {
	file, err := os.Stat(artifact)
	if err != nil || ctx.Err() != nil {
		return false
	}
	info, err := buildinfo.ReadFile(artifact)
	if err != nil {

		return file.Mode().Perm()&0o111 == 0
	}
	return info.Main.Path != frankModule && !slices.ContainsFunc(info.Deps, func(dependency *debug.Module) bool { return dependency.Path == frankModule })
}
