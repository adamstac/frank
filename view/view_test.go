package view

import (
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestNewClonesTemplates(t *testing.T) {
	original := template.Must(template.New("page").Parse(`original {{.}}`))
	renderer, err := New(original)
	if err != nil {
		t.Fatal(err)
	}
	template.Must(original.Parse(`{{define "later"}}later{{end}}`))
	response := httptest.NewRecorder()
	if err := renderer.Render(response, http.StatusCreated, "page", "value"); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusCreated || response.Header().Get("Content-Type") != "text/html; charset=utf-8" || response.Body.String() != "original value" {
		t.Fatalf("response=%d headers=%v body=%q", response.Code, response.Header(), response.Body.String())
	}
	if err := renderer.Render(httptest.NewRecorder(), http.StatusOK, "later", nil); errorCode(err) != CodeUnknownTemplate {
		t.Fatalf("later template error = %v", err)
	}
}

func TestNewRejectsNilAndExecutedTemplates(t *testing.T) {
	if _, err := New(nil); errorCode(err) != CodeInvalidState {
		t.Fatalf("nil error = %v", err)
	}
	tmpl := template.Must(template.New("page").Parse("page"))
	if err := tmpl.ExecuteTemplate(io.Discard, "page", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := New(tmpl); errorCode(err) != CodeInvalidState {
		t.Fatalf("executed error = %v", err)
	}
}

func TestValidationAndExecutionDoNotTouchWriter(t *testing.T) {
	tmpl := template.Must(template.New("page").Funcs(template.FuncMap{
		"fail": func() (string, error) { return "", errors.New("secret execution cause") },
	}).Parse(`partial {{fail}}`))
	renderer, err := New(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		status int
		view   string
		writer http.ResponseWriter
		code   Code
	}{
		{"nil writer", 200, "page", (*trackingResponse)(nil), CodeInvalidState},
		{"low status", 199, "page", &trackingResponse{}, CodeInvalidStatus},
		{"no content", 204, "page", &trackingResponse{}, CodeInvalidStatus},
		{"unknown", 200, "missing", &trackingResponse{}, CodeUnknownTemplate},
		{"execution", 200, "page", &trackingResponse{}, CodeExecuteFailed},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := renderer.Render(test.writer, test.status, test.view, nil)
			if errorCode(err) != test.code {
				t.Fatalf("error = %v", err)
			}
			if writer, ok := test.writer.(*trackingResponse); ok && writer != nil && writer.calls != 0 {
				t.Fatalf("writer calls = %d", writer.calls)
			}
			if err != nil && test.code == CodeExecuteFailed && err.Error() == "secret execution cause" {
				t.Fatal("raw cause became public error")
			}
		})
	}
}

func TestWriteFailureOccursAfterCommit(t *testing.T) {
	renderer, err := New(template.Must(template.New("page").Parse("complete")))
	if err != nil {
		t.Fatal(err)
	}
	writer := &trackingResponse{writeN: 2}
	err = renderer.Render(writer, http.StatusAccepted, "page", nil)
	if errorCode(err) != CodeWriteFailed || writer.calls != 3 || writer.status != http.StatusAccepted {
		t.Fatalf("error=%v calls=%d status=%d", err, writer.calls, writer.status)
	}
}

func TestConcurrentRender(t *testing.T) {
	renderer, err := New(template.Must(template.New("page").Parse(`hello {{.}}`)))
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for i := 0; i < 50; i++ {
		group.Add(1)
		go func(value int) {
			defer group.Done()
			response := httptest.NewRecorder()
			if err := renderer.Render(response, http.StatusOK, "page", value); err != nil || response.Body.String() != fmt.Sprintf("hello %d", value) {
				t.Errorf("value=%d response=%q error=%v", value, response.Body.String(), err)
			}
		}(i)
	}
	group.Wait()
}

type trackingResponse struct {
	header http.Header
	calls  int
	status int
	writeN int
}

func (w *trackingResponse) Header() http.Header {
	w.calls++
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}
func (w *trackingResponse) WriteHeader(status int) { w.calls++; w.status = status }
func (w *trackingResponse) Write(data []byte) (int, error) {
	w.calls++
	if w.writeN > 0 {
		return w.writeN, nil
	}
	return len(data), nil
}

func errorCode(err error) Code {
	var typed *Error
	if errors.As(err, &typed) {
		return typed.Code
	}
	return ""
}
