package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"frankgo.dev/frank/internal/plaintext"
)

const defaultEntrypoint = "./cmd/inspect"

type projectDirectory struct {
	path, shown string
}

func currentDirectory() (string, error) {
	dir, err := os.Getwd()
	if err == nil && filepath.Clean(dir) != dir {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		return "", fmt.Errorf("find the current directory: %w", err)
	}
	return dir, nil
}

func moduleRoot() (projectDirectory, error) {
	dir, err := currentDirectory()
	if err != nil {
		return projectDirectory{shown: "."}, err
	}
	return moduleRootFrom(dir)
}

func moduleRootFrom(dir string) (projectDirectory, error) {
	for relative := "."; ; relative = filepath.Join(relative, "..") {
		info, err := os.Stat(filepath.Join(dir, "go.mod"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return projectDirectory{shown: unreadableParent(dir, relative)}, fmt.Errorf("look for go.mod: %w", err)
		}
		if err == nil && info.Mode().IsRegular() {
			return projectDirectory{path: dir, shown: relative}, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return projectDirectory{}, nil
		}
		dir = parent
	}
}

func unreadableParent(dir, relative string) string {
	for {
		_, err := os.Stat(dir)
		parent := filepath.Dir(dir)
		if err == nil || parent == dir {
			return relative
		}
		dir, relative = parent, filepath.Join(relative, "..")
	}
}

const (
	commandPackage = "frankgo.dev/frank/cmd/frank"
	startInstalled = "frank"
	startTool      = "go tool frank"

	startLatest = "go run " + commandPackage + "@latest"
)

func installed(startedAs string) bool {
	return startedAs != "" && !strings.ContainsAny(startedAs, `/\`)
}

func workingStart(startedAs string) string {
	if installed(startedAs) {
		return startInstalled
	}
	if dir, err := currentDirectory(); err == nil {
		if goMod, _ := projectGoMod(dir); listsTool(goMod) {
			return startTool
		}
	}
	return startLatest
}

func projectGoMod(dir string) (text string, vendored bool) {
	root, err := moduleRootFrom(dir)
	if err != nil || root.path == "" {
		return "", false
	}
	data, err := os.ReadFile(filepath.Join(root.path, "go.mod"))
	if err != nil {
		return "", false
	}
	_, err = os.Stat(filepath.Join(root.path, "vendor", "modules.txt"))
	return string(data), err == nil
}

func declaresFrank(text string) bool {
	for line := range strings.Lines(text) {
		line, _, _ = strings.Cut(line, "//")
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "module" {
			return strings.Trim(fields[1], "\"`") == frankModule
		}
	}
	return false
}

func listsTool(text string) bool {
	block := ""
	for line := range strings.Lines(text) {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		switch {
		case len(fields) == 0:
		case fields[0] == ")":
			block = ""
		case len(fields) == 2 && fields[1] == "(":
			block = fields[0]
		case block == "tool" && isCommandPackage(fields[0]):
			return true
		case block == "" && len(fields) == 2 && fields[0] == "tool" && isCommandPackage(fields[1]):
			return true
		}
	}
	return false
}

func isCommandPackage(path string) bool {
	return strings.Trim(path, "\"`") == commandPackage
}

func defaultRoot(command command, startedAs string) (projectDirectory, *cliError) {
	root, err := moduleRoot()
	if err != nil {
		return projectDirectory{}, usageError(fmt.Sprintf("cannot look for go.mod in %q", root.shown)+osReason(err)+"; fix that, or pass --project-root and the folder of a project that can be opened", "")
	}
	if root.path == "" {
		hint := "  add --project-root and your project's directory\n"
		if installed(startedAs) {
			hint = fmt.Sprintf("  run \"%s %s\" in your project's directory\n  or add --project-root and that directory\n", startInstalled, command)
		}
		return projectDirectory{}, usageError("there is no go.mod in this directory or above it", hint)
	}
	return root, nil
}

const foundRootHint = "  that root is the nearest folder with a go.mod; to use another project, add --project-root and its folder\n"

func choiceHint(shownRoot, entrypoint string) string {
	return fmt.Sprintf("  the project root is %q and the entrypoint is %s; to change them, pass --project-root or --entrypoint\n", shownRoot, printable(entrypoint))
}

func missingEntrypoint(given map[string]bool, root, shownRoot, entrypoint, help string) *cliError {
	folder := filepath.Join(root, filepath.FromSlash(entrypoint))
	if _, err := os.Stat(folder); hasGoPackage(folder) && !errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	message := fmt.Sprintf("project root %q has no Go program in %s", shownRoot, printable(entrypoint))
	hint := noProgramHint(entrypoint, help)
	if entrypoint == defaultEntrypoint {
		if link := entrypointLink(root); link != "" {
			message += ", which goes through the link " + link
		}
	}
	if !given["project-root"] {
		hint += foundRootHint
	}
	return &cliError{code: codeInvalidEntrypoint, message: message, buildHint: hint, exit: exitFailure}
}

func noProgramHint(entrypoint, help string) string {
	example := defaultEntrypoint
	if entrypoint == defaultEntrypoint {
		example = "./tools/routes"
	}
	return fmt.Sprintf("  run %q to see the program to put there\n  if yours is somewhere else, add --entrypoint and its path from that root, such as %s\n", help, example)
}

func printable(name string) string {
	if quoted := strconv.Quote(name); quoted != `"`+name+`"` {
		return quoted
	}
	return plaintext.File(name)
}

func linkedEntrypoint(root, shownRoot string) *cliError {
	link := entrypointLink(root)
	if link == "" {
		return nil
	}
	return &cliError{
		code:      codeInvalidEntrypoint,
		message:   fmt.Sprintf("%s in project root %q goes through the link %s, so Frank won't use it by default", defaultEntrypoint, shownRoot, printable(link)),
		buildHint: "  if you want that program, add --entrypoint " + defaultEntrypoint + "\n",
		exit:      exitFailure,
	}
}

func entrypointLink(root string) string {
	folder := strings.TrimPrefix(defaultEntrypoint, "./")
	for _, name := range []string{filepath.ToSlash(filepath.Dir(folder)), folder} {
		if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name))); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			return name
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(folder)))
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type()&fs.ModeSymlink != 0 && isBuildFile(name) {
			return folder + "/" + name
		}
	}
	return ""
}
