package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"frankgo.dev/frank/internal/buildidentity"
)

func TestVersionMismatchGivesTheFix(t *testing.T) {
	const path = "frankgo.dev/frank"
	const secret = "/private/secret/frank"
	const arguments = " --entrypoint ./x\n"
	const get = "\n  run the project's own version instead:\n    go run frankgo.dev/frank/cmd/frank@v0.3.2 routes --project-root .." + arguments
	const inRoot = " routes --project-root ." + arguments
	const add = "\n  first add frank to the project's go.mod as a tool:\n    go -C .. get -tool frankgo.dev/frank/cmd/frank@v0.3.2\n  then run it:\n    go -C .. tool frank" + inRoot
	const source = "\n  run the project's own version instead:\n    go -C .. run frankgo.dev/frank/cmd/frank" + inRoot
	const stamped = "\n  run the project's own version instead:\n    go -C .. run -buildvcs=true frankgo.dev/frank/cmd/frank" + inRoot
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
		{"replaced project", released, replaced, "Frank CLI and project are both version v0.3.2, but their source differs" + add},
		{"replaced project at another version", buildidentity.Identity{Path: path, Version: "v0.3.1"}, replaced, "Frank CLI version v0.3.1 and project version v0.3.2 differ" + add},
		{"different replacements", buildidentity.Identity{Path: path, Version: "v0.3.2", ReplacementPresent: true, ReplacementPath: secret + "2"}, replaced, "Frank CLI and project are both version v0.3.2, but their source differs" + add},
		{"different sums", buildidentity.Identity{Path: path, Version: "v0.3.2", Sum: "h1:b"}, released, "Frank CLI and project are both version v0.3.2, but their source differs" + get},
		{"checkout project", released, buildidentity.Identity{Path: path, Version: "(devel)"}, "Frank CLI version v0.3.2 and project version devel differ" + source},
		{"Frank's own checkout", released, buildidentity.Identity{Path: path, Version: "v0.3.3-0.20261225000000-0123456789ab+dirty"}, "Frank CLI version v0.3.2 and project version v0.3.3-0.20261225000000-0123456789ab+dirty differ" + stamped},
		{"unprintable version", buildidentity.Identity{Path: path, Version: "a b"}, released, "Frank CLI and project module identities differ" + get},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := testDependencies(func(context.Context, string, []string, string) (processResult, error) {
				return processResult{}, nil
			})
			deps.runningIdentity = func() (buildidentity.Identity, buildidentity.Source, error) {
				return tc.cli, buildidentity.SourceModule, nil
			}
			deps.readArtifactIdentity = func(context.Context, string) (buildidentity.Identity, error) { return tc.project, nil }
			goMod := plainGoMod
			if strings.HasSuffix(tc.want, stamped) {
				goMod = "module frankgo.dev/frank // the framework\n"
			}
			enterProject(t, goMod)
			checkFailure(t, []string{"routes", "--project-root", "..", "--entrypoint", "./x"}, deps, 1, "frank: version_mismatch: "+tc.want)
		})
	}
}

func TestTheProjectsOwnFrankIsStartedAsTheUserStartedThisOne(t *testing.T) {
	const own = "frank: version_mismatch: Frank CLI version v0.3.1 and project version v0.3.2 differ\n  run the project's own version instead:\n    "
	const released, replaced = "go run frankgo.dev/frank/cmd/frank@v0.3.2 ", "tool frank "
	deps := testDependencies(func(context.Context, string, []string, string) (processResult, error) {
		return processResult{}, nil
	})
	deps.runningIdentity = func() (buildidentity.Identity, buildidentity.Source, error) {
		return buildidentity.Identity{Path: "frankgo.dev/frank", Version: "v0.3.1"}, buildidentity.SourceModule, nil
	}
	for _, tc := range []struct {
		name, folder, args   string
		released, toolInRoot string
	}{
		{"no flags", "web", "routes", `routes --project-root .. --entrypoint ./cmd/inspect`, `go -C .. tool frank routes --project-root . --entrypoint ./cmd/inspect`},
		{"in the root", ".", "inspect", `inspect --project-root . --entrypoint ./cmd/inspect`, `go tool frank inspect --project-root . --entrypoint ./cmd/inspect`},
		{"format", "web", "routes --format json", `routes --project-root .. --entrypoint ./cmd/inspect --format json`, `go -C .. tool frank routes --project-root . --entrypoint ./cmd/inspect --format json`},
	} {
		for _, replacement := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, replaced %t", tc.name, replacement), func(t *testing.T) {
				enterProject(t, toolGoMod)
				t.Chdir("..")
				if err := os.MkdirAll("cmd/inspect", 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile("cmd/inspect/main.go", []byte("package main\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Chdir(tc.folder)
				deps.readArtifactIdentity = func(context.Context, string) (buildidentity.Identity, error) {
					return buildidentity.Identity{Path: "frankgo.dev/frank", Version: "v0.3.2", Sum: "h1:a", ReplacementPresent: replacement, ReplacementPath: "/private/secret"}, nil
				}
				command := released + tc.released
				if replacement {
					command = tc.toolInRoot
				}
				checkFailure(t, strings.Fields(tc.args), deps, 1, own+command+"\n")
			})
		}
	}
}

func TestAFrankWithoutAVersionPointsToTheProjects(t *testing.T) {
	deps := testDependencies(func(context.Context, string, []string, string) (processResult, error) {
		return processResult{}, nil
	})
	deps.runningIdentity = func() (buildidentity.Identity, buildidentity.Source, error) {
		return buildidentity.Identity{}, "", buildidentity.ErrUnavailable
	}
	deps.readArtifactIdentity = func(context.Context, string) (buildidentity.Identity, error) {
		return buildidentity.Identity{Path: "frankgo.dev/frank", Version: "v0.3.2", Sum: "h1:a"}, nil
	}
	enterProject(t, plainGoMod)
	checkFailure(t, []string{"routes", "--project-root", "..", "--entrypoint", "./x"}, deps, 1, "frank: version_unavailable: Frank CLI and project module identities could not be verified\n  this frank was built without its version\n  run the project's own version instead:\n    go run frankgo.dev/frank/cmd/frank@v0.3.2 routes --project-root .. --entrypoint ./x\n")
}

func TestQuotedTextIsOneShellWord(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("quotes are for a POSIX shell")
	}
	for text, want := range map[string]string{
		"../shop":         `../shop`,
		"../my shop":      `'../my shop'`,
		`../"shop"`:       `'../"shop"'`,
		"../Ana's $HOME!": `'../Ana'\''s $HOME!'`,
		"../`id`\\":       "'../`id`\\'",
		"../café":         `'../café'`,
	} {
		if got := quoted(text); got != want {
			t.Errorf("quoted(%q) = %s, want %s", text, got, want)
		}
		output, err := exec.CommandContext(t.Context(), "sh", "-c", "printf %s "+want).Output()
		if err != nil || string(output) != text {
			t.Errorf("sh reads %s as %q, %v", want, output, err)
		}
	}
	if got, want := quoted("../a\x1b[31m\xff"), `"../a\x1b[31m\xff"`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestAVendoredProjectVendorsTheTool(t *testing.T) {
	enterProject(t, plainGoMod)
	if err := os.Mkdir("../vendor", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("../vendor/modules.txt", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(filepath.Dir(os.Getenv("PWD")))
	if err != nil {
		t.Fatal(err)
	}
	request := graphRequest{command: commandRoutes, root: root, shownRoot: "..", entrypoint: "./x"}
	const want = "  first add frank to the project's go.mod as a tool:\n    go -C .. get -tool frankgo.dev/frank/cmd/frank@v0.3.2\n    go -C .. mod vendor\n  then run it:\n    go -C .. tool frank routes --project-root . --entrypoint ./x\n"
	if got := projectFrankHint(buildidentity.Identity{Version: "v0.3.2", ReplacementPresent: true}, request); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
}
