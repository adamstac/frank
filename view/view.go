// Package view renders application-owned html/template views before committing
// an HTTP response.
//
// # Naming templates
//
// Render takes the name of a template, not its path. [template.ParseFS] and
// [template.ParseFiles] name each file by its base name, so
// templates/orders.html is "orders.html". Files with the same base name in
// different directories replace each other. A define action inside a file adds
// a template under the name it gives:
//
//	//go:embed templates/*.html
//	var files embed.FS
//
//	func newRenderer() (*view.Renderer, error) {
//		templates, err := template.ParseFS(files, "templates/*.html")
//		if err != nil {
//			return nil, err
//		}
//		return view.New(templates)
//	}
//
// If templates/orders.html also contains {{define "shelf"}}, both
// "orders.html" and "shelf" can be rendered. An unknown_template error
// suggests similar names, or lists the names that are defined.
//
// # When something fails
//
// Render writes nothing until the whole template has succeeded. An
// execute_failed error gives the file, line and column when they are known, but
// never the reason, because the reason can hold data from the request. Call
// [errors.Unwrap] on the [*Error] to read the reason, and treat it as private.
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
		return "nil *view.Error returned as an error; return a plain nil instead"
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
type Renderer struct {
	templates *template.Template
	defined   *definitions
}

// New clones an application-owned template set.
func New(templates *template.Template) (*Renderer, error) {
	if templates == nil {
		return nil, viewError(CodeInvalidState, "nil templates; parse them with template.ParseFS and check its error", nil)
	}
	cloned, err := clone(templates)
	if err != nil {
		return nil, viewError(CodeInvalidState, "templates cannot be cloned; make them with template.ParseFS, and call New before executing them", fmt.Errorf("clone templates: %w", err))
	}
	return &Renderer{templates: cloned, defined: definitionsOf(cloned)}, nil
}

func clone(templates *template.Template) (cloned *template.Template, err error) {
	defer func() {
		if cause := recover(); cause != nil {
			err = fmt.Errorf("template wasn't made by template.New or a Parse function: %v", cause)
		}
	}()
	return templates.Clone()
}

// Render executes a named template completely before committing the response.
//
// An unknown_template error repeats a short, plain name. If you take the name
// from a request, a visitor's text can therefore appear in your logs.
func (r *Renderer) Render(w http.ResponseWriter, status int, name string, data any) error {

	switch {
	case r == nil:
		return viewError(CodeInvalidState, "nil renderer; create one with view.New and check its error", nil)
	case r.templates == nil:
		return viewError(CodeInvalidState, "zero-value renderer; create one with view.New", nil)
	case nilInterface(w):
		return viewError(CodeInvalidState, "nil response writer; pass the Response of the handler's Ctx", nil)
	}
	if status < 200 || status > 599 || status == http.StatusNoContent || status == http.StatusResetContent || status == http.StatusNotModified {
		return viewError(CodeInvalidStatus, fmt.Sprintf("status %d cannot carry a rendered body; use 200 to 599, except 204, 205 and 304", status), nil)
	}
	if name == "" || r.templates.Lookup(name) == nil {
		return viewError(CodeUnknownTemplate, unknownTemplateMessage(name, r.defined.names), nil)
	}
	var body bytes.Buffer
	if err := r.templates.ExecuteTemplate(&body, name, data); err != nil {
		return viewError(CodeExecuteFailed, executeMessage(name, r.defined.files, err), fmt.Errorf("execute template: %w", err))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	n, err := w.Write(body.Bytes())
	if err == nil && n != body.Len() {
		err = io.ErrShortWrite
	}
	if err != nil {
		return viewError(CodeWriteFailed, "rendered response write failed; usually the visitor left, and there's nothing to do; otherwise, unwrap this error for the reason", fmt.Errorf("write rendered response: %w", err))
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
