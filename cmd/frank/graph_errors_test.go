package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"frankgo.dev/frank/inspection"
)

func TestRouteSourceErrorsNameTheRoute(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.go")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "web"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link.go")); err != nil {
		t.Fatal(err)
	}
	const next = "; pass inspection.FromApp the same directory as --project-root\n"
	for file, problem := range map[string]string{
		"web/web.go": "does not exist in the project root",
		"web":        "is not a regular file",
		"link.go":    "is outside the project root",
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
			`frank: invalid_source: source "`+file+`" of route "GET /songs/{id}" `+problem+next)
	}
	escaping := routeSourceError(inspection.Route{Method: "GET", Pattern: "/x", Source: inspection.Source{File: "../private/web.go"}}, "is outside the project root")
	if want := `source of route "GET /x" is outside the project root; pass inspection.FromApp the same directory as --project-root`; escaping.message != want {
		t.Errorf("got  %s\nwant %s", escaping.message, want)
	}
}
