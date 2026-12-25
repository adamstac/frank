package main

import (
	"bytes"
	"context"
	"go/doc/comment"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func packageExample(t *testing.T, file, marker string) string {
	t.Helper()
	source, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ParseComments|parser.PackageClauseOnly)
	if err != nil {
		t.Fatal(err)
	}
	var documentation comment.Parser
	for _, block := range documentation.Parse(source.Doc.Text()).Content {
		if code, ok := block.(*comment.Code); ok && strings.Contains(code.Text, marker) {
			return code.Text
		}
	}
	t.Fatalf("%s documents no example with %q", file, marker)
	return ""
}

func TestHelpAndPackageDocumentationShowOneEntrypoint(t *testing.T) {
	var dedented strings.Builder
	for line := range strings.Lines(entrypointHelp) {
		line = strings.TrimPrefix(line, "  ")
		text := strings.TrimLeft(line, " ")
		dedented.WriteString(strings.Repeat("\t", (len(line)-len(text))/2) + text)
	}
	for _, file := range []string{"main.go", filepath.Join("..", "..", "inspection", "inspection.go")} {
		if got := packageExample(t, file, "package main"); got != dedented.String() {
			t.Errorf("the help and the documentation in %s differ:\n%s\n%s", file, dedented.String(), got)
		}
	}
	for _, command := range []command{commandInspect, commandRoutes} {
		for _, want := range []string{entrypointHelp, "cmd/inspect/main.go", "JSON fields:", "Exit status:\n  0 ", "\n  1 ", "\n  2 ", "frank: <code>: <message>"} {
			if !strings.Contains(commandHelp[string(command)], want) {
				t.Errorf("%s help lacks %q", command, want)
			}
		}
	}
}

func TestDocumentedExamplesCompileAndRun(t *testing.T) {
	moduleRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	web := `package web

import (
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http/httptest"

	"frankgo.dev/frank"
	"frankgo.dev/frank/view"
)

` + packageExample(t, filepath.Join(moduleRoot, "view", "view.go"), "view.New") + `
func NewApp() (*frank.App, error) {
` + packageExample(t, filepath.Join(moduleRoot, "frank.go"), "frank.WithErrorHandler") + `
	if err != nil {
		return nil, err
	}
	renderer, err := newRenderer()
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"orders.html", "shelf"} {
		if err := renderer.Render(httptest.NewRecorder(), 200, name, nil); err != nil {
			return nil, err
		}
	}
	if err := app.Get("/orders", func(c *frank.Ctx) error {
		return renderer.Render(c.Response, 200, "orders.html", nil)
	}, frank.Name("orders")); err != nil {
		return nil, err
	}
	return app, app.Build()
}
`
	root := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":                    "module example.com/shop\n\ngo 1.25\n\nrequire frankgo.dev/frank v0.0.0\nreplace frankgo.dev/frank => " + filepath.ToSlash(moduleRoot) + "\n",
		"cmd/inspect/main.go":       packageExample(t, "main.go", "package main"),
		"web/web.go":                web,
		"web/templates/orders.html": `{{define "shelf"}}shelf{{end}}orders`,
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOWORK", "off")
	deps := testDependencies(func(ctx context.Context, name string, args []string, dir string) (processResult, error) {
		result, err := executeProcess(ctx, name, args, dir)
		if err != nil {
			t.Logf("%s: %v\n%s", name, err, result.stderr)
		}
		return result, err
	})
	var stdout, stderr bytes.Buffer
	exit := run(t.Context(), []string{"routes", "--project-root", root, "--entrypoint", "./cmd/inspect"}, &stdout, &stderr, deps)
	if exit != 0 || stderr.Len() != 0 || !strings.Contains(stdout.String(), "/orders") || !strings.Contains(stdout.String(), "web/web.go:") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, stdout.String(), stderr.String())
	}
}
