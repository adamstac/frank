package inspection

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"frankgo.dev/frank"
)

func protocolMessage(t *testing.T, err error, code Code) string {
	t.Helper()
	var protocol *ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != code {
		t.Fatalf("got %v, want a ProtocolError with code %s", err, code)
	}
	return protocol.Message
}

func TestFromAppSaysHowToFixAnUnusableApp(t *testing.T) {
	_, err := FromApp(context.Background(), nil, ".")
	if got, want := protocolMessage(t, err, CodeInvalidState), "application is nil; pass the *frank.App that your constructor returned, and check its error"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	_, err = FromApp(context.Background(), app, ".")
	if got, want := protocolMessage(t, err, CodeGraphUnbuilt), "application graph is not built; call Build and check its error before FromApp"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestFromAppNamesARouteOutsideTheRoot(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	_, _, line, _ := runtime.Caller(0)
	if err := app.Get("/x", func(*frank.Ctx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	_, err = FromApp(context.Background(), app, t.TempDir())
	want := fmt.Sprintf(`route "GET /x" at messages_test.go:%d is declared outside the project root; pass FromApp the same directory as --project-root, and declare the route in a file under it`, line+1)
	if got := protocolMessage(t, err, CodeInvalidSource); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestSourceErrorsNameTheRouteAndOnlyTheBaseName(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		name   string
		source frank.Source
		want   string
	}{
		{"trimmed path", frank.Source{File: "example.com/private/web.go", Line: 7}, `route "GET /x" at web.go:7 has no absolute source path; build without -trimpath`},
		{"no source", frank.Source{}, `route "GET /x" has no absolute source path; build without -trimpath`},
		{"missing file", frank.Source{File: filepath.Join(root, "private", "web.go"), Line: 7}, `route "GET /x" at web.go:7 has a source file that cannot be found; build and inspect where the source is`},
		{"directory", frank.Source{File: root, Line: 7}, fmt.Sprintf(`route "GET /x" at %s:7 has a source that is not a regular file`, filepath.Base(root))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := normalizeSource(context.Background(), root, frank.Route{Method: "GET", Pattern: "/x", Source: tc.source})
			got := protocolMessage(t, err, CodeInvalidSource)
			if got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
			if strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), root) {
				t.Errorf("error shows a full path: %v", err)
			}
		})
	}
}

func TestValidateNamesTheRoute(t *testing.T) {
	const source = "its source file must be a clean path relative to the project root, with forward slashes"
	for _, tc := range []struct {
		name   string
		mutate func([]Route)
		want   string
	}{
		{"method", func(r []Route) { r[1].Method = "G T" }, `route 2, "G T /b", is invalid: its method is not an HTTP token`},
		{"pattern", func(r []Route) { r[1].Pattern = "b" }, `route 2, "GET b", is invalid: its pattern is not a valid path pattern`},
		{"absolute source", func(r []Route) { r[1].Source.File = "/srv/private/b.go" }, `route 2, "GET /b", is invalid: ` + source},
		{"escaping source", func(r []Route) { r[1].Source.File = "../b.go" }, `route 2, "GET /b", is invalid: ` + source},
		{"line", func(r []Route) { r[1].Source.Line = 0 }, `route 2, "GET /b", is invalid: its source line must be positive`},
		{"order", func(r []Route) { r[1].Order = -1 }, `route 2, "GET /b", is invalid: its order must not be negative`},
		{"duplicate", func(r []Route) { r[2] = r[1] }, `route 3, "GET /b", is a duplicate`},
		{"name", func(r []Route) { r[2].Name = "a" }, `route 3, "GET /c", repeats the route name "a"`},
		{"unsorted", func(r []Route) { r[0], r[1] = r[1], r[0] }, `route 2, "GET /a", is out of order; sort routes by pattern, method, name and order`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routes := []Route{
				{Method: "GET", Pattern: "/a", Name: "a", Source: Source{File: "a.go", Line: 1}},
				{Method: "GET", Pattern: "/b", Source: Source{File: "a.go", Line: 2}, Order: 1},
				{Method: "GET", Pattern: "/c", Source: Source{File: "a.go", Line: 3}, Order: 2},
			}
			tc.mutate(routes)
			err := Validate(Envelope{Schema: string(SchemaV1), Framework: string(FrameworkVersion), Routes: routes, Diagnostics: []Diagnostic{}})
			if got := protocolMessage(t, err, CodeMalformedEnvelope); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}
