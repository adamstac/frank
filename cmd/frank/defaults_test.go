package main

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"frankgo.dev/frank/internal/buildidentity"
)

const elsewhereHint = "  if yours is somewhere else, add --entrypoint and its path from that root, such as ./tools/routes\n"

func TestInspectAndRoutesFindTheProject(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "internal", "web")
	for _, dir := range []string{nested, filepath.Join(root, "cmd", "inspect"), filepath.Join(root, "tools", "graph")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{"go.mod": "module example.com/app\n", "cmd/inspect/main.go": "package main\n", "tools/graph/main.go": "package main\n"} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, dir, entrypoint string
		args                  []string
		start, rootLine       string
	}{
		{"no flags", root, "./cmd/inspect", []string{"routes"}, "go ", choiceHint(".", "./cmd/inspect")},
		{"no flags in a nested directory", nested, "./cmd/inspect", []string{"inspect"}, "go -C ../.. ", choiceHint("../..", "./cmd/inspect")},
		{"only the entrypoint", nested, "./tools/graph", []string{"routes", "--entrypoint", "./tools/graph"}, "go -C ../.. ", choiceHint("../..", "./tools/graph")},
		{"only the root", t.TempDir(), "./cmd/inspect", []string{"routes", "--project-root", root}, "go -C " + quoted(root) + " ", choiceHint(root, "./cmd/inspect")},
		{"both flags", nested, "./tools/graph", []string{"routes", "--project-root", "../..", "--entrypoint", "./tools/graph"}, "go -C ../.. ", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.dir)
			built := false
			deps := offlineDependencies(t)
			deps.removeAll = os.RemoveAll
			deps.process = func(_ context.Context, name string, args []string, dir string) (processResult, error) {
				built = true
				if name != "go" || dir != root || args[len(args)-1] != tc.entrypoint {
					t.Errorf("ran %s %q in %s, want %s in %s", name, args, dir, tc.entrypoint, root)
				}
				return processResult{exit: 1}, nil
			}
			checkFailure(t, tc.args, deps, 1, "frank: build_failed: inspection adapter build failed\n  run \""+tc.start+"build "+tc.entrypoint+"\" to see the full build error\n"+tc.rootLine)
			if !built {
				t.Error("nothing was built")
			}
			deps = childFailure("")
			checkFailure(t, tc.args, deps, 1, "frank: child_failed: inspection adapter failed\n  run \""+tc.start+"run "+tc.entrypoint+"\" to see its own error\n"+tc.rootLine)
		})
	}
	t.Run("no module", func(t *testing.T) {
		t.Chdir(t.TempDir())
		for _, command := range []string{"inspect", "routes"} {
			checkFailure(t, []string{command}, offlineDependencies(t), 2, "frank: usage: there is no go.mod in this directory or above it\n  add --project-root and your project's directory\n")
		}
	})
}

func TestEmptyValueIsNotAMissingFlag(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "cmd", "inspect"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	const noRoot = "--project-root is empty; pass the project's directory, such as ., or leave the flag out"
	const noEntrypoint = "--entrypoint is empty; pass a package such as ./cmd/inspect, or leave the flag out"
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"routes", "--project-root", ""}, noRoot},
		{[]string{"inspect", "--project-root=", "--entrypoint", "./cmd/inspect"}, noRoot},
		{[]string{"routes", "--project-root", "", "--entrypoint", ""}, noRoot},
		{[]string{"inspect", "--entrypoint", ""}, noEntrypoint},
		{[]string{"routes", "--project-root", ".", "--entrypoint="}, noEntrypoint},
	} {
		checkFailure(t, tc.args, offlineDependencies(t), 2, "frank: usage: "+tc.want+"\n")
	}
}

func TestMissingEntrypointFolderIsExplained(t *testing.T) {
	outside, root := t.TempDir(), t.TempDir()
	nested := filepath.Join(root, "internal", "web")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"go.mod", "file"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("module example.com/app\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const latest, steps = "\n  run \"go run frankgo.dev/frank/cmd/frank@latest help ", "\" to see the program to put there\n" + elsewhereHint
	const other = "\" to see the program to put there\n  if yours is somewhere else, add --entrypoint and its path from that root, such as ./cmd/inspect\n" + foundRootHint
	for _, tc := range []struct {
		dir  string
		args []string
		want string
	}{
		{root, []string{"routes"}, `project root "." has no Go program in ./cmd/inspect` + latest + "routes" + steps + foundRootHint},
		{nested, []string{"inspect"}, `project root "../.." has no Go program in ./cmd/inspect` + latest + "inspect" + steps + foundRootHint},
		{nested, []string{"routes", "--project-root", "../../internal/.."}, `project root "../../internal/.." has no Go program in ./cmd/inspect` + latest + "routes" + steps},
		{outside, []string{"routes", "--project-root", root}, `project root "` + root + `" has no Go program in ./cmd/inspect` + latest + "routes" + steps},
		{filepath.Join(root, "internal"), []string{"routes", "--entrypoint", "./inspect"}, `project root ".." has no Go program in ./inspect` + latest + "routes" + other},
		{root, []string{"inspect", "--entrypoint", "./file/inspect"}, `project root "." has no Go program in ./file/inspect` + latest + "inspect" + other},
		{root, []string{"inspect", "--entrypoint", "./a\x1b[31m"}, `project root "." has no Go program in "./a\x1b[31m"` + latest + "inspect" + other},
	} {
		t.Chdir(tc.dir)
		checkFailure(t, tc.args, offlineDependencies(t), 1, "frank: invalid_entrypoint: "+tc.want)
	}
}

func TestUnreadableGoModIsNotAMissingOne(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("go.mod", filepath.Join(dir, "go.mod")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	checkFailure(t, []string{"routes"}, offlineDependencies(t), 2, "frank: usage: cannot look for go.mod in \".\": "+syscall.ELOOP.Error()+"; fix that, or pass --project-root and the folder of a project that can be opened\n")
}

func TestUnreadableFolderAboveIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read every folder")
	}
	above := filepath.Join(t.TempDir(), "above")
	dir := filepath.Join(above, "project", "web")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if err := os.Chmod(above, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(above, 0o700); err != nil {
			t.Error(err)
		}
	})
	checkFailure(t, []string{"routes"}, offlineDependencies(t), 2, "frank: usage: cannot look for go.mod in \"../..\": "+syscall.EACCES.Error()+"; fix that, or pass --project-root and the folder of a project that can be opened\n")
}

func TestNearestGoModFileIsTheProject(t *testing.T) {
	outer := t.TempDir()
	inner := filepath.Join(outer, "inner")
	folder := filepath.Join(outer, "folder")
	for _, dir := range []string{filepath.Join(inner, "web"), filepath.Join(folder, "go.mod")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{outer, inner} {
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, dir, want string }{
		{"nested module", filepath.Join(inner, "web"), ".."},
		{"go.mod is a folder", folder, ".."},
		{"go.mod is a folder inside a folder", filepath.Join(folder, "go.mod"), "../.."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.dir)
			checkFailure(t, []string{"routes"}, offlineDependencies(t), 1, `frank: invalid_entrypoint: project root "`+tc.want+`" has no Go program in ./cmd/inspect`+"\n  run \"go run frankgo.dev/frank/cmd/frank@latest help routes\" to see the program to put there\n"+elsewhereHint+foundRootHint)
		})
	}
}

func nestedProjects(t *testing.T) string {
	t.Helper()
	outer, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(outer, "inner", "internal", "deep"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{outer, filepath.Join(outer, "inner")} {
		if err := os.MkdirAll(filepath.Join(root, "cmd", "inspect"), 0o700); err != nil {
			t.Fatal(err)
		}
		for name, content := range map[string]string{"go.mod": "module example.com/app\n", "cmd/inspect/main.go": "package main\n"} {
			if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return outer
}

func checkBuiltIn(t *testing.T, want, shown string) {
	t.Helper()
	for _, command := range []string{"inspect", "routes"} {
		built := ""
		deps := offlineDependencies(t)
		deps.removeAll = os.RemoveAll
		deps.process = func(_ context.Context, _ string, _ []string, dir string) (processResult, error) {
			built = dir
			return processResult{exit: 1}, nil
		}
		checkFailure(t, []string{command}, deps, 1, "frank: build_failed: inspection adapter build failed\n  run \""+graphRequest{shownRoot: shown}.goCommand()+"build ./cmd/inspect\" to see the full build error\n"+choiceHint(shown, "./cmd/inspect"))
		if built != want {
			t.Errorf("PWD=%s: %s built in %q, want %q", os.Getenv("PWD"), command, built, want)
		}
	}
}

func TestUncleanWorkingDirectoryKeepsTheProject(t *testing.T) {
	inner := filepath.Join(nestedProjects(t), "inner")
	internal := filepath.Join(inner, "internal")
	for _, end := range []string{"", "/", "//", "/.", "/deep/.."} {
		t.Chdir(internal)
		t.Setenv("PWD", internal+end)
		checkBuiltIn(t, inner, "..")
	}
}

func TestFoundFolderIsTheOneThatIsUsed(t *testing.T) {
	outer := nestedProjects(t)
	inner := filepath.Join(outer, "inner")
	elsewhere, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(elsewhere, "link")
	if err := os.Symlink(filepath.Join(inner, "internal", "deep"), link); err != nil {
		t.Fatal(err)
	}
	for _, pwd := range []string{link + "/..", link + "/../", link + "/../deep/.."} {
		t.Chdir(filepath.Join(inner, "internal"))
		t.Setenv("PWD", pwd)
		checkBuiltIn(t, inner, "..")
	}
	t.Chdir(filepath.Join(inner, "internal"))
	found, err := moduleRoot()
	if err != nil || found != (projectDirectory{path: inner, shown: ".."}) {
		t.Errorf("found %+v, %v", found, err)
	}
	gone := projectDirectory{path: filepath.Join(elsewhere, "private"), shown: ".."}
	if _, err := canonicalDirectory(t.Context(), gone); err == nil || err.message != `project root ".." does not exist; pass the project's directory, or go there and pass .` {
		t.Errorf("got %v", err)
	}
}

func TestEntrypointWithoutAProgramIsExplained(t *testing.T) {
	const message = `frank: invalid_entrypoint: project root "." has no Go program in ./cmd/inspect` + "\n  run \"go run frankgo.dev/frank/cmd/frank@latest help "
	const steps = "\" to see the program to put there\n" + elsewhereHint
	for name, file := range map[string]string{
		"empty folder": "",
		"a file":       "cmd/inspect",
		"no Go files":  "cmd/inspect/README.md",
		"only tests":   "cmd/inspect/main_test.go",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if file == "" {
				file = "cmd/inspect/deeper/main.go"
			}
			path := filepath.Join(root, filepath.FromSlash(file))
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{path, filepath.Join(root, "go.mod")} {
				if err := os.WriteFile(path, []byte("module example.com/app\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(root)
			for _, command := range []string{"inspect", "routes"} {
				checkFailure(t, []string{command}, offlineDependencies(t), 1, message+command+steps+foundRootHint)
				checkFailure(t, []string{command, "--project-root", "."}, offlineDependencies(t), 1, message+command+steps)
				checkFailure(t, []string{command, "--entrypoint", "./cmd/inspect"}, offlineDependencies(t), 1, message+command+steps+foundRootHint)
			}
		})
	}
}

func TestLinkedDefaultEntrypointIsRefused(t *testing.T) {
	const program = "package main\n\nfunc main() {}\n"
	const steps = "\n  run \"go run frankgo.dev/frank/cmd/frank@latest help routes\" to see the program to put there\n" + elsewhereHint
	missing := func(link string) string {
		return " has no Go program in ./cmd/inspect, which goes through the link " + link + steps
	}
	linked := func(name string) string {
		return " goes through the link " + name + ", so Frank won't use it by default\n  if you want that program, add --entrypoint ./cmd/inspect\n"
	}
	for _, tc := range []struct {
		name         string
		files        map[string]string
		link, target string
		want         string
	}{
		{"cmd", map[string]string{"other/inspect/main.go": program}, "cmd", "../other", linked("cmd")},
		{"cmd/inspect", map[string]string{"other/main.go": program}, "cmd/inspect", "../../other", linked("cmd/inspect")},
		{"inside the project", map[string]string{"project/cmd/server/main.go": program}, "cmd/inspect", "server", linked("cmd/inspect")},
		{"a file", map[string]string{"other/main.go": program}, "cmd/inspect/main.go", "../../../other/main.go", linked("cmd/inspect/main.go")},
		{"a second file", map[string]string{"project/cmd/inspect/main.go": program, "other/setup.go": "package main\n"}, "cmd/inspect/setup.go", "../../../other/setup.go", linked("cmd/inspect/setup.go")},
		{"an unprintable file", map[string]string{"other/main.go": program}, "cmd/inspect/a\x1b[31m.go", "../../../other/main.go", linked(`"cmd/inspect/a\x1b[31m.go"`)},
		{"broken file", map[string]string{"project/cmd/inspect/main.go": program}, "cmd/inspect/setup.go", "gone.go", linked("cmd/inspect/setup.go")},
		{"loop", nil, "cmd/inspect", "inspect", linked("cmd/inspect")},
		{"broken cmd", nil, "cmd", "../gone", missing("cmd")},
		{"broken cmd/inspect", nil, "cmd/inspect", "gone", missing("cmd/inspect")},
		{"cmd without inspect", map[string]string{"other/main.go": program}, "cmd", "../other", missing("cmd")},
		{"only tests in a linked folder", map[string]string{"other/main_test.go": program}, "cmd/inspect", "../../other", missing("cmd/inspect")},
		{"a linked test and no program", map[string]string{"other/main_test.go": program}, "cmd/inspect/main_test.go", "../../../other/main_test.go", " has no Go program in ./cmd/inspect" + steps},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			root := filepath.Join(parent, "project")
			files := map[string]string{"project/go.mod": "module example.com/app\n", "project/web/web.go": "package web\n"}
			maps.Copy(files, tc.files)
			for name, content := range files {
				path := filepath.Join(parent, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(root, filepath.FromSlash(tc.link))
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tc.target, link); err != nil {
				t.Fatal(err)
			}
			t.Chdir(filepath.Join(root, "web"))
			message, found := `./cmd/inspect in project root ".."`+tc.want, ""
			if strings.HasSuffix(tc.want, steps) {
				message, found = `project root ".."`+tc.want, foundRootHint
			}
			checkFailure(t, []string{"routes"}, offlineDependencies(t), 1, `frank: invalid_entrypoint: `+message+found)
			checkFailure(t, []string{"routes", "--project-root", ".."}, offlineDependencies(t), 1, `frank: invalid_entrypoint: `+message)
		})
	}
}

func TestLinksThatDoNotChangeTheEntrypointAreAccepted(t *testing.T) {
	outer := nestedProjects(t)
	link := filepath.Join(t.TempDir(), "project")
	if err := os.Symlink(outer, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("someone@host.1234", filepath.Join(outer, "cmd", "inspect", ".#main.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("main.go", filepath.Join(outer, "cmd", "inspect", "main_test.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("inspect", filepath.Join(outer, "cmd", "linked")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(outer)
	t.Setenv("PWD", link)
	checkBuiltIn(t, outer, ".")
	built := ""
	deps := offlineDependencies(t)
	deps.removeAll = os.RemoveAll
	deps.process = func(_ context.Context, _ string, args []string, dir string) (processResult, error) {
		built = dir + " " + args[len(args)-1]
		return processResult{exit: 1}, nil
	}
	checkFailure(t, []string{"routes", "--entrypoint", "./cmd/linked"}, deps, 1, "frank: build_failed: inspection adapter build failed\n  run \"go build ./cmd/linked\" to see the full build error\n"+choiceHint(".", "./cmd/linked"))
	if built != outer+" ./cmd/linked" {
		t.Errorf("built %q", built)
	}
}

func TestEveryFailureSaysWhatFrankUsed(t *testing.T) {
	outer := nestedProjects(t)
	invalid := "malformed_envelope: inspection adapter returned an invalid envelope\n" + entrypointHint("frank", commandRoutes)
	const slow = "child_timeout: the entrypoint took longer than 30 seconds, including its build; it must exit by itself, so it must not start a server\n"
	const defaults = "  the project root is \"../..\" and the entrypoint is ./cmd/inspect; to change them, pass --project-root or --entrypoint\n"
	prints := func(text string) dependencies {
		return testDependencies(func(context.Context, string, []string, string) (processResult, error) {
			return processResult{stdout: []byte(text)}, nil
		})
	}
	other := prints("")
	other.readArtifactIdentity = func(context.Context, string) (buildidentity.Identity, error) {
		return buildidentity.Identity{}, errors.New("not Frank")
	}
	stuck := prints("")
	stuck.removeAll = func(path string) error {
		return errors.Join(os.RemoveAll(path), syscall.EBUSY)
	}
	stuck.process = failAt(2, processResult{exit: 1})
	const strange = "./a\x1b[31m"
	strangeFolder := filepath.Join(outer, "inner", strange)
	if err := os.Mkdir(strangeFolder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(strangeFolder, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		flags []string
		deps  dependencies
		want  string
	}{
		{"prints something else", nil, prints("hello\n"), invalid + defaults},
		{"prints an empty object", nil, prints("{}"), "unsupported_schema: inspection adapter returned an invalid envelope\n" + entrypointHint("frank", commandRoutes) + defaults},
		{"another module's program", nil, other, "version_unavailable: Frank CLI and project module identities could not be verified\n  the program that Frank built could not be read; if go builds for another system, run \"unset GOOS GOARCH\", or \"go env -u GOOS GOARCH\" if you set them with go env -w; if not, try again\n" + defaults},
		{"runs past the limit", nil, testDependencies(failAt(2, processResult{timedOut: true})), slow + defaults},
		{"cleanup fails too", nil, stuck, "child_failed: inspection adapter failed\n  run \"go -C ../.. run ./cmd/inspect\" to see its own error\n" + defaults},
		{"typed root", []string{"--project-root", "../../../inner"}, prints("hello\n"), invalid + "  the project root is \"../../../inner\" and the entrypoint is ./cmd/inspect; to change them, pass --project-root or --entrypoint\n"},
		{"typed entrypoint", []string{"--entrypoint", strange}, prints("hello\n"), invalid + "  the project root is \"../..\" and the entrypoint is \"./a\\x1b[31m\"; to change them, pass --project-root or --entrypoint\n"},
		{"both typed", []string{"--project-root", "../..", "--entrypoint", "./cmd/inspect"}, prints("hello\n"), invalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(filepath.Join(outer, "inner", "internal", "deep"))
			checkFailure(t, append([]string{"routes"}, tc.flags...), tc.deps, 1, "frank: "+tc.want)
		})
	}
}
