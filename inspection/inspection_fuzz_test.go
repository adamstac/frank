package inspection_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"frankgo.dev/frank/inspection"
)

func FuzzDecode(f *testing.F) {
	ctx := context.Background()
	for _, e := range []inspection.Envelope{validEnvelope(), {Schema: string(inspection.SchemaV1), Framework: string(inspection.FrameworkVersion), Routes: []inspection.Route{}, Diagnostics: []inspection.Diagnostic{}}} {
		data, err := inspection.Canonical(ctx, e)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"schema":"frank.inspect/v1"} {}`))
	f.Add([]byte(`null`))
	const start, end = `{"schema":"frank.inspect/v1","framework":"v0.1.0-alpha.2","routes":[{"method":"GET","pattern":"/","source":{"file":"a.go","line":1`, `}}],"diagnostics":[]}`
	for _, more := range []string{"", `,"line":2`, `,"Line":2`, `,"x":{"y":1,"y":2}`, `,"x":{"LINE":1e999}`, `},"name":"a\u202e\ud83d\ude00","x":{"z":[]`} {
		f.Add([]byte(start + more + end))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		e, err := inspection.Decode(ctx, bytes.NewReader(data))
		if err != nil {
			return
		}
		if read, err := readExactly(data); err != nil || !reflect.DeepEqual(read, e) {
			t.Fatalf("another reader gets other values: %v\ninput: %q\ngot:  %+v\nwant: %+v", err, data, read, e)
		}
		canonical, err := inspection.Canonical(ctx, e)
		if err != nil {
			t.Fatalf("accepted envelope does not encode: %v\ninput: %q", err, data)
		}
		again, err := inspection.Decode(ctx, bytes.NewReader(canonical))
		if err != nil {
			t.Fatalf("canonical bytes do not decode: %v\ncanonical: %q", err, canonical)
		}
		second, err := inspection.Canonical(ctx, again)
		if err != nil || !bytes.Equal(second, canonical) {
			t.Fatalf("re-encoding is unstable: %v\nfirst:  %q\nsecond: %q", err, canonical, second)
		}
	})
}

func readExactly(data []byte) (inspection.Envelope, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		return inspection.Envelope{}, fmt.Errorf("read document: %w", err)
	}
	var failure error
	text := func(value any) string {
		s, ok := value.(string)
		if !ok && value != nil {
			failure = fmt.Errorf("%v is not a string", value)
		}
		return s
	}
	number := func(value any) int {
		if value == nil {
			return 0
		}
		n, ok := value.(json.Number)
		i, err := n.Int64()
		if !ok || err != nil {
			failure = fmt.Errorf("%v is not an integer", value)
		}
		return int(i)
	}
	envelope := inspection.Envelope{Schema: text(document["schema"]), Framework: text(document["framework"]), Routes: []inspection.Route{}, Diagnostics: []inspection.Diagnostic{}}
	routes, _ := document["routes"].([]any)
	for _, value := range routes {
		route, _ := value.(map[string]any)
		source, _ := route["source"].(map[string]any)
		envelope.Routes = append(envelope.Routes, inspection.Route{
			Method: text(route["method"]), Pattern: text(route["pattern"]), Name: text(route["name"]), Order: number(route["order"]),
			Source: inspection.Source{File: text(source["file"]), Line: number(source["line"])},
		})
	}
	if diagnostics, ok := document["diagnostics"].([]any); !ok || len(diagnostics) != 0 {
		failure = fmt.Errorf("diagnostics are %v, want an empty array", document["diagnostics"])
	}
	return envelope, failure
}
