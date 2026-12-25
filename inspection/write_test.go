package inspection_test

import (
	"errors"
	"io"
	"testing"

	"frankgo.dev/frank/inspection"
)

type partialWriter struct {
	limit int
	err   error
}

func (w partialWriter) Write(data []byte) (int, error) { return min(w.limit, len(data)), w.err }

func TestEncodeReportsIncompleteWrites(t *testing.T) {
	failure := errors.New("disk full")
	envelope := inspection.Envelope{
		Schema:      string(inspection.SchemaV1),
		Framework:   string(inspection.FrameworkVersion),
		Routes:      []inspection.Route{},
		Diagnostics: []inspection.Diagnostic{},
	}
	for _, tc := range []struct {
		name   string
		writer io.Writer
		cause  error
	}{
		{"part of the document and no error", partialWriter{limit: 10}, io.ErrShortWrite},
		{"nothing and no error", partialWriter{}, io.ErrShortWrite},
		{"part of the document and an error", partialWriter{limit: 10, err: failure}, failure},
		{"the whole document", io.Discard, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := inspection.Encode(t.Context(), tc.writer, envelope)
			if tc.cause == nil {
				if err != nil {
					t.Fatalf("error = %v, want none", err)
				}
				return
			}
			var protocol *inspection.ProtocolError
			if !errors.As(err, &protocol) || protocol.Code != inspection.CodeWriteFailed || !errors.Is(err, tc.cause) {
				t.Fatalf("error = %v, want %s caused by %v", err, inspection.CodeWriteFailed, tc.cause)
			}
		})
	}
}
