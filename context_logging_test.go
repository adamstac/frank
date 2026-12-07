package frank_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"frankgo.dev/frank"
)

type correlationKey struct{}

type contextSink struct {
	slog.Handler
	ids      *[]string
	canceled *[]bool
}

func (h contextSink) Handle(ctx context.Context, record slog.Record) error {
	id, _ := ctx.Value(correlationKey{}).(string)
	*h.ids = append(*h.ids, id)
	*h.canceled = append(*h.canceled, errors.Is(ctx.Err(), context.Canceled))
	return h.Handler.Handle(ctx, record)
}

type failedResponse struct{ header http.Header }

func (w *failedResponse) Header() http.Header       { return w.header }
func (w *failedResponse) WriteHeader(int)           {}
func (w *failedResponse) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestErrorEventsPreserveRequestContext(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		known, committed, writeFailure, canceled bool
	}{
		{name: "known", known: true}, {name: "unknown"},
		{name: "committed", committed: true}, {name: "write_failure", writeFailure: true},
		{name: "canceled_known", known: true, canceled: true},
		{name: "canceled_unknown", canceled: true},
		{name: "canceled_write_failure", writeFailure: true, canceled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			var ids []string
			var canceled []bool
			sink := contextSink{Handler: slog.NewJSONHandler(&logs, nil), ids: &ids, canceled: &canceled}
			app, err := frank.New(frank.WithLogger(slog.New(sink)))
			if err != nil {
				t.Fatal(err)
			}
			if err := app.Get("/", func(c *frank.Ctx) error {
				if tc.committed {
					if _, err := c.Response.Write([]byte("partial")); err != nil {
						return err
					}
				}
				if tc.known {
					return &frank.Failure{Status: 400, Code: "invalid", Public: "Invalid input", Cause: errors.New("private-cause")}
				}
				return errors.New("private-cause")
			}); err != nil {
				t.Fatal(err)
			}
			if err := app.Build(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.WithValue(t.Context(), correlationKey{}, "test-correlation"))
			defer cancel()
			if tc.canceled {
				cancel()
			}
			rr := httptest.NewRecorder()
			var writer http.ResponseWriter = rr
			if tc.writeFailure {
				writer = &failedResponse{header: make(http.Header)}
			}
			app.ServeHTTP(writer, httptest.NewRequestWithContext(ctx, "GET", "/", nil))
			want := 1
			if tc.writeFailure {
				want++
			}
			if len(ids) != want || strings.Count(logs.String(), `"msg":"handler_error"`) != 1 {
				t.Fatalf("event cardinality: %d %s", len(ids), logs.String())
			}
			for i, id := range ids {
				if id != "test-correlation" || canceled[i] != tc.canceled {
					t.Fatalf("context lost: ids=%v canceled=%v", ids, canceled)
				}
			}
			if strings.Contains(logs.String(), "private-cause") || strings.Contains(logs.String(), "test-correlation") || strings.Contains(rr.Body.String(), "private-cause") {
				t.Fatal("framework serialized private data")
			}
			if tc.committed && rr.Body.String() != "partial" {
				t.Fatalf("changed committed response: %q", rr.Body.String())
			}
		})
	}
}
