package main

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"frankgo.dev/frank/inspection"
	"frankgo.dev/frank/internal/buildidentity"
)

const passRoot = `pass "." to inspection.FromApp`

func routeSourceError(route inspection.Route, problem, step string) *cliError {
	name := fmt.Sprintf("source of route %q", route.Method+" "+route.Pattern)
	if filepath.IsLocal(filepath.FromSlash(route.Source.File)) {
		name = fmt.Sprintf("source %q of route %q", route.Source.File, route.Method+" "+route.Pattern)
	}
	return &cliError{code: codeInvalidSource, message: name + " " + problem + "; " + step, exit: exitFailure}
}

func mismatchMessage(cli, project buildidentity.Identity) string {
	cliVersion, cliErr := buildidentity.DisplayVersion(cli.Version)
	projectVersion, projectErr := buildidentity.DisplayVersion(project.Version)
	if cliErr != nil || projectErr != nil {
		return "Frank CLI and project module identities differ"
	}
	if cliVersion == projectVersion {
		return fmt.Sprintf("Frank CLI and project are both version %s, but their source differs", cliVersion)
	}
	return fmt.Sprintf("Frank CLI version %s and project version %s differ", cliVersion, projectVersion)
}

func projectFrankHint(project buildidentity.Identity, request graphRequest) string {
	const run = "  run the project's own version instead:\n    "
	version, err := buildidentity.DisplayVersion(project.Version)
	replaced, development := project.ReplacementPresent, err != nil || version == "devel"
	goMod, vendored := projectGoMod(request.root)
	isFrank := declaresFrank(goMod)
	if !replaced && !development && !isFrank {
		return run + "go run " + commandPackage + "@" + version + " " + request.arguments(request.shownRoot) + "\n"
	}
	goCommand := request.goCommand()
	arguments := request.arguments(".") + "\n"
	switch {
	case replaced && listsTool(goMod):
		return run + goCommand + "tool frank " + arguments
	case replaced && !development:
		vendor := ""
		if vendored {
			vendor = "    " + goCommand + "mod vendor\n"
		}
		return "  first add frank to the project's go.mod as a tool:\n    " + goCommand + "get -tool " + commandPackage + "@" + version + "\n" + vendor +
			"  then run it:\n    " + goCommand + "tool frank " + arguments
	case development:
		return run + goCommand + "run " + commandPackage + " " + arguments
	default:

		return run + goCommand + "run -buildvcs=true " + commandPackage + " " + arguments
	}
}

func (r graphRequest) goCommand() string {
	if r.shownRoot == "." {
		return "go "
	}
	return "go -C " + quoted(r.shownRoot) + " "
}

func (r graphRequest) arguments(root string) string {
	line := string(r.command) + " --project-root " + quoted(root)
	if r.entrypoint != "" {
		line += " --entrypoint " + quoted(r.entrypoint)
	}
	if r.format != "" {
		line += " --format " + r.format
	}
	return line
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

func quoted(text string) string {
	switch {
	case plainWord.MatchString(text):
		return text
	case !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool { return !strconv.IsPrint(r) }):
		return strconv.Quote(text)
	default:
		return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
	}
}
