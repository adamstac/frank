package main

import (
	"os"
	"path/filepath"
	"testing"
)

const (
	cachePath  = "/nowhere/go-build/dd1e-d/frank"
	toolGoMod  = "module example.com/app\n\ntool frankgo.dev/frank/cmd/frank\n"
	plainGoMod = "module example.com/app\n\nrequire frankgo.dev/frank v0.3.2\n"
)

func enterProject(t *testing.T, goMod string) {
	t.Helper()
	root := t.TempDir()
	if goMod != "" {
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(goMod), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	nested := filepath.Join(root, "web")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(nested)
}

func TestWorkingStart(t *testing.T) {
	for _, tc := range []struct{ name, startedAs, goMod, want string }{
		{"on the PATH", "frank", toolGoMod, startInstalled},
		{"on the PATH outside a module", "frank", "", startInstalled},
		{"tool line", cachePath, toolGoMod, startTool},
		{"tool block", cachePath, "module example.com/app\n\ntool (\n\texample.com/other\n\tfrankgo.dev/frank/cmd/frank // the CLI\n)\n", startTool},
		{"quoted tool", cachePath, "module example.com/app\n\ntool \"frankgo.dev/frank/cmd/frank\"\r\n", startTool},
		{"relative path", "./bin/frank", toolGoMod, startTool},
		{"Windows path", `C:\bin\frank.exe`, toolGoMod, startTool},
		{"no name", "", toolGoMod, startTool},
		{"required, but not a tool", cachePath, plainGoMod, startLatest},
		{"tool in a comment", cachePath, plainGoMod + "// tool frankgo.dev/frank/cmd/frank\n", startLatest},
		{"tool block in a comment", cachePath, plainGoMod + "tool (\n\t// frankgo.dev/frank/cmd/frank\n)\n", startLatest},
		{"other tool", cachePath, plainGoMod + "tool frankgo.dev/frank/cmd/frankly\n", startLatest},
		{"another block after the tools", cachePath, plainGoMod + "tool (\n\texample.com/other\n)\n\nignore (\n\tfrankgo.dev/frank/cmd/frank\n)\n", startLatest},
		{"no module", cachePath, "", startLatest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			enterProject(t, tc.goMod)
			if got := workingStart(tc.startedAs); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestErrorsPrintAStartThatWorks(t *testing.T) {
	for _, tc := range []struct{ name, startedAs, goMod, start string }{
		{"on the PATH", "frank", plainGoMod, "frank"},
		{"go tool", cachePath, toolGoMod, "go tool frank"},
		{"go run", cachePath, plainGoMod, "go run frankgo.dev/frank/cmd/frank@latest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			enterProject(t, tc.goMod)
			deps := offlineDependencies(t)
			deps.startedAs = tc.startedAs
			checkFailure(t, []string{"routes"}, deps, 1, `frank: invalid_entrypoint: project root ".." has no Go program in ./cmd/inspect`+"\n  run \""+tc.start+" help routes\" to see the program to put there\n"+elsewhereHint+foundRootHint)
			for _, usage := range []struct {
				args       []string
				want, help string
			}{
				{nil, "no command given; commands are inspect, routes, dev and version", "help"},
				{[]string{"rotues"}, `unknown command "rotues"; commands are inspect, routes, dev and version`, "help"},
				{[]string{"routes", "-help"}, `unknown help flag "-help"`, "help routes"},
				{[]string{"routes", "-h=1"}, "help flags take no value", "help routes"},
				{[]string{"inspect", "-h", "--format", "json"}, "-h can't be combined with other arguments", "help inspect"},
			} {
				checkFailure(t, usage.args, deps, 2, "frank: usage: "+usage.want+"; run \""+tc.start+" "+usage.help+"\"\n")
			}
		})
	}
	const direct = "  add --project-root and your project's directory\n"
	for startedAs, steps := range map[string]string{
		"frank":   "  run \"frank inspect\" in your project's directory\n  or add --project-root and that directory\n",
		cachePath: direct,
		"./frank": direct,
	} {
		t.Run("no go.mod, started as "+startedAs, func(t *testing.T) {
			enterProject(t, "")
			deps := offlineDependencies(t)
			deps.startedAs = startedAs
			checkFailure(t, []string{"inspect"}, deps, 2, "frank: usage: there is no go.mod in this directory or above it\n"+steps)
		})
	}
}
