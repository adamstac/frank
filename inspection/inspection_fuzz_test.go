package inspection_test

import (
	"bytes"
	"context"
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
	f.Fuzz(func(t *testing.T, data []byte) {
		e, err := inspection.Decode(ctx, bytes.NewReader(data))
		if err != nil {
			return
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
