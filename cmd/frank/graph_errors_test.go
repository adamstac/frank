package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"frankgo.dev/frank/inspection"
)

func TestRouteSourceErrorsNameTheRoute(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(parent, "app")
	outside := filepath.Join(t.TempDir(), "outside.go")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"app/web", "shared"} {
		if err := os.MkdirAll(filepath.Join(parent, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"app/routes.go", "shared/shared.go"} {
		if err := os.WriteFile(filepath.Join(parent, file), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "link.go")); err != nil {
		t.Fatal(err)
	}
	const passRoot = "; pass \".\" to inspection.FromApp\n"
	for file, problem := range map[string]string{
		"web/web.go":       "does not exist in the project root" + passRoot,
		"app/routes.go":    "does not exist in the project root" + passRoot,
		"web":              "is not a regular file" + passRoot,
		"link.go":          "is outside the project root; declare that route in a file inside it\n",
		"shared/shared.go": "does not exist in the project root" + passRoot,
	} {
		data, err := inspection.Canonical(context.Background(), inspection.Envelope{
			Schema: string(inspection.SchemaV1), Framework: string(inspection.FrameworkVersion), Diagnostics: []inspection.Diagnostic{},
			Routes: []inspection.Route{{Method: "GET", Pattern: "/songs/{id}", Source: inspection.Source{File: file, Line: 3}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		runner := func(_ context.Context, name string, _ []string, _ string) (processResult, error) {
			if name == "go" {
				return processResult{}, nil
			}
			return processResult{stdout: data}, nil
		}
		checkFailure(t, []string{"routes", "--project-root", root, "--entrypoint", "./x"}, testDependencies(runner), 1,
			`frank: invalid_source: source "`+file+`" of route "GET /songs/{id}" `+problem)
	}
	escaping := routeSourceError(inspection.Route{Method: "GET", Pattern: "/x", Source: inspection.Source{File: "../private/web.go"}}, "is outside the project root", "declare that route in a file inside it")
	if want := `source of route "GET /x" is outside the project root; declare that route in a file inside it`; escaping.message != want {
		t.Errorf("got  %s\nwant %s", escaping.message, want)
	}
}

func TestAnUnreadableSourceSaysWhy(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder that this user can't open")
	}
	root := t.TempDir()
	folder := filepath.Join(root, "web")
	if err := os.Mkdir(folder, 0o000); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("loop.go", filepath.Join(root, "loop.go")); err != nil {
		t.Fatal(err)
	}
	for file, problem := range map[string]string{"web/web.go": "cannot be read: permission denied", "loop.go": "cannot be read"} {
		envelope := inspection.Envelope{Routes: []inspection.Route{{Method: "GET", Pattern: "/", Source: inspection.Source{File: file, Line: 1}}}}
		want := `source "` + file + `" of route "GET /" ` + problem + "; fix that, then try again"
		if err := validateOutputSources(t.Context(), root, envelope); err == nil || err.code != codeInvalidSource || err.message != want {
			t.Errorf("got %v, want %s", err, want)
		}
	}
}
