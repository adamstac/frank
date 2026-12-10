package inspection_test

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"

	"frankgo.dev/frank"
	"frankgo.dev/frank/inspection"
)

func TestEncodeDecodeAndSource(t *testing.T) {
	app, _ := frank.New()
	_ = app.Get("/x", func(*frank.Ctx) error { return nil })
	_ = app.Build()
	envelope, err := inspection.FromApp(context.Background(), app, "..")
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := inspection.Encode(context.Background(), &b, envelope); err != nil {
		t.Fatal(err)
	}
	decoded, err := inspection.Decode(context.Background(), strings.NewReader(b.String()))
	if err != nil || len(decoded.Routes) != 1 {
		t.Fatalf("decode: %#v %v", decoded, err)
	}
	if !strings.HasSuffix(b.String(), "\n") || strings.Contains(decoded.Routes[0].Source.File, "\\") {
		t.Fatalf("canonical: %q", b.String())
	}
	if _, err := inspection.Decode(context.Background(), strings.NewReader(b.String()+"{}")); err == nil {
		t.Fatal("accepted second JSON value")
	}
}

func callerLine() int {
	_, _, line, _ := runtime.Caller(1)
	return line
}

func registerGet(app *frank.App, pattern string) (int, error) {
	return callerLine(), app.Get(pattern, func(*frank.Ctx) error { return nil })
}

func registerGroupGet(group *frank.Group, pattern string) (int, error) {
	return callerLine(), group.Get(pattern, func(*frank.Ctx) error { return nil })
}

func TestRouteSourceIsRegistrationCallSite(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{}
	for _, pattern := range []string{"/helper/a", "/helper/b"} {
		line, err := registerGet(app, pattern)
		if err != nil {
			t.Fatal(err)
		}
		want[pattern] = line
	}
	direct, err := callerLine(), app.Get("/direct", func(*frank.Ctx) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	want["/direct"] = direct
	group, err := app.Group("/g")
	if err != nil {
		t.Fatal(err)
	}
	if want["/g/helper"], err = registerGroupGet(group, "/helper"); err != nil {
		t.Fatal(err)
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	envelope, err := inspection.FromApp(context.Background(), app, "..")
	if err != nil {
		t.Fatal(err)
	}
	if want["/helper/a"] != want["/helper/b"] || want["/helper/a"] == direct {
		t.Fatalf("helper lines %d and %d, direct line %d", want["/helper/a"], want["/helper/b"], direct)
	}
	if len(envelope.Routes) != len(want) {
		t.Fatalf("routes=%#v", envelope.Routes)
	}
	for _, route := range envelope.Routes {
		got := route.Source
		if got.File != "inspection/inspection_test.go" || got.Line != want[route.Pattern] {
			t.Errorf("%s %s source = %s:%d, want inspection/inspection_test.go:%d", route.Method, route.Pattern, got.File, got.Line, want[route.Pattern])
		}
	}
}

func TestValidation(t *testing.T) {
	empty := inspection.Envelope{Schema: string(inspection.SchemaV1), Framework: string(inspection.FrameworkVersion), Routes: []inspection.Route{}, Diagnostics: []inspection.Diagnostic{}}
	data, err := inspection.Canonical(context.Background(), empty)
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"schema\": \"frank.inspect/v1\",\n  \"framework\": \"v0.1.0-alpha.2\",\n  \"routes\": [],\n  \"diagnostics\": []\n}\n"
	if string(data) != want {
		t.Fatalf("%q", data)
	}
	empty.Schema = "future"
	if err := inspection.Validate(empty); err == nil {
		t.Fatal("accepted schema")
	}
}

func TestNilAppDirectorySourceAndInvalidPatterns(t *testing.T) {
	if err := inspection.Encode(context.Background(), nil, inspection.Envelope{}); err == nil {
		t.Fatal("nil writer accepted")
	}
	if _, err := inspection.Decode(context.Background(), nil); err == nil {
		t.Fatal("nil reader accepted")
	}
	if _, err := inspection.FromApp(context.Background(), nil, t.TempDir()); err == nil {
		t.Fatal("nil app accepted")
	} else {
		var protocol *inspection.ProtocolError
		if !errors.As(err, &protocol) || protocol.Code != "invalid_state" {
			t.Fatalf("untyped nil app error: %v", err)
		}
	}
	base := inspection.Envelope{Schema: string(inspection.SchemaV1), Framework: string(inspection.FrameworkVersion), Diagnostics: []inspection.Diagnostic{}}
	for _, pattern := range []string{"/?query", "/#fragment", "/{bad", "/{x...}/tail", "GET /x", "example.com/x"} {
		e := base
		e.Routes = []inspection.Route{{Method: "GET", Pattern: pattern, Source: inspection.Source{File: "x.go", Line: 1}}}
		if err := inspection.Validate(e); err == nil {
			t.Fatalf("accepted invalid pattern %q", pattern)
		}
	}
}

func validEnvelope() inspection.Envelope {
	return inspection.Envelope{
		Schema:    string(inspection.SchemaV1),
		Framework: string(inspection.FrameworkVersion),
		Routes: []inspection.Route{
			{Method: "GET", Pattern: "/a", Name: "", Source: inspection.Source{File: "app.go", Line: 7}, Order: 1},
			{Method: "POST", Pattern: "/a", Name: "create", Source: inspection.Source{File: "cmd/app/app.go", Line: 9}, Order: 0},
			{Method: "GET", Pattern: "/b/{id}", Name: "show", Source: inspection.Source{File: "app.go", Line: 12}, Order: 2},
		},
		Diagnostics: []inspection.Diagnostic{},
	}
}

func TestCanonicalBytesAreStable(t *testing.T) {
	data, err := inspection.Canonical(context.Background(), validEnvelope())
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "schema": "frank.inspect/v1",
  "framework": "v0.1.0-alpha.2",
  "routes": [
    {
      "method": "GET",
      "pattern": "/a",
      "name": "",
      "source": {
        "file": "app.go",
        "line": 7
      },
      "order": 1
    },
    {
      "method": "POST",
      "pattern": "/a",
      "name": "create",
      "source": {
        "file": "cmd/app/app.go",
        "line": 9
      },
      "order": 0
    },
    {
      "method": "GET",
      "pattern": "/b/{id}",
      "name": "show",
      "source": {
        "file": "app.go",
        "line": 12
      },
      "order": 2
    }
  ],
  "diagnostics": []
}
`
	if string(data) != want {
		t.Fatalf("canonical bytes changed:\n%s", data)
	}
	again, err := inspection.Canonical(context.Background(), validEnvelope())
	if err != nil || !bytes.Equal(data, again) {
		t.Fatal("consecutive encodings differ")
	}
	decoded, err := inspection.Decode(context.Background(), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	roundTrip, err := inspection.Canonical(context.Background(), decoded)
	if err != nil || !bytes.Equal(data, roundTrip) {
		t.Fatal("decode then encode is not byte-identical")
	}
}

func TestValidateRejectsContractViolations(t *testing.T) {
	tests := map[string]func(*inspection.Envelope){
		"wrong framework":        func(e *inspection.Envelope) { e.Framework = "v0.2.0" },
		"nil routes":             func(e *inspection.Envelope) { e.Routes = nil },
		"nil diagnostics":        func(e *inspection.Envelope) { e.Diagnostics = nil },
		"diagnostics on success": func(e *inspection.Envelope) { e.Diagnostics = []inspection.Diagnostic{{Code: "x"}} },
		"duplicate route":        func(e *inspection.Envelope) { e.Routes[1] = e.Routes[0] },
		"duplicate name":         func(e *inspection.Envelope) { e.Routes[2].Name = "create" },
		"out of order":           func(e *inspection.Envelope) { e.Routes[0], e.Routes[2] = e.Routes[2], e.Routes[0] },
		"invalid method":         func(e *inspection.Envelope) { e.Routes[0].Method = "G T" },
		"empty method":           func(e *inspection.Envelope) { e.Routes[0].Method = "" },
		"pattern without slash":  func(e *inspection.Envelope) { e.Routes[0].Pattern = "a" },
		"pattern with query":     func(e *inspection.Envelope) { e.Routes[0].Pattern = "/a?x" },
		"absolute source":        func(e *inspection.Envelope) { e.Routes[0].Source.File = "/abs/app.go" },
		"backslash source":       func(e *inspection.Envelope) { e.Routes[0].Source.File = `cmd\app.go` },
		"escaping source":        func(e *inspection.Envelope) { e.Routes[0].Source.File = "../app.go" },
		"unclean source":         func(e *inspection.Envelope) { e.Routes[0].Source.File = "./app.go" },
		"empty source":           func(e *inspection.Envelope) { e.Routes[0].Source.File = "" },
		"zero line":              func(e *inspection.Envelope) { e.Routes[0].Source.Line = 0 },
		"negative order":         func(e *inspection.Envelope) { e.Routes[0].Order = -1 },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			envelope := validEnvelope()
			mutate(&envelope)
			if err := inspection.Validate(envelope); err == nil {
				t.Fatal("violation accepted")
			}
		})
	}
	if err := inspection.Validate(validEnvelope()); err != nil {
		t.Fatalf("valid envelope rejected: %v", err)
	}
}

func TestDecodeIgnoresUnknownFieldsAndRejectsTrailingData(t *testing.T) {
	data, err := inspection.Canonical(context.Background(), validEnvelope())
	if err != nil {
		t.Fatal(err)
	}
	extended := strings.Replace(string(data), `"schema": "frank.inspect/v1",`, `"schema": "frank.inspect/v1", "future": {"x": 1},`, 1)
	extended = strings.Replace(extended, `"order": 1`, `"order": 1, "extra": true`, 1)
	if _, err := inspection.Decode(context.Background(), strings.NewReader(extended)); err != nil {
		t.Fatalf("unknown fields within v1 rejected: %v", err)
	}
	for name, input := range map[string]string{
		"trailing text":  string(data) + "garbage",
		"second value":   string(data) + "{}",
		"not json":       "frank",
		"future schema":  strings.Replace(string(data), "frank.inspect/v1", "frank.inspect/v2", 1),
		"missing arrays": `{"schema":"frank.inspect/v1","framework":"v0.1.0-alpha.2"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := inspection.Decode(context.Background(), strings.NewReader(input)); err == nil {
				t.Fatal("invalid document accepted")
			}
		})
	}
	var protocol *inspection.ProtocolError
	_, err = inspection.Decode(context.Background(), strings.NewReader(strings.Replace(string(data), "frank.inspect/v1", "frank.inspect/v2", 1)))
	if !errors.As(err, &protocol) || protocol.Code != inspection.CodeUnsupportedSchema {
		t.Fatalf("future schema error = %v, want unsupported_schema", err)
	}
}
