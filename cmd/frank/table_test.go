package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"frankgo.dev/frank/inspection"
)

func tableOf(t *testing.T, routes ...inspection.Route) string {
	t.Helper()
	table, err := humanRoutes(inspection.Envelope{Routes: routes})
	if err != nil {
		t.Fatal(err)
	}
	return string(table)
}

func TestRoutesTableQuotesEveryColumn(t *testing.T) {
	source := inspection.Source{File: "a.go", Line: 7}
	for column, tc := range map[string]struct {
		route inspection.Route
		want  string
	}{
		"method":              {inspection.Route{Method: "A\nB", Pattern: "/", Name: "n", Source: source}, "METHOD  PATTERN  NAME  SOURCE\n\"A\\nB\"  /        n     a.go:7\n"},
		"pattern":             {inspection.Route{Method: "GET", Pattern: "/\u202e", Name: "n", Source: source}, "METHOD  PATTERN    NAME  SOURCE\nGET     \"/\\u202e\"  n     a.go:7\n"},
		"name":                {inspection.Route{Method: "GET", Pattern: "/", Name: "a\nb", Source: source}, "METHOD  PATTERN  NAME    SOURCE\nGET     /        \"a\\nb\"  a.go:7\n"},
		"source":              {inspection.Route{Method: "GET", Pattern: "/", Name: "n", Source: inspection.Source{File: "a\nb.go", Line: 7}}, "METHOD  PATTERN  NAME  SOURCE\nGET     /        n     \"a\\nb.go\":7\n"},
		"source with a colon": {inspection.Route{Method: "GET", Pattern: "/", Name: "n", Source: inspection.Source{File: "a.go:3 b.go", Line: 7}}, "METHOD  PATTERN  NAME  SOURCE\nGET     /        n     \"a.go:3 b.go\":7\n"},
		"name with a gap":     {inspection.Route{Method: "GET", Pattern: "/", Name: "a \ufe00 b", Source: source}, "METHOD  PATTERN  NAME     SOURCE\nGET     /        \"a \ufe00 b\"  a.go:7\n"},
	} {
		t.Run(column, func(t *testing.T) {
			if got := tableOf(t, tc.route); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestRoutesTableKeepsOrdinaryValues(t *testing.T) {
	const want = "METHOD    PATTERN     NAME            SOURCE\n" +
		"GET       /           home page       app.go:1\n" +
		"POST      /café/{id}  the \"best\" one  web/my app.go:22\n" +
		"M-SEARCH  /files      a\\b             web/é.go:3\n" +
		"GET       /x                          app.go:4\n"
	got := tableOf(t,
		inspection.Route{Method: "GET", Pattern: "/", Name: "home page", Source: inspection.Source{File: "app.go", Line: 1}},
		inspection.Route{Method: "POST", Pattern: "/café/{id}", Name: `the "best" one`, Source: inspection.Source{File: "web/my app.go", Line: 22}},
		inspection.Route{Method: "M-SEARCH", Pattern: "/files", Name: `a\b`, Source: inspection.Source{File: "web/é.go", Line: 3}},
		inspection.Route{Method: "GET", Pattern: "/x", Source: inspection.Source{File: "app.go", Line: 4}},
	)
	if got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
}

func TestRunPrintsUnusualValuesQuoted(t *testing.T) {
	const file = "a\n\u202eb.go"
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, file), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	document, err := inspection.Canonical(context.Background(), inspection.Envelope{
		Schema: string(inspection.SchemaV1), Framework: string(inspection.FrameworkVersion), Diagnostics: []inspection.Diagnostic{},
		Routes: []inspection.Route{{Method: "GET", Pattern: "/\u202e", Name: "one\ntwo\x1b[2K", Source: inspection.Source{File: file, Line: 7}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]string{
		"routes": "METHOD  PATTERN    NAME               SOURCE\n" +
			"GET     \"/\\u202e\"  \"one\\ntwo\\x1b[2K\"  \"a\\n\\u202eb.go\":7\n",
		"inspect": `{
  "schema": "frank.inspect/v1",
  "framework": "v0.1.0-alpha.2",
  "routes": [
    {
      "method": "GET",
      "pattern": "/\u202e",
      "name": "one\ntwo\u001b[2K",
      "source": {
        "file": "a\n\u202eb.go",
        "line": 7
      },
      "order": 0
    }
  ],
  "diagnostics": []
}
`,
	} {
		t.Run(command, func(t *testing.T) {
			runner := func(_ context.Context, name string, _ []string, _ string) (processResult, error) {
				if name == "go" {
					return processResult{}, nil
				}
				return processResult{stdout: document}, nil
			}
			var stdout, stderr bytes.Buffer
			exit := run(context.Background(), []string{command, "--project-root", root, "--entrypoint", "./cmd/inspect"}, &stdout, &stderr, testDependencies(runner))
			if exit != 0 || stderr.Len() != 0 || stdout.String() != want {
				t.Errorf("exit=%d stderr=%q\ngot  %q\nwant %q", exit, stderr.String(), stdout.String(), want)
			}
		})
	}
}

func TestRouteSourceErrorsQuoteUnprintableValues(t *testing.T) {
	envelope := inspection.Envelope{Routes: []inspection.Route{{Method: "GET", Pattern: "/\u202e", Source: inspection.Source{File: "a\nb.go", Line: 7}}}}
	err := validateOutputSources(context.Background(), t.TempDir(), envelope)
	const want = `source "a\nb.go" of route "GET /\u202e" does not exist in the project root; pass "." to inspection.FromApp`
	if err == nil || err.message != want {
		t.Errorf("error = %v\nwant %s", err, want)
	}
}

func TestLinkedEntrypointQuotesUnusualFileNames(t *testing.T) {
	for file, shown := range map[string]string{
		"my café.go":     "cmd/inspect/my café.go",
		"a  b.go":        `"cmd/inspect/a  b.go"`,
		"a\u2800b.go":    "\"cmd/inspect/a\u2800b.go\"",
		"a \ufe00 b.go":  "\"cmd/inspect/a \ufe00 b.go\"",
		"a.go: ready.go": `"cmd/inspect/a.go: ready.go"`,
	} {
		root := t.TempDir()
		folder := filepath.Join(root, "cmd", "inspect")
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("main.go", filepath.Join(folder, file)); err != nil {
			t.Fatal(err)
		}
		err := linkedEntrypoint(root, ".")
		want := `./cmd/inspect in project root "." goes through the link ` + shown + ", so Frank won't use it by default"
		if err == nil || err.message != want {
			t.Errorf("%q: error = %v\nwant %s", file, err, want)
		}
	}
}
