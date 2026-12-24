// Package view renders application-owned html/template views before committing
// an HTTP response.
package view

import (
	"bytes"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"reflect"
)

// Code identifies a stable view failure class.
type Code string

const (
	// CodeInvalidState reports a nil dependency or unusable renderer.
	CodeInvalidState Code = "invalid_state"
	// CodeInvalidStatus reports an unsupported response status.
	CodeInvalidStatus Code = "invalid_status"
	// CodeUnknownTemplate reports an empty or absent template name.
	CodeUnknownTemplate Code = "unknown_template"
	// CodeExecuteFailed reports template execution failure.
	CodeExecuteFailed Code = "execute_failed"
	// CodeWriteFailed reports a response body write failure.
	CodeWriteFailed Code = "write_failed"
)

// Error is a typed view failure with a private cause.
type Error struct {
	Code    Code
	Message string
	cause   error
}

func (e *Error) Error() string {
	if e == nil {
		return "nil *view.Error returned as an error"
	}
	return string(e.Code) + ": " + e.Message
}
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// Renderer owns an immutable clone of application-parsed templates.
type Renderer struct{ templates *template.Template }

// New clones an application-owned template set.
func New(templates *template.Template) (*Renderer, error) {
	if templates == nil {
		return nil, viewError(CodeInvalidState, "templates are required", nil)
	}
	cloned, err := templates.Clone()
	if err != nil {
		return nil, viewError(CodeInvalidState, "templates cannot be cloned", fmt.Errorf("clone templates: %w", err))
	}
	return &Renderer{templates: cloned}, nil
}

// Render executes a named template completely before committing the response.
func (r *Renderer) Render(w http.ResponseWriter, status int, name string, data any) error {

	if r == nil || r.templates == nil || nilInterface(w) {
		return viewError(CodeInvalidState, "renderer and response writer are required", nil)
	}
	if status < 200 || status > 599 || status == http.StatusNoContent || status == http.StatusResetContent || status == http.StatusNotModified {
		return viewError(CodeInvalidStatus, "status cannot carry a rendered body", nil)
	}
	if name == "" || r.templates.Lookup(name) == nil {
		return viewError(CodeUnknownTemplate, "template is not defined", nil)
	}
	var body bytes.Buffer
	if err := r.templates.ExecuteTemplate(&body, name, data); err != nil {
		return viewError(CodeExecuteFailed, "template execution failed", fmt.Errorf("execute template: %w", err))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	n, err := w.Write(body.Bytes())
	if err == nil && n != body.Len() {
		err = io.ErrShortWrite
	}
	if err != nil {
		return viewError(CodeWriteFailed, "rendered response write failed", fmt.Errorf("write rendered response: %w", err))
	}
	return nil
}

func viewError(code Code, message string, cause error) error {
	return &Error{Code: code, Message: message, cause: cause}
}

func nilInterface(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}
