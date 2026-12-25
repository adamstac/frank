package inspection

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

const keysDocument = `{"schema":"frank.inspect/v1","framework":"v0.1.0-alpha.2","routes":[{"method":"GET","pattern":"/a","name":"a","source":{"file":"a.go","line":1},"order":0}],"diagnostics":[]}`

func changed(t *testing.T, old, replacement string) string {
	t.Helper()
	if strings.Count(keysDocument, old) != 1 {
		t.Fatalf("the document must hold %s once", old)
	}
	return strings.Replace(keysDocument, old, replacement, 1)
}

func TestDecodeRequiresUnambiguousKeys(t *testing.T) {
	const diagnostic = `"diagnostics":[{"code":"c","message":"m","source":{"file":"a.go","line":1},"order":0}]`
	inDiagnostic := func(old, replacement string) string {
		return changed(t, `"diagnostics":[]`, strings.Replace(diagnostic, old, replacement, 1))
	}
	for _, tc := range []struct{ name, document, want string }{
		{"repeated in the envelope", changed(t, `"diagnostics":[]`, `"diagnostics":[],"routes":[]`), `an object repeats the key "routes"`},
		{"repeated in a route", changed(t, `"order":0`, `"order":0,"name":"a"`), `an object repeats the key "name"`},
		{"repeated in a source", changed(t, `"line":1`, `"line":1,"line":1`), `an object repeats the key "line"`},
		{"repeated in a diagnostic", inDiagnostic(`"order":0`, `"order":0,"code":"c"`), `an object repeats the key "code"`},
		{"repeated in a diagnostic's source", inDiagnostic(`"line":1`, `"line":1,"file":"a.go"`), `an object repeats the key "file"`},
		{"repeated with an escape", changed(t, `"diagnostics":[]`, `"diagnostics":[],"r\u006futes":[]`), `an object repeats the key "routes"`},
		{"repeated unknown key", changed(t, `{"schema"`, `{"x":1,"x":1,"schema"`), `an object repeats the key "x"`},
		{"repeated inside an unknown field", changed(t, `{"schema"`, `{"x":[[{"y":{"z":1,"z":2}}]],"schema"`), `an object repeats the key "z"`},
		{"repeated inside a route's unknown field", changed(t, `"order":0`, `"order":0,"x":{"y":1,"y":1}`), `an object repeats the key "y"`},
		{"repeated empty key", changed(t, `{"schema"`, `{"":1,"":1,"schema"`), `an object repeats the key ""`},
		{"unprintable key", changed(t, `{"schema"`, `{"\u202e\n":1,"\u202e\n":1,"schema"`), `an object repeats the key "\u202e\n"`},
		{"case in the envelope", changed(t, `"diagnostics":[]`, `"diagnostics":[],"ROUTES":[]`), `the key "ROUTES" must be written as "routes"`},
		{"case alone", changed(t, `"schema"`, `"Schema"`), `the key "Schema" must be written as "schema"`},
		{"case of a letter outside ASCII", changed(t, `"schema"`, `"ſchema"`), `the key "ſchema" must be written as "schema"`},
		{"case in a route", changed(t, `"order":0`, `"order":0,"Name":"b"`), `the key "Name" must be written as "name"`},
		{"case in a source", changed(t, `"line":1`, `"line":1,"File":"b.go"`), `the key "File" must be written as "file"`},
		{"case in a diagnostic", inDiagnostic(`"message"`, `"Message"`), `the key "Message" must be written as "message"`},
		{"case in a diagnostic's source", inDiagnostic(`"file"`, `"FILE"`), `the key "FILE" must be written as "file"`},
		{"before the schema", changed(t, `"schema":"frank.inspect/v1"`, `"schema":"frank.inspect/v2","SCHEMA":"frank.inspect/v1"`), `the key "SCHEMA" must be written as "schema"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			envelope, err := Decode(context.Background(), strings.NewReader(tc.document))
			want := tc.want + "; use the envelope that this version of Frank's FromApp returns, unchanged"
			if got := protocolMessage(t, err, CodeMalformedEnvelope); got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
			if !reflect.DeepEqual(envelope, Envelope{}) {
				t.Errorf("envelope = %+v, want none", envelope)
			}
		})
	}
}

func TestDecodeIgnoresUnknownKeys(t *testing.T) {
	want, err := Decode(context.Background(), strings.NewReader(keysDocument))
	if err != nil {
		t.Fatal(err)
	}
	if len(want.Routes) != 1 || want.Routes[0].Name != "a" {
		t.Fatalf("envelope = %+v", want)
	}
	for name, document := range map[string]string{
		"new fields":                     changed(t, `"order":0`, `"order":0,"tags":["a","a"],"x":null`),
		"fields that differ by case":     changed(t, `{"schema"`, `{"x":1,"X":2,"schema"`),
		"v1 names inside another object": changed(t, `{"schema"`, `{"x":{"ROUTES":1,"routes":2,"Schema":3},"schema"`),
		"v1 names of other objects":      changed(t, `{"schema"`, `{"Method":1,"FILE":2,"schema"`),
		"one key in sibling objects":     changed(t, `{"schema"`, `{"x":[{"y":1},{"y":1}],"y":1,"schema"`),
		"a number beyond float64":        changed(t, `{"schema"`, `{"x":[1e999,-1e999],"schema"`),
		"space around the document":      " \n" + keysDocument + "\n\t",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Decode(context.Background(), strings.NewReader(document))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got  %+v\nwant %+v", got, want)
			}
		})
	}
}

type cancelOnRead struct {
	io.Reader
	cancel context.CancelFunc
}

func (r cancelOnRead) Read(data []byte) (int, error) {
	r.cancel()
	return r.Reader.Read(data)
}

func TestDecodeReportsOtherFailuresBeforeKeys(t *testing.T) {
	const output = "; the entrypoint must write only Encode's output to standard output"
	repeated := changed(t, `{"schema"`, `{"x":1,"x":1,"schema"`)
	for _, tc := range []struct {
		name, document, want string
		cancel               bool
		code                 Code
	}{
		{"syntax", repeated[:len(repeated)-1], "invalid inspection envelope" + output, false, CodeMalformedEnvelope},
		{"type", strings.Replace(repeated, `"line":1`, `"line":"1"`, 1), "invalid inspection envelope" + output, false, CodeMalformedEnvelope},
		{"type and cancellation", "1", "invalid inspection envelope" + output, true, CodeMalformedEnvelope},
		{"cancellation", repeated + "{}", "inspection canceled, because its context ended; pass one that lasts until it finishes", true, CodeInvalidState},
		{"trailing data", repeated + "{}", "inspection envelope has trailing data" + output, false, CodeMalformedEnvelope},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var reader io.Reader = strings.NewReader(tc.document)
			if tc.cancel {
				reader = cancelOnRead{reader, cancel}
			}
			_, err := Decode(ctx, reader)
			if got := protocolMessage(t, err, tc.code); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestDecodeLimitsNesting(t *testing.T) {
	nested := func(depth int) string {
		return changed(t, `{"schema"`, `{"x":`+strings.Repeat("[", depth)+strings.Repeat("]", depth)+`,"schema"`)
	}

	if _, err := Decode(context.Background(), strings.NewReader(nested(9_999))); err != nil {
		t.Errorf("10,000 levels: %v", err)
	}
	_, err := Decode(context.Background(), strings.NewReader(nested(10_000)))
	if got, want := protocolMessage(t, err, CodeMalformedEnvelope), "invalid inspection envelope; the entrypoint must write only Encode's output to standard output"; got != want {
		t.Errorf("10,001 levels: got %s, want %s", got, want)
	}
}

func TestCancellationWaitsForTheReader(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, writer := io.Pipe()
	failure := make(chan error, 1)
	go func() {
		_, err := Decode(ctx, reader)
		_ = reader.Close()
		failure <- err
	}()

	if _, err := io.WriteString(writer, "{"); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := io.WriteString(writer, keysDocument[1:]); err != nil {
		t.Fatalf("Decode stopped reading: %v", err)
	}
	if err := <-failure; !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want %v", err, context.Canceled)
	}
}

func TestV1KeysMatchTheEnvelope(t *testing.T) {
	var fromTags func(reflect.Type) v1Keys
	fromTags = func(typ reflect.Type) v1Keys {
		if typ.Kind() == reflect.Slice {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct {
			return nil
		}
		keys := v1Keys{}
		for i := range typ.NumField() {
			field := typ.Field(i)
			keys[field.Tag.Get("json")] = fromTags(field.Type)
		}
		return keys
	}
	if want := fromTags(reflect.TypeFor[Envelope]()); !reflect.DeepEqual(envelopeKeys, want) {
		t.Errorf("envelopeKeys = %v\nwant %v", envelopeKeys, want)
	}
}
