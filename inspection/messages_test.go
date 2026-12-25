package inspection

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	want := fmt.Sprintf(`route "GET /x" at messages_test.go:%d is declared outside the project root; pass FromApp "." and run the entrypoint in the project's root directory, and declare the route in a file under it`, line+1)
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
		{"directory", frank.Source{File: root, Line: 7}, fmt.Sprintf(`route "GET /x" at %s:7 has a source that is not a regular file; build and inspect where the source is`, filepath.Base(root))},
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
	const source = "its source file must be a clean path relative to the project root, with forward slashes; use the envelope that this version of Frank's FromApp returns, unchanged"
	for _, tc := range []struct {
		name   string
		mutate func([]Route)
		want   string
	}{
		{"method", func(r []Route) { r[1].Method = "G T" }, `route 2, "G T /b", is invalid: its method is not an HTTP token; use the envelope that this version of Frank's FromApp returns, unchanged`},
		{"pattern", func(r []Route) { r[1].Pattern = "b" }, `route 2, "GET b", is invalid: its pattern is not a valid path pattern; use the envelope that this version of Frank's FromApp returns, unchanged`},
		{"absolute source", func(r []Route) { r[1].Source.File = "/srv/private/b.go" }, `route 2, "GET /b", is invalid: ` + source},
		{"escaping source", func(r []Route) { r[1].Source.File = "../b.go" }, `route 2, "GET /b", is invalid: ` + source},
		{"line", func(r []Route) { r[1].Source.Line = 0 }, `route 2, "GET /b", is invalid: its source line must be positive; use the envelope that this version of Frank's FromApp returns, unchanged`},
		{"order", func(r []Route) { r[1].Order = -1 }, `route 2, "GET /b", is invalid: its order must not be negative; use the envelope that this version of Frank's FromApp returns, unchanged`},
		{"duplicate", func(r []Route) { r[2] = r[1] }, `route 3, "GET /b", is a duplicate; use the envelope that this version of Frank's FromApp returns, unchanged`},
		{"name", func(r []Route) { r[2].Name = "a" }, `route 3, "GET /c", repeats the route name "a"; use the envelope that this version of Frank's FromApp returns, unchanged`},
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

func TestFromAppSaysWhatProjectRootToPass(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	const advice = `; pass FromApp "." and run the entrypoint in the project's root directory`
	for root, want := range map[string]string{
		"":                 "project root is required",
		"nope":             "project root does not exist",
		"messages_test.go": "project root is not a directory",
	} {
		_, err := FromApp(context.Background(), app, root)
		if got := protocolMessage(t, err, CodeInvalidSource); got != want+advice {
			t.Errorf("%q\ngot  %s\nwant %s", root, got, want+advice)
		}
	}
}

func TestDecodeSaysWhatTheEntrypointMustWrite(t *testing.T) {
	envelope, err := Canonical(context.Background(), Envelope{Schema: string(SchemaV1), Framework: string(FrameworkVersion), Routes: []Route{}, Diagnostics: []Diagnostic{}})
	if err != nil {
		t.Fatal(err)
	}
	const (
		invalid  = "invalid inspection envelope; the entrypoint must write only Encode's output to standard output"
		trailing = "inspection envelope has trailing data; the entrypoint must write only Encode's output to standard output"
		schema   = `unsupported inspection schema; this Frank reads "frank.inspect/v1"; use the envelope that this version of Frank's FromApp returns, unchanged`
	)
	for _, tc := range []struct {
		output string
		code   Code
		want   string
	}{
		{"", CodeMalformedEnvelope, invalid},
		{"starting\n" + string(envelope), CodeMalformedEnvelope, invalid},
		{string(envelope) + "done\n", CodeMalformedEnvelope, trailing},
		{"{}", CodeUnsupportedSchema, schema},
		{strings.Replace(string(envelope), "inspect/v1", "inspect/v2", 1), CodeUnsupportedSchema, schema},
	} {
		_, err := Decode(context.Background(), strings.NewReader(tc.output))
		if got := protocolMessage(t, err, tc.code); got != tc.want {
			t.Errorf("Decode(%.20q)\ngot  %s\nwant %s", tc.output, got, tc.want)
		}
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestInspectionErrorsSayWhatToDo(t *testing.T) {
	envelope := func() Envelope {
		return Envelope{Schema: string(SchemaV1), Framework: string(FrameworkVersion), Routes: []Route{}, Diagnostics: []Diagnostic{}}
	}
	encoded, err := Canonical(context.Background(), envelope())
	if err != nil {
		t.Fatal(err)
	}
	withoutArrays, withDiagnostics := envelope(), envelope()
	withoutArrays.Routes = nil
	withDiagnostics.Diagnostics = []Diagnostic{{}}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	decode := func(ctx context.Context, r io.Reader) error { _, err := Decode(ctx, r); return err }
	const advice = "; use the envelope that this version of Frank's FromApp returns, unchanged"
	var none context.Context
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"arrays":      {Validate(withoutArrays), "invalid framework or missing arrays" + advice},
		"diagnostics": {Validate(withDiagnostics), "successful envelope contains diagnostics" + advice},
		"nil writer":  {Encode(context.Background(), nil, envelope()), "writer is required; pass one such as os.Stdout"},
		"write":       {Encode(context.Background(), brokenWriter{}, envelope()), "cannot write envelope; check that the writer, usually standard output, is still open and has space"},
		"nil reader":  {decode(context.Background(), nil), "reader is required; pass the entrypoint's standard output"},
		"nil context": {decode(none, strings.NewReader("")), "context is required; pass one such as context.Background()"},
		"canceled":    {decode(canceled, strings.NewReader("")), "inspection canceled, because its context ended; pass one that lasts until it finishes"},
	} {
		var fault *ProtocolError
		if !errors.As(tc.err, &fault) || fault.Message != tc.want {
			t.Errorf("%s\ngot  %v\nwant %s", name, tc.err, tc.want)
		}
	}
	err = decode(context.Background(), strings.NewReader(string(encoded)+"{}"))
	if cause := errors.Unwrap(err); cause == nil || cause.Error() != "decode trailing envelope data: another JSON value follows" {
		t.Errorf("second value: %v, caused by %v", err, cause)
	}
}
