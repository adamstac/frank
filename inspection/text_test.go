package inspection

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode"
)

func namedEnvelope(name string) Envelope {
	return Envelope{
		Schema: string(SchemaV1), Framework: string(FrameworkVersion), Diagnostics: []Diagnostic{},
		Routes: []Route{{Method: "GET", Pattern: "/a", Name: name, Source: Source{File: "a.go", Line: 1}}},
	}
}

func TestEncodeEscapesUnprintableCharacters(t *testing.T) {
	envelope := namedEnvelope("\x1b[2K\n\u007f\u0085\u00a0\u00ad\u200b\u202e\u2028\ufeff\U000e0041é😀")
	envelope.Routes[0].Pattern = "/\u202e"
	envelope.Routes[0].Source.File = "b\u2066.go"
	data, err := Canonical(context.Background(), envelope)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"name": "\u001b[2K\n\u007f\u0085\u00a0\u00ad\u200b\u202e\u2028\ufeff\udb40\udc41é😀"`,
		`"pattern": "/\u202e"`,
		`"file": "b\u2066.go"`,
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the document lacks %s: %q", want, data)
		}
	}
	if i := bytes.IndexFunc(data, func(r rune) bool { return r != '\n' && !unicode.IsPrint(r) }); i >= 0 {
		t.Errorf("unprintable character at byte %d of %q", i, data)
	}
	var plain Envelope
	if err := json.Unmarshal(data, &plain); err != nil || !reflect.DeepEqual(plain, envelope) {
		t.Errorf("another reader gets %+v, %v\nwant %+v", plain, err, envelope)
	}
	if decoded, err := Decode(context.Background(), bytes.NewReader(data)); err != nil || !reflect.DeepEqual(decoded, envelope) {
		t.Errorf("Decode = %+v, %v\nwant %+v", decoded, err, envelope)
	}
}

func TestEncodeKeepsPrintableText(t *testing.T) {
	envelope := namedEnvelope(`café menu "x" \ 日本 <&> ` + "\ufffd😀")
	want, err := json.MarshalIndent(envelope, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if got := escapeUnprintable(want); &got[0] != &want[0] || len(got) != len(want) {
		t.Error("printable text was copied")
	}
	got, err := Canonical(context.Background(), envelope)
	if err != nil || string(got) != string(want)+"\n" {
		t.Errorf("got %q, %v\nwant %q", got, err, string(want)+"\n")
	}
}

func TestValidateQuotesUnprintableValues(t *testing.T) {
	const advice = "; use the envelope that this version of Frank's FromApp returns, unchanged"
	for _, tc := range []struct {
		name   string
		change func([]Route)
		want   string
	}{
		{"method", func(r []Route) { r[0].Method = "GET\n" }, `route 1, "GET\n /a", is invalid: its method is not an HTTP token`},
		{"pattern", func(r []Route) { r[0].Pattern = "/\x1b[2K\t" }, `route 1, "GET /\x1b[2K\t", is invalid: its pattern is not a valid path pattern`},
		{"name", func(r []Route) { r[0].Name, r[1].Name = "a\u202e", "a\u202e" }, `route 2, "GET /b", repeats the route name "a\u202e"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			envelope := namedEnvelope("a")
			envelope.Routes = append(envelope.Routes, Route{Method: "GET", Pattern: "/b", Source: Source{File: "a.go", Line: 2}, Order: 1})
			tc.change(envelope.Routes)
			if got := protocolMessage(t, Validate(envelope), CodeMalformedEnvelope); got != tc.want+advice {
				t.Errorf("got  %s\nwant %s", got, tc.want+advice)
			}
		})
	}
}
