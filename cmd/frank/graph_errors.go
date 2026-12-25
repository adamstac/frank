package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"frankgo.dev/frank/inspection"
	"frankgo.dev/frank/internal/buildidentity"
)

func routeSourceError(route inspection.Route, problem string) *cliError {
	name := fmt.Sprintf("source of route %q", route.Method+" "+route.Pattern)
	if filepath.IsLocal(filepath.FromSlash(route.Source.File)) {
		name = fmt.Sprintf("source %q of route %q", route.Source.File, route.Method+" "+route.Pattern)
	}
	return &cliError{code: codeInvalidSource, message: name + " " + problem + "; pass inspection.FromApp the same directory as --project-root", exit: exitFailure}
}

func mismatchMessage(cli, project buildidentity.Identity) string {
	cliVersion, cliErr := buildidentity.DisplayVersion(cli.Version)
	projectVersion, projectErr := buildidentity.DisplayVersion(project.Version)
	if cliErr != nil || projectErr != nil {
		return "Frank CLI and project module identities differ; run the project's own CLI with go tool frank"
	}
	difference := fmt.Sprintf("Frank CLI version %s and project version %s differ", cliVersion, projectVersion)
	if cliVersion == projectVersion {
		difference = fmt.Sprintf("Frank CLI and project are both version %s, but their source differs", cliVersion)
	}
	if project.ReplacementPresent || projectVersion == "devel" || strings.Contains(projectVersion, "+dirty") {
		return difference + "; run the project's own CLI with go tool frank"
	}
	return fmt.Sprintf("%s; run go get -tool frankgo.dev/frank/cmd/frank@%s, then go tool frank", difference, projectVersion)
}
