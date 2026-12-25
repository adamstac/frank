package main

import (
	"context"
	"strings"
	"testing"

	"frankgo.dev/frank/internal/buildidentity"
)

func TestVersionMismatchGivesTheFix(t *testing.T) {
	const path = "frankgo.dev/frank"
	const secret = "/private/secret/frank"
	const get = "; run go get -tool frankgo.dev/frank/cmd/frank@v0.3.2, then go tool frank\n"
	const own = "; run the project's own CLI with go tool frank\n"
	released := buildidentity.Identity{Path: path, Version: "v0.3.2", Sum: "h1:a"}
	replaced := buildidentity.Identity{Path: path, Version: "v0.3.2", ReplacementPresent: true, ReplacementPath: secret}
	for _, tc := range []struct {
		name         string
		cli, project buildidentity.Identity
		want         string
	}{
		{"older CLI", buildidentity.Identity{Path: path, Version: "v0.3.1"}, released, "Frank CLI version v0.3.1 and project version v0.3.2 differ" + get},
		{"checkout CLI", buildidentity.Identity{Path: path, Version: "(devel)"}, released, "Frank CLI version devel and project version v0.3.2 differ" + get},
		{"replaced CLI", replaced, released, "Frank CLI and project are both version v0.3.2, but their source differs" + get},
		{"replaced project", released, replaced, "Frank CLI and project are both version v0.3.2, but their source differs" + own},
		{"replaced project at another version", buildidentity.Identity{Path: path, Version: "v0.3.1"}, replaced, "Frank CLI version v0.3.1 and project version v0.3.2 differ" + own},
		{"different replacements", buildidentity.Identity{Path: path, Version: "v0.3.2", ReplacementPresent: true, ReplacementPath: secret + "2"}, replaced, "Frank CLI and project are both version v0.3.2, but their source differs" + own},
		{"different sums", buildidentity.Identity{Path: path, Version: "v0.3.2", Sum: "h1:b"}, released, "Frank CLI and project are both version v0.3.2, but their source differs" + get},
		{"checkout project", released, buildidentity.Identity{Path: path, Version: "(devel)"}, "Frank CLI version v0.3.2 and project version devel differ" + own},
		{"unprintable version", buildidentity.Identity{Path: path, Version: "a b"}, released, "Frank CLI and project module identities differ" + own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := testDependencies(func(context.Context, string, []string, string) (processResult, error) {
				return processResult{}, nil
			})
			deps.runningIdentity = func() (buildidentity.Identity, buildidentity.Source, error) {
				return tc.cli, buildidentity.SourceModule, nil
			}
			deps.readArtifactIdentity = func(context.Context, string) (buildidentity.Identity, error) { return tc.project, nil }
			checkFailure(t, []string{"routes", "--project-root", t.TempDir(), "--entrypoint", "./x"}, deps, 1, "frank: version_mismatch: "+tc.want)
			if strings.Contains(mismatchMessage(tc.cli, tc.project), "secret") {
				t.Error("message shows a replacement path")
			}
		})
	}
}
