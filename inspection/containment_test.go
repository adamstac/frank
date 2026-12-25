package inspection

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"frankgo.dev/frank"
)

func writeSource(t *testing.T, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("package app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

func resolveSource(t *testing.T, root, file string, line int) (Source, error) {
	t.Helper()
	ctx := context.Background()
	resolved, err := canonicalRoot(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	return normalizeSource(ctx, resolved, frank.Route{Source: frank.Source{File: file, Line: line}})
}

func TestSourcesStayInsideTheProject(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(parent, "app")
	for _, file := range []string{"app/routes.go", "app/cmd/web/routes.go", "app/..shared/routes.go", "app-other/routes.go", "outside.go"} {
		writeSource(t, filepath.Join(parent, filepath.FromSlash(file)))
	}
	link(t, filepath.Join(parent, "outside.go"), filepath.Join(root, "linked.go"))
	link(t, filepath.Join(parent, "app-other"), filepath.Join(root, "vendored"))
	link(t, filepath.Join(root, "routes.go"), filepath.Join(root, "alias.go"))
	link(t, root, filepath.Join(parent, "current"))

	t.Chdir(root)

	accepted := []struct{ name, root, file, want string }{
		{"at the root", "app", "app/routes.go", "routes.go"},
		{"in a folder", "app", "app/cmd/web/routes.go", "cmd/web/routes.go"},
		{"folder starting with two dots", "app", "app/..shared/routes.go", "..shared/routes.go"},
		{"link within the project", "app", "app/alias.go", "routes.go"},
		{"linked root", "current", "app/routes.go", "routes.go"},
		{"source through a linked root", "app", "current/routes.go", "routes.go"},
	}
	for _, test := range accepted {
		t.Run(test.name, func(t *testing.T) {
			got, err := resolveSource(t, filepath.Join(parent, test.root), filepath.Join(parent, test.file), 7)
			if want := (Source{File: test.want, Line: 7}); err != nil || got != want {
				t.Fatalf("source = %+v, %v, want %+v", got, err, want)
			}
		})
	}

	refused := []struct {
		name, file string
		line       int
	}{
		{"parent folder", filepath.Join(parent, "outside.go"), 1},
		{"sibling sharing the root's name", filepath.Join(parent, "app-other", "routes.go"), 1},
		{"file link leaving the project", filepath.Join(root, "linked.go"), 1},
		{"folder link leaving the project", filepath.Join(root, "vendored", "routes.go"), 1},
		{"missing file", filepath.Join(root, "missing.go"), 1},
		{"folder", filepath.Join(root, "cmd"), 1},
		{"relative path", "routes.go", 1},
		{"no line", filepath.Join(root, "routes.go"), 0},
	}
	for _, test := range refused {
		t.Run(test.name, func(t *testing.T) {
			got, err := resolveSource(t, root, test.file, test.line)
			var failure *ProtocolError
			if !errors.As(err, &failure) || failure.Code != "invalid_source" || got != (Source{}) {
				t.Fatalf("source = %+v, %v, want invalid_source", got, err)
			}
			if strings.Contains(err.Error(), parent) {
				t.Errorf("text %q contains a private path", err)
			}
			if test.name == "missing file" && !errors.Is(err, fs.ErrNotExist) {
				t.Error("fs.ErrNotExist is not reachable")
			}
		})
	}
}
