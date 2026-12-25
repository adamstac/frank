package inspection_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"frankgo.dev/frank"
	"frankgo.dev/frank/inspection"
)

func requireCode(t *testing.T, err error, code inspection.Code) {
	t.Helper()
	var failure *inspection.ProtocolError
	if !errors.As(err, &failure) || failure.Code != code {
		t.Fatalf("error = %v, want a *inspection.ProtocolError with code %s", err, code)
	}
	if want := string(code) + ": " + failure.Message; failure.Error() != want {
		t.Fatalf("text = %q, want %q", failure.Error(), want)
	}
}

func noContent(*frank.Ctx) error { return nil }

func builtApp(t *testing.T) *frank.App {
	t.Helper()
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/admin", frank.NamePrefix("admin."))
	if err != nil {
		t.Fatal(err)
	}
	err = errors.Join(
		app.Post("/notes", noContent, frank.Name("notes.create")),
		app.Get("/notes", noContent),
		group.Delete("/notes/{id}", noContent, frank.Name("notes.delete")),
		app.Build(),
	)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestFromAppReportsTheBuiltRoutes(t *testing.T) {
	app := builtApp(t)
	link := filepath.Join(t.TempDir(), "project")
	module, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(module, link); err != nil {
		t.Fatal(err)
	}
	built, err := app.Routes()
	if err != nil {
		t.Fatal(err)
	}
	want := []inspection.Route{
		{Method: "DELETE", Pattern: "/admin/notes/{id}", Name: "admin.notes.delete"},
		{Method: "GET", Pattern: "/notes"},
		{Method: "POST", Pattern: "/notes", Name: "notes.create"},
	}
	for i := range want {
		want[i].Order = built[i].Order
		want[i].Source = inspection.Source{File: "inspection/protocol_test.go", Line: built[i].Source.Line}
	}
	for name, root := range map[string]string{"relative root": "..", "absolute root": module, "linked root": link} {
		t.Run(name, func(t *testing.T) {
			envelope, err := inspection.FromApp(context.Background(), app, root)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(envelope.Routes, want) {
				t.Errorf("routes = %+v\nwant %+v", envelope.Routes, want)
			}
		})
	}
}

func TestFromAppRefusals(t *testing.T) {
	app := builtApp(t)
	unbuilt, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	failed, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(failed.Get("/x", noContent), failed.Get("/x", noContent)); err != nil {
		t.Fatal(err)
	}
	if err := failed.Build(); err == nil {
		t.Fatal("duplicate routes built")
	}
	ctx := context.Background()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	outside := t.TempDir()

	tests := []struct {
		name  string
		ctx   context.Context
		app   *frank.App
		root  string
		code  inspection.Code
		cause error
	}{
		{"no context", nil, app, "..", "invalid_state", nil},
		{"canceled context", canceled, app, "..", "invalid_state", context.Canceled},
		{"nil app", ctx, nil, "..", "invalid_state", nil},
		{"unbuilt app", ctx, unbuilt, "..", "graph_unbuilt", nil},
		{"failed app", ctx, failed, "..", "graph_unbuilt", nil},
		{"empty root", ctx, app, "", "invalid_source", nil},
		{"missing root", ctx, app, filepath.Join(outside, "absent"), "invalid_source", fs.ErrNotExist},
		{"file as root", ctx, app, "protocol_test.go", "invalid_source", nil},
		{"root without the sources", ctx, app, outside, "invalid_source", nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			envelope, err := inspection.FromApp(test.ctx, test.app, test.root)
			requireCode(t, err, test.code)
			if test.cause != nil && !errors.Is(err, test.cause) {
				t.Errorf("cause %v is not reachable", test.cause)
			}
			var state *frank.StateError
			if test.code == "graph_unbuilt" && !errors.As(err, &state) {
				t.Error("the app's *frank.StateError is not reachable")
			}
			if !reflect.DeepEqual(envelope, inspection.Envelope{}) {
				t.Errorf("envelope = %+v, want none", envelope)
			}
		})
	}
}

func TestInvalidEnvelopesAreRefusedEverywhere(t *testing.T) {
	tests := []struct {
		name   string
		code   inspection.Code
		change func(*inspection.Envelope)
	}{
		{"newer schema and shape", "unsupported_schema", func(e *inspection.Envelope) { *e = inspection.Envelope{Schema: "frank.inspect/v2"} }},
		{"framework", "malformed_envelope", func(e *inspection.Envelope) { e.Framework = "v0.2.0" }},
		{"nil routes", "malformed_envelope", func(e *inspection.Envelope) { e.Routes = nil }},
		{"nil diagnostics", "malformed_envelope", func(e *inspection.Envelope) { e.Diagnostics = nil }},
		{"duplicate route", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[1].Method = "GET" }},
		{"duplicate name", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[2].Name = "create" }},
		{"methods out of order", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[0], e.Routes[1] = e.Routes[1], e.Routes[0] }},
		{"first patterns out of order", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[0].Pattern = "/z"; e.Routes = e.Routes[:2] }},
		{"last patterns out of order", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[2].Pattern = "/" }},
		{"method with an accent", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[0].Method = "GÉT" }},
		{"method with a slash", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[0].Method = "GET/" }},
		{"method with a newline", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[0].Method = "GET\n" }},
		{"pattern with a space", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[2].Pattern = "/b c" }},
		{"pattern with a newline", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[2].Pattern = "/b\n" }},
		{"repeated wildcard", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[2].Pattern = "/b/{id}/{id}" }},
		{"parent as source", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[0].Source.File = ".." }},
		{"source outside the root", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[0].Source.File = "../app.go" }},
		{"absolute source", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[0].Source.File = "/app.go" }},
		{"line 0", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[0].Source.Line = 0 }},
		{"negative order", "malformed_envelope", func(e *inspection.Envelope) { e.Routes[0].Order = -1 }},
	}
	ctx := context.Background()
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			envelope := validEnvelope()
			test.change(&envelope)
			requireCode(t, inspection.Validate(envelope), test.code)

			var written bytes.Buffer
			requireCode(t, inspection.Encode(ctx, &written, envelope), test.code)
			if written.Len() != 0 {
				t.Errorf("Encode wrote %q", written.String())
			}
			data, err := inspection.Canonical(ctx, envelope)
			requireCode(t, err, test.code)
			if len(data) != 0 {
				t.Errorf("Canonical returned %q", data)
			}
			document, err := json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
			_, err = inspection.Decode(ctx, bytes.NewReader(document))
			requireCode(t, err, test.code)
		})
	}
}

func TestValidateAcceptsUnusualRoutes(t *testing.T) {
	envelope := validEnvelope()
	source := inspection.Source{File: "..shared/routes.go", Line: 1}
	envelope.Routes = []inspection.Route{
		{Method: "GET", Pattern: "/", Name: "z", Source: source},
		{Method: "M-SEARCH", Pattern: "/", Name: "a", Source: source, Order: 1},
		{Method: "GET", Pattern: "/files/{path...}", Source: source, Order: 3},
		{Method: "GET", Pattern: "/{$}", Source: source, Order: 2},
	}
	if err := inspection.Validate(envelope); err != nil {
		t.Fatal(err)
	}
}

func TestCanceledContextReadsAndWritesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var written bytes.Buffer
	document := strings.NewReader("{}")
	_, decodeErr := inspection.Decode(ctx, document)
	_, canonicalErr := inspection.Canonical(ctx, validEnvelope())
	for name, err := range map[string]error{
		"Encode":    inspection.Encode(ctx, &written, validEnvelope()),
		"Decode":    decodeErr,
		"Canonical": canonicalErr,
	} {
		t.Run(name, func(t *testing.T) {
			requireCode(t, err, "invalid_state")
			if !errors.Is(err, context.Canceled) {
				t.Error("context.Canceled is not reachable")
			}
		})
	}
	if written.Len() != 0 || document.Len() != 2 {
		t.Errorf("wrote %d bytes and left %d unread, want 0 and 2", written.Len(), document.Len())
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestWriteFailureKeepsItsCausePrivate(t *testing.T) {
	full := errors.New("private disk cause")
	err := inspection.Encode(context.Background(), failingWriter{full}, validEnvelope())
	requireCode(t, err, "write_failed")
	if !errors.Is(err, full) {
		t.Error("the writer's error is not reachable")
	}
	if strings.Contains(err.Error(), full.Error()) {
		t.Errorf("text %q contains the cause", err)
	}
}

func TestDecodeReportsUnreadableDocuments(t *testing.T) {
	data, err := inspection.Canonical(context.Background(), validEnvelope())
	if err != nil {
		t.Fatal(err)
	}
	lost := errors.New("private read cause")
	tests := []struct {
		name   string
		reader io.Reader
		cause  error
	}{
		{"empty", strings.NewReader(""), io.EOF},
		{"cut off", bytes.NewReader(data[:len(data)/2]), io.ErrUnexpectedEOF},
		{"second document", io.MultiReader(bytes.NewReader(data), bytes.NewReader(data)), nil},
		{"trailing text", io.MultiReader(bytes.NewReader(data), strings.NewReader("text")), nil},
		{"failed read", iotest.ErrReader(lost), lost},
		{"failed read after the document", io.MultiReader(bytes.NewReader(data), iotest.ErrReader(lost)), lost},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			envelope, err := inspection.Decode(context.Background(), test.reader)
			requireCode(t, err, "malformed_envelope")
			if test.cause != nil && !errors.Is(err, test.cause) {
				t.Errorf("cause %v is not reachable", test.cause)
			}
			if !reflect.DeepEqual(envelope, inspection.Envelope{}) {
				t.Errorf("envelope = %+v, want none", envelope)
			}
		})
	}
}

func TestNilProtocolErrorIsSafe(t *testing.T) {
	var failure *inspection.ProtocolError
	if text := failure.Error(); !strings.Contains(text, "inspection.ProtocolError") {
		t.Errorf("text = %q, want the type's name", text)
	}
	if cause := failure.Unwrap(); cause != nil {
		t.Errorf("cause = %v", cause)
	}
}
