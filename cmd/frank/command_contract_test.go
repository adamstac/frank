package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"frankgo.dev/frank/inspection"
	"frankgo.dev/frank/internal/buildidentity"
	"frankgo.dev/frank/internal/devconfig"
	"frankgo.dev/frank/internal/devcoord"
)

const (
	privateText = "private-build-text"

	songbookDocument = `{
  "schema": "frank.inspect/v1",
  "framework": "v0.1.0-alpha.2",
  "routes": [
    {
      "method": "GET",
      "pattern": "/",
      "name": "",
      "source": {
        "file": "app.go",
        "line": 7
      },
      "order": 2
    },
    {
      "method": "GET",
      "pattern": "/songs/{id}",
      "name": "songs.show",
      "source": {
        "file": "web/songs.go",
        "line": 58
      },
      "order": 0
    },
    {
      "method": "POST",
      "pattern": "/songs/{id}",
      "name": "songs.update",
      "source": {
        "file": "web/songs.go",
        "line": 61
      },
      "order": 1
    }
  ],
  "diagnostics": []
}
`
)

type outcome struct {
	exit           int
	stdout, stderr string
}

func invoke(t *testing.T, deps dependencies, args ...string) outcome {
	t.Helper()
	var stdout, stderr bytes.Buffer
	exit := run(t.Context(), args, &stdout, &stderr, deps)
	return outcome{exit: exit, stdout: stdout.String(), stderr: stderr.String()}
}

var diagnosticLine = regexp.MustCompile(`^frank: ([a-z_]+): [^\n]+\n`)

func requireFailure(t *testing.T, got outcome, exit int, code string) {
	t.Helper()
	match := diagnosticLine.FindStringSubmatch(got.stderr)
	if got.exit != exit || got.stdout != "" || match == nil || (code != "" && match[1] != code) {
		t.Fatalf("exit=%d stdout=%q stderr=%q, want exit %d and code %s", got.exit, got.stdout, got.stderr, exit, code)
	}
}

func songbookProject(t *testing.T) string {
	t.Helper()
	root := resolvedTempDir(t)
	writeProjectFile(t, root, "app.go", "")
	writeProjectFile(t, root, "web/songs.go", "")
	return root
}

func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeProjectFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func adapterPrinting(document string) processRunner {
	return func(_ context.Context, name string, _ []string, _ string) (processResult, error) {
		if name == "go" {
			return processResult{}, nil
		}
		return processResult{stdout: []byte(document)}, nil
	}
}

func refuseWork(t *testing.T) dependencies {
	t.Helper()
	deps := testDependencies(func(_ context.Context, name string, args []string, _ string) (processResult, error) {
		t.Errorf("ran %s %q", name, args)
		return processResult{}, errors.New("must not run")
	})
	deps.development = func(context.Context, devcoord.Options) *devcoord.Error {
		t.Error("development started")
		return nil
	}
	return deps
}

func TestRouteOutputListsEveryRoute(t *testing.T) {
	root := songbookProject(t)
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(songbookDocument)); err != nil {
		t.Fatal(err)
	}
	deps := testDependencies(adapterPrinting(compact.String()))
	project := []string{"--project-root", root, "--entrypoint", "./cmd/inspect"}

	for _, command := range [][]string{{"inspect"}, {"inspect", "--format", "json"}, {"routes", "--format", "json"}} {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			if got := invoke(t, deps, append(command, project...)...); got != (outcome{stdout: songbookDocument}) {
				t.Fatalf("exit=%d stderr=%q stdout:\n%s", got.exit, got.stderr, got.stdout)
			}
		})
	}
	for _, command := range [][]string{{"routes"}, {"routes", "--format", "human"}} {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			got := invoke(t, deps, append(command, project...)...)
			want := [][]string{
				{"METHOD", "PATTERN", "NAME", "SOURCE"},
				{"GET", "/", "", "app.go:7"},
				{"GET", "/songs/{id}", "songs.show", "web/songs.go:58"},
				{"POST", "/songs/{id}", "songs.update", "web/songs.go:61"},
			}
			if rows := tableRows(t, got.stdout); got.exit != 0 || got.stderr != "" || !slices.EqualFunc(rows, want, slices.Equal) {
				t.Fatalf("exit=%d stderr=%q stdout:\n%s", got.exit, got.stderr, got.stdout)
			}
		})
	}
	t.Run("no routes", func(t *testing.T) {
		got := invoke(t, testDependencies(adapterPrinting(string(validJSON()))), append([]string{"routes"}, project...)...)
		if got.exit != 0 || got.stderr != "" || len(tableRows(t, got.stdout)) != 1 {
			t.Fatalf("exit=%d stderr=%q stdout=%q", got.exit, got.stderr, got.stdout)
		}
	})
}

func tableRows(t *testing.T, table string) [][]string {
	t.Helper()
	body, ended := strings.CutSuffix(table, "\n")
	lines := strings.Split(body, "\n")
	starts := regexp.MustCompile(`\S+`).FindAllStringIndex(lines[0], -1)
	if !ended || len(starts) == 0 {
		t.Fatalf("not a table: %q", table)
	}
	rows := make([][]string, len(lines))
	for i, line := range lines {
		for column, start := range starts {
			end := len(line)
			if column+1 < len(starts) {
				end = min(end, starts[column+1][0])
			}
			if start[0] > end {
				t.Fatalf("line %q ends before column %d", line, column+1)
			}
			rows[i] = append(rows[i], strings.TrimSpace(line[start[0]:end]))
		}
	}
	return rows
}

func TestInspectionBuildsThenRunsOneProgram(t *testing.T) {
	type call struct {
		name, dir string
		args      []string
		deadline  time.Time
	}
	root := songbookProject(t)
	for _, command := range []string{"inspect", "routes"} {
		t.Run(command, func(t *testing.T) {
			var calls []call
			adapter := adapterPrinting(songbookDocument)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			deps := testDependencies(func(ctx context.Context, name string, args []string, dir string) (processResult, error) {
				deadline, ok := ctx.Deadline()
				if limit := time.Until(deadline); !ok || limit <= 0 || limit > 30*time.Second {
					t.Errorf("%s may run for %v, want at most 30s", name, limit)
				}
				calls = append(calls, call{name, dir, args, deadline})
				if name != "go" {
					cancel()
					if ctx.Err() == nil {
						t.Error("the caller's cancellation didn't reach the program")
					}
				}
				return adapter(ctx, name, args, dir)
			})
			var stdout, stderr bytes.Buffer
			run(ctx, []string{command, "--project-root", root, "--entrypoint", "./cmd/inspect"}, &stdout, &stderr, deps)
			if len(calls) != 2 {
				t.Fatalf("calls=%+v", calls)
			}
			build, program := calls[0], calls[1]
			if build.name != "go" || !slices.Equal(build.args, []string{"build", "-o", program.name, "./cmd/inspect"}) || !filepath.IsAbs(program.name) {
				t.Errorf("built with %s %q, then ran %s", build.name, build.args, program.name)
			}
			if len(program.args) != 0 {
				t.Errorf("program arguments=%q", program.args)
			}
			if build.dir != root || program.dir != root {
				t.Errorf("built in %q and ran in %q, want %q", build.dir, program.dir, root)
			}
			if !program.deadline.Equal(build.deadline) {
				t.Errorf("the build and the program have separate limits: %v and %v", build.deadline, program.deadline)
			}
		})
	}
}

func TestInspectionFailures(t *testing.T) {
	root := songbookProject(t)
	outside := resolvedTempDir(t)
	writeProjectFile(t, outside, "app.go", "")
	symlink(t, filepath.Join(outside, "app.go"), filepath.Join(root, "linked.go"))
	symlink(t, outside, filepath.Join(root, "linked"))
	if err := os.Mkdir(filepath.Join(root, "folder.go"), 0o700); err != nil {
		t.Fatal(err)
	}
	valid := processResult{stdout: []byte(songbookDocument)}
	with := func(change func(*processResult)) processResult {
		result := valid
		change(&result)
		return result
	}
	prints := func(document string) processResult { return processResult{stdout: []byte(document)} }
	replaced := func(old, replacement string) processResult {
		if strings.Count(songbookDocument, old) == 0 {
			t.Fatalf("document lacks %q", old)
		}
		return prints(strings.Replace(songbookDocument, old, replacement, 1))
	}
	edited := func(edit func(*inspection.Envelope)) processResult {
		var envelope inspection.Envelope
		if err := json.Unmarshal([]byte(songbookDocument), &envelope); err != nil {
			t.Fatal(err)
		}
		edit(&envelope)
		document, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		return prints(string(document))
	}
	buildFailed := processResult{exit: 1, stdout: []byte(privateText), stderr: []byte(privateText)}
	programFailed := with(func(r *processResult) { r.exit = 3 })
	timedOut := with(func(r *processResult) { r.exit = -1; r.timedOut = true })
	stdoutOverflow := with(func(r *processResult) { r.exit = -1; r.stdoutOverflow = true })
	different := buildidentity.Identity{Path: "frankgo.dev/frank", Version: "v9", ReplacementPresent: true, ReplacementPath: "/" + privateText}

	for _, test := range []struct {
		name        string
		build       processResult
		identity    *buildidentity.Identity
		identityErr error
		program     processResult
		programErr  error
		calls       int
		code        string
	}{
		{name: "build fails", build: buildFailed, calls: 1, code: "build_failed"},
		{name: "build runs out of time", build: timedOut, calls: 1, code: "child_timeout"},
		{name: "build prints too much", build: stdoutOverflow, calls: 1, code: "stdout_overflow"},
		{name: "different identity", identity: &different, program: valid, calls: 1, code: "version_mismatch"},
		{name: "no identity", identityErr: errors.New(privateText), program: valid, calls: 1, code: "version_unavailable"},
		{name: "program fails after a valid document", program: programFailed, calls: 2, code: "child_failed"},
		{name: "program can't start", program: valid, programErr: errors.New(privateText), calls: 2, code: "child_failed"},
		{name: "program runs out of time", program: timedOut, calls: 2, code: "child_timeout"},
		{name: "program prints too much", program: stdoutOverflow, calls: 2, code: "stdout_overflow"},
		{name: "nothing printed", program: prints(""), calls: 2, code: "malformed_envelope"},
		{name: "text before the document", program: prints("starting\n" + songbookDocument), calls: 2, code: "malformed_envelope"},
		{name: "text after the document", program: prints(songbookDocument + "done\n"), calls: 2, code: "malformed_envelope"},
		{name: "wrong order", program: edited(func(e *inspection.Envelope) { slices.Reverse(e.Routes) }), calls: 2, code: "malformed_envelope"},
		{name: "no line", program: replaced(`"line": 7`, `"line": 0`), calls: 2, code: "malformed_envelope"},
		{name: "no diagnostics", program: replaced(",\n  \"diagnostics\": []", ""), calls: 2, code: "malformed_envelope"},
		{name: "newer schema", program: replaced("frank.inspect/v1", "frank.inspect/v2"), calls: 2, code: "unsupported_schema"},
		{name: "missing source", program: replaced("app.go", "missing.go"), calls: 2, code: "invalid_source"},
		{name: "source is a folder", program: replaced("app.go", "folder.go"), calls: 2, code: "invalid_source"},
		{name: "source above the project", program: replaced("app.go", "../"+filepath.Base(outside)+"/app.go"), calls: 2},
		{name: "absolute source", program: replaced("app.go", filepath.Join(root, "app.go")), calls: 2},
		{name: "source links outside", program: replaced("app.go", "linked.go"), calls: 2, code: "invalid_source"},
		{name: "source in a folder linked outside", program: replaced("app.go", "linked/app.go"), calls: 2, code: "invalid_source"},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, command := range []string{"inspect", "routes"} {
				for _, removal := range []error{nil, errors.New(privateText)} {
					var folder string
					calls := 0
					deps := testDependencies(func(_ context.Context, name string, args []string, _ string) (processResult, error) {
						calls++
						if name == "go" {
							folder = requirePrivateFolder(t, args, root)
							return test.build, nil
						}
						return test.program, test.programErr
					})
					if test.identity != nil || test.identityErr != nil {
						deps.readArtifactIdentity = func(context.Context, string) (buildidentity.Identity, error) {
							if test.identity != nil {
								return *test.identity, nil
							}
							return buildidentity.Identity{}, test.identityErr
						}
					}
					deps.removeAll = func(path string) error { return errors.Join(os.RemoveAll(path), removal) }
					got := invoke(t, deps, command, "--project-root", root, "--entrypoint", "./cmd/inspect")
					requireFailure(t, got, 1, test.code)
					if strings.Contains(got.stderr, privateText) {
						t.Errorf("stderr=%q", got.stderr)
					}
					if calls != test.calls {
						t.Errorf("%d processes ran, want %d", calls, test.calls)
					}
					requireRemoved(t, folder)
				}
			}
		})
	}
}

func requirePrivateFolder(t *testing.T, buildArgs []string, root string) string {
	t.Helper()
	index := slices.Index(buildArgs, "-o")
	if index < 0 || index+1 >= len(buildArgs) {
		t.Fatalf("build arguments=%q", buildArgs)
	}
	folder, err := filepath.EvalSymlinks(filepath.Dir(buildArgs[index+1]))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(folder)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Errorf("build folder permissions are %v", info.Mode().Perm())
	}
	if relative, err := filepath.Rel(root, folder); err != nil || filepath.IsLocal(relative) {
		t.Errorf("build folder %q is inside the project", folder)
	}
	return folder
}

func requireRemoved(t *testing.T, folder string) {
	t.Helper()
	if _, err := os.Stat(folder); folder == "" || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("build folder %q remains: %v", folder, err)
	}
}

func TestInspectionSuccessRemovesItsBuild(t *testing.T) {
	root := songbookProject(t)
	for _, removal := range []error{nil, errors.New(privateText)} {
		var folder string
		adapter := adapterPrinting(songbookDocument)
		deps := testDependencies(func(ctx context.Context, name string, args []string, dir string) (processResult, error) {
			if name == "go" {
				folder = requirePrivateFolder(t, args, root)
			}
			return adapter(ctx, name, args, dir)
		})
		deps.removeAll = func(path string) error { return errors.Join(os.RemoveAll(path), removal) }
		got := invoke(t, deps, "inspect", "--project-root", root, "--entrypoint", "./cmd/inspect")
		requireRemoved(t, folder)
		if removal == nil {
			if got != (outcome{stdout: songbookDocument}) {
				t.Fatalf("outcome=%+v", got)
			}
			continue
		}
		requireFailure(t, got, 1, "cleanup_failed")
		if strings.Contains(got.stderr, privateText) {
			t.Fatalf("stderr=%q", got.stderr)
		}
	}
}

func TestUsageErrorsRunNothing(t *testing.T) {
	root := devProject(t)
	t.Chdir(root)
	type refusal struct {
		code string
		args []string
	}
	cases := map[string]refusal{
		"unknown command":      {"usage", []string{"nope"}},
		"dev without a root":   {"usage", []string{"dev"}},
		"inspect human format": {"usage", []string{"inspect", "--project-root", root, "--entrypoint", "./web", "--format", "human"}},
	}
	for _, command := range []string{"inspect", "routes"} {
		for name, flags := range map[string][]string{
			"without a root": {"--entrypoint", "./web"},
		} {
			cases[command+" "+name] = refusal{"usage", append([]string{command}, flags...)}
		}
		for name, extra := range map[string][]string{
			"unknown flag":        {"--verbose"},
			"extra argument":      {"extra"},
			"argument after dash": {"--", "--race"},
			"unknown format":      {"--format", "yaml"},
			"empty format":        {"--format", ""},
		} {
			cases[command+" "+name] = refusal{"usage", append([]string{command, "--project-root", root, "--entrypoint", "./web"}, extra...)}
		}
		for _, entrypoint := range []string{
			".", "./", "./..", "./../web", "./web/../web", "./web/", "./web//songs", "web", root,
			"./web/songs.go", "./web@latest", `./web\songs`, "./my web", "./web\n", "-race", "./-race",
		} {
			cases[command+" entrypoint "+entrypoint] = refusal{"invalid_entrypoint", []string{command, "--project-root", root, "--entrypoint=" + entrypoint}}
		}
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			got := invoke(t, refuseWork(t), test.args...)
			requireFailure(t, got, 2, test.code)
			if name == "unknown command" && !strings.Contains(got.stderr, "frank help") {
				t.Fatalf("stderr=%q doesn't point to help", got.stderr)
			}
		})
	}
}

func TestProjectRoot(t *testing.T) {
	root := devProject(t)
	t.Chdir(root)
	links := t.TempDir()
	link, fileLink := filepath.Join(links, "root"), filepath.Join(links, "file")
	symlink(t, root, link)
	symlink(t, filepath.Join(root, "app.go"), fileLink)
	for command, flags := range map[string][]string{"inspect": {"--entrypoint", "./web"}, "dev": nil} {
		args := func(path string) []string { return append([]string{command, "--project-root", path}, flags...) }
		for _, path := range []string{filepath.Join(links, "missing"), filepath.Join(root, "app.go"), fileLink} {
			t.Run(command+" refuses "+filepath.Base(path), func(t *testing.T) {
				requireFailure(t, invoke(t, refuseWork(t), args(path)...), 1, "invalid_project_root")
			})
		}
		for _, path := range []string{link, "."} {
			t.Run(command+" accepts "+filepath.Base(path), func(t *testing.T) {
				var folders []string
				adapter := adapterPrinting(songbookDocument)
				deps := testDependencies(func(ctx context.Context, name string, args []string, dir string) (processResult, error) {
					folders = append(folders, dir)
					return adapter(ctx, name, args, dir)
				})
				deps.development = func(_ context.Context, options devcoord.Options) *devcoord.Error {
					folders = append(folders, options.Root)
					return nil
				}
				got := invoke(t, deps, args(path)...)
				if folders = slices.Compact(folders); got.exit != 0 || !slices.Equal(folders, []string{root}) {
					t.Fatalf("exit=%d stderr=%q folders=%q, want %q", got.exit, got.stderr, folders, root)
				}
			})
		}
	}
}

func TestOutputWriteFailures(t *testing.T) {
	root := songbookProject(t)
	var stderr bytes.Buffer
	exit := run(t.Context(), []string{"routes", "--project-root", root, "--entrypoint", "./web"}, failingWriter{}, &stderr, testDependencies(adapterPrinting(songbookDocument)))
	requireFailure(t, outcome{exit: exit, stderr: stderr.String()}, 1, "write_failed")
	if exit := run(t.Context(), []string{"version"}, failingWriter{}, &stderr, refuseWork(t)); exit != 1 {
		t.Fatalf("version exit=%d", exit)
	}
}

func TestBuildFailureLocationSkipsPrivateFolders(t *testing.T) {
	root := resolvedTempDir(t)
	writeProjectFile(t, root, "cmd/inspect/entrypoint.go", "")
	for path, shown := range map[string]bool{
		"cmd/inspect/main.go":      true,
		"vendored/main.go":         true,
		"two/Vendor/main.go":       false,
		"three/VENDOR/x/main.go":   false,
		".hidden/main.go":          false,
		"cmd/.cache/main.go":       false,
		"tools/linked/app/main.go": false,
	} {
		t.Run(path, func(t *testing.T) {
			if strings.Contains(path, "linked") {
				writeProjectFile(t, root, "elsewhere/app/main.go", "")
				writeProjectFile(t, root, "tools/main.go", "")
				symlink(t, filepath.Join(root, "elsewhere"), filepath.Join(root, "tools", "linked"))
			} else {
				writeProjectFile(t, root, path, "")
			}
			deps := testDependencies(func(context.Context, string, []string, string) (processResult, error) {
				return processResult{exit: 1, stderr: []byte("# " + privateText + "\n" + path + ":12:3: undefined: " + privateText + "\n")}, errors.New(privateText)
			})
			got := invoke(t, deps, "routes", "--project-root", root, "--entrypoint", "./cmd/inspect")
			requireFailure(t, got, 1, "build_failed")
			want := ""
			if shown {
				want = "  --> " + path + ":12:3: undefined identifier\n"
			}
			location := ""
			for text := range strings.Lines(got.stderr) {
				if strings.HasPrefix(text, "  -->") {
					location += text
				}
			}
			if location != want || strings.Contains(got.stderr, privateText) {
				t.Fatalf("stderr=%q, want location %q", got.stderr, want)
			}
		})
	}
}

func TestVersionNamesEverySource(t *testing.T) {
	for source, test := range map[buildidentity.Source][2]string{
		buildidentity.SourceModule:        {"v1.2.3", "version=v1.2.3 source=module"},
		buildidentity.SourceCheckout:      {"", "version=devel source=checkout"},
		buildidentity.SourceLocalReplace:  {"(devel)", "version=devel source=local-replace"},
		buildidentity.SourceModuleReplace: {"v1.2.3", "version=v1.2.3 source=module-replace"},
	} {
		t.Run(string(source), func(t *testing.T) {
			deps := refuseWork(t)
			deps.runningIdentity = func() (buildidentity.Identity, buildidentity.Source, error) {
				return buildidentity.Identity{Version: test[0], ReplacementPresent: true, ReplacementPath: "/" + privateText, ReplacementVersion: "v9"}, source, nil
			}
			want := outcome{stdout: "frank module=frankgo.dev/frank " + test[1] + "\n"}
			if got := invoke(t, deps, "version"); got != want {
				t.Fatalf("outcome=%+v, want %+v", got, want)
			}
		})
	}
}

const devConfig = `[dev]
server_package = "./web"
server_origin = "http://127.0.0.1:8080/"

[dev.vite]
directory = "assets"
origin = "http://127.0.0.1:5173"
`

func devProject(t *testing.T) string {
	t.Helper()
	root := songbookProject(t)
	writeProjectFile(t, root, "assets/app.js", "")
	writeProjectFile(t, root, "frank.toml", devConfig)
	return root
}

func TestDevHandsTheProjectToTheCoordinator(t *testing.T) {
	root := devProject(t)
	output, err := os.Create(filepath.Join(t.TempDir(), "output"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := output.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := 0
	deps := testDependencies(nil)
	deps.development = func(ctx context.Context, options devcoord.Options) *devcoord.Error {
		started++
		config, vite := options.Config, options.Config.Vite
		if options.Root != root || options.Stdout != output || options.Stderr != output ||
			config.ServerPackage != "./web" || config.ServerOrigin != "http://127.0.0.1:8080" || config.ServerPort != 8080 ||
			vite == nil || *vite != (devconfig.Vite{Directory: filepath.Join(root, "assets"), Origin: "http://127.0.0.1:5173", Port: 5173}) {
			t.Errorf("options=%+v vite=%+v", options, vite)
		}
		cancel()
		if ctx.Err() == nil {
			t.Error("the caller's cancellation didn't reach development")
		}
		return nil
	}
	if exit := run(ctx, []string{"dev", "--project-root", root}, output, output, deps); exit != 0 || started != 1 {
		t.Fatalf("exit=%d started=%d", exit, started)
	}
	if content, err := os.ReadFile(output.Name()); err != nil || len(content) != 0 {
		t.Fatalf("output=%q error=%v", content, err)
	}
}

func TestDevNamesTheWrongSettingWithoutTheProjectPath(t *testing.T) {
	for name, content := range map[string]string{
		"only in the parent folder": "",
		"unknown key":               devConfig + privateText + " = true\n",
		"missing folder":            strings.Replace(devConfig, "./web", "./"+privateText, 1),
	} {
		t.Run(name, func(t *testing.T) {
			parent := devProject(t)
			root := filepath.Join(parent, "nested")
			writeProjectFile(t, root, "web/songs.go", "")
			writeProjectFile(t, root, "assets/app.js", "")
			if content != "" {
				writeProjectFile(t, root, "frank.toml", content)
			}
			got := invoke(t, refuseWork(t), "dev", "--project-root", root)
			requireFailure(t, got, 1, "invalid_config")
			if strings.Contains(got.stderr, privateText) != (content != "") || strings.Contains(got.stderr, parent) {
				t.Fatalf("stderr=%q", got.stderr)
			}
		})
	}
}
