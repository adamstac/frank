package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const outsideRootEntrypoint = `package main

import (
	"context"
	"log"
	"os"

	"example.com/shop/web"
	"frankgo.dev/frank"
	"frankgo.dev/frank/inspection"
)

func main() {
	app, err := frank.New()
	if err != nil {
		log.Fatal(err)
	}
	DECLARE
	if err != nil {
		log.Fatal(err)
	}
	if err := app.Build(); err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	graph, err := inspection.FromApp(ctx, app, "ROOT")
	if err != nil {
		log.Fatal(err)
	}
	if err := inspection.Encode(ctx, os.Stdout, graph); err != nil {
		log.Fatal(err)
	}
}
`

func TestFollowingTheOutsideRootAdviceWorks(t *testing.T) {
	moduleRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	module := t.TempDir()
	project := filepath.Join(module, "project")
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(module, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/shop\n\ngo 1.25\n\nrequire frankgo.dev/frank v0.0.0\nreplace frankgo.dev/frank => "+filepath.ToSlash(moduleRoot)+"\n")
	write("web/web.go", `package web

import "frankgo.dev/frank"

func Home(*frank.Ctx) error { return nil }

func Declare(app *frank.App) error { return app.Get("/", Home) }
`)
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOWORK", "off")
	const direct = `err = app.Get("/", web.Home)`
	const advice = `is declared outside the project root; pass FromApp "." and run the entrypoint in the project's root directory, and declare the route in a file under it`
	for _, tc := range []struct{ name, declare, root string }{
		{"wrong FromApp root", direct, "cmd/other"},
		{"helper outside the project", `err = web.Declare(app)`, "."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			save := func(declare, root string) {
				t.Helper()
				write("project/cmd/other/keep.txt", "")
				write("project/cmd/inspect/main.go", strings.NewReplacer("DECLARE", declare, "ROOT", root).Replace(outsideRootEntrypoint))
			}
			save(tc.declare, tc.root)
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			result, err := executeProcess(ctx, "go", []string{"run", "./cmd/inspect"}, project)
			if err == nil || !strings.Contains(string(result.stderr), advice) {
				t.Fatalf("err=%v stderr=%s", err, result.stderr)
			}
			save(direct, ".")
			var stdout, stderr bytes.Buffer
			exit := run(t.Context(), []string{"routes", "--project-root", project, "--entrypoint", "./cmd/inspect"}, &stdout, &stderr, testDependencies(executeProcess))
			if exit != 0 || stderr.Len() != 0 || !strings.Contains(stdout.String(), "cmd/inspect/main.go:") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, stdout.String(), stderr.String())
			}
		})
	}
}
