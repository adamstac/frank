package inspection_test

import (
	"bytes"
	"context"
	"errors"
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
