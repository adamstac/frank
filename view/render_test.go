package view_test

import (
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"frankgo.dev/frank/view"
)

var errTemplate = errors.New("private template cause")

func newRenderer(t *testing.T) *view.Renderer {
	t.Helper()
	templates := template.Must(template.New("page").Funcs(template.FuncMap{
		"fail": func() (string, error) { return "", errTemplate },
	}).Parse(`page {{.}}`))
	template.Must(templates.New("user").Parse(`<p title="{{.}}">{{.}}</p><a href="{{.}}">link</a><script>let name = {{.}}</script>`))
	template.Must(templates.New("broken").Parse(strings.Repeat("start of the page ", 1000) + `{{.}}{{fail}}`))
	renderer, err := view.New(templates)
	if err != nil {
		t.Fatal(err)
	}
	return renderer
}

func requireError(t *testing.T, err error, code view.Code) *view.Error {
	t.Helper()
	var failure *view.Error
	if !errors.As(err, &failure) {
		t.Fatalf("error = %v, want a *view.Error with code %s", err, code)
	}
	if failure.Code != code {
		t.Fatalf("code = %s, want %s", failure.Code, code)
	}
	if want := string(code) + ": " + failure.Message; err.Error() != want {
		t.Fatalf("text = %q, want %q", err.Error(), want)
	}
	return failure
}

type recordingWriter struct {
	header   http.Header
	calls    int
	limit    int
	writeErr error
}

func (w *recordingWriter) Header() http.Header {
	w.calls++
	return w.header
}

func (w *recordingWriter) WriteHeader(int) { w.calls++ }

func (w *recordingWriter) Write([]byte) (int, error) {
	w.calls++
	return w.limit, w.writeErr
}

func TestRenderEscapesUserValues(t *testing.T) {
	renderer := newRenderer(t)
	tests := []struct {
		name, value, want string
		forbidden         []string
	}{
		{"markup", `"><script>alert(1)</script>`, "&lt;script&gt;alert(1)&lt;/script&gt;</p>", []string{"<script>alert"}},
		{"script URL", "javascript:alert(1)", "<p", []string{`href="javascript:`}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			if err := renderer.Render(response, http.StatusOK, "user", test.value); err != nil {
				t.Fatal(err)
			}
			body := response.Body.String()
			if !strings.Contains(body, test.want) {
				t.Errorf("body = %q, want it to contain %q", body, test.want)
			}
			for _, forbidden := range test.forbidden {
				if strings.Contains(body, forbidden) {
					t.Errorf("body = %q, must not contain %q", body, forbidden)
				}
			}
		})
	}
}

func TestRenderSendsStatusHeaderAndBody(t *testing.T) {
	renderer := newRenderer(t)
	for _, status := range []int{200, 201, 303, 404, 422, 500, 599} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			recorder := httptest.NewRecorder()
			wrapped := struct{ http.ResponseWriter }{recorder}
			if err := renderer.Render(wrapped, status, "page", "one"); err != nil {
				t.Fatal(err)
			}
			response := recorder.Result()
			if response.StatusCode != status || recorder.Body.String() != "page one" {
				t.Errorf("response = %d %q, want %d %q", response.StatusCode, recorder.Body.String(), status, "page one")
			}
			if got := response.Header.Values("Content-Type"); len(got) != 1 || got[0] != "text/html; charset=utf-8" {
				t.Errorf("Content-Type sent = %q", got)
			}
		})
	}
}

func TestRenderRefusalsLeaveTheResponseAlone(t *testing.T) {
	renderer := newRenderer(t)
	unnamed, err := view.New(template.Must(template.New("").Parse("page")))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		renderer *view.Renderer
		status   int
		template string
		code     view.Code
	}{
		{"nil renderer", nil, 200, "page", "invalid_state"},
		{"zero renderer", &view.Renderer{}, 200, "page", "invalid_state"},
		{"status 0", renderer, 0, "page", "invalid_status"},
		{"status 100", renderer, 100, "page", "invalid_status"},
		{"status 199", renderer, 199, "page", "invalid_status"},
		{"status 204", renderer, 204, "page", "invalid_status"},
		{"status 205", renderer, 205, "page", "invalid_status"},
		{"status 304", renderer, 304, "page", "invalid_status"},
		{"status 600", renderer, 600, "page", "invalid_status"},
		{"empty name", unnamed, 200, "", "unknown_template"},
		{"unknown name", renderer, 200, "absent", "unknown_template"},
		{"failure halfway", renderer, 200, "broken", "execute_failed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			writer := &recordingWriter{header: http.Header{}}
			requireError(t, test.renderer.Render(writer, test.status, test.template, nil), test.code)
			if writer.calls != 0 {
				t.Errorf("writer was called %d times", writer.calls)
			}
		})
	}
	t.Run("nil writer", func(t *testing.T) {
		requireError(t, renderer.Render(nil, 200, "page", nil), "invalid_state")
	})
}

func TestExecutionFailureKeepsItsCausePrivate(t *testing.T) {
	const data = "private-user-data"
	err := newRenderer(t).Render(httptest.NewRecorder(), http.StatusOK, "broken", data)
	requireError(t, err, "execute_failed")
	if !errors.Is(err, errTemplate) {
		t.Errorf("cause %v is not reachable", errTemplate)
	}
	for _, private := range []string{data, errTemplate.Error()} {
		if strings.Contains(err.Error(), private) {
			t.Errorf("text %q contains %q", err, private)
		}
	}
}

func TestRenderReportsWriteFailures(t *testing.T) {
	closed := errors.New("private connection cause")
	tests := []struct {
		name   string
		writer *recordingWriter
		cause  error
	}{
		{"failed write", &recordingWriter{header: http.Header{}, writeErr: closed}, closed},
		{"partial failed write", &recordingWriter{header: http.Header{}, limit: 2, writeErr: closed}, closed},
		{"short write without an error", &recordingWriter{header: http.Header{}, limit: 2}, io.ErrShortWrite},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := newRenderer(t).Render(test.writer, http.StatusOK, "page", nil)
			requireError(t, err, "write_failed")
			if !errors.Is(err, test.cause) {
				t.Errorf("cause %v is not reachable", test.cause)
			}
			if strings.Contains(err.Error(), test.cause.Error()) {
				t.Errorf("text %q contains the cause", err)
			}
		})
	}
}

func TestNewLeavesTheCallersTemplatesIndependent(t *testing.T) {
	templates := template.Must(template.New("page").Parse("first"))
	renderer, err := view.New(templates)
	if err != nil {
		t.Fatal(err)
	}
	if err := renderer.Render(httptest.NewRecorder(), http.StatusOK, "page", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := templates.Parse("second"); err != nil {
		t.Fatalf("caller's templates cannot be changed after a render: %v", err)
	}
	var own strings.Builder
	if err := templates.Execute(&own, nil); err != nil || own.String() != "second" {
		t.Errorf("caller's page = %q, %v", own.String(), err)
	}
	response := httptest.NewRecorder()
	if err := renderer.Render(response, http.StatusOK, "page", nil); err != nil || response.Body.String() != "first" {
		t.Errorf("rendered page = %q, %v, want the original", response.Body.String(), err)
	}
}

func TestNewReportsWhyTemplatesCannotBeUsed(t *testing.T) {
	_, err := view.New(nil)
	requireError(t, err, "invalid_state")

	executed := template.Must(template.New("page").Parse("page"))
	if err := executed.Execute(io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	_, err = view.New(executed)
	if requireError(t, err, "invalid_state").Unwrap() == nil {
		t.Error("an executed set gives no cause")
	}
}

func TestNilErrorIsSafe(t *testing.T) {
	var failure *view.Error
	if text := failure.Error(); !strings.Contains(text, "view.Error") {
		t.Errorf("text = %q, want the type's name", text)
	}
	if cause := failure.Unwrap(); cause != nil {
		t.Errorf("cause = %v", cause)
	}
}
