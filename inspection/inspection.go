// Package inspection defines Frank's versioned graph inspection protocol.
//
// # Route sources
//
// A route's source is the call site that registered it: the file and line of
// the App or Group method call (Get, Post, Put, Patch, Delete or Handle) that
// declared the route. Frank records only that caller and looks no further up
// the stack. Routes registered through a shared helper therefore all report the
// helper's line, not the lines that called the helper. A grouped route reports
// its Group method call, not the Group call that created the group.
//
// [FromApp] reports each source relative to the project root, with forward
// slashes. A source outside the project root fails with [CodeInvalidSource], so
// a registration helper whose file lies outside the root, such as one in a
// dependency module, makes inspection fail.
//
// To get one source per route, call the App or Group methods directly where
// each route is declared. For shared path prefixes, name prefixes and
// middleware, use a Group with NamePrefix and GroupMiddleware rather than a
// wrapper. If a helper stays, identify its routes by method, pattern and name,
// which inspection reports for every route.
package inspection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"frankgo.dev/frank"
)

// SchemaV1 is the supported inspection schema.
const SchemaV1 Schema = "frank.inspect/v1"

// FrameworkVersion is the frozen inspection protocol identity carried in every
// frank.inspect/v1 envelope. It is not the module release version; use
// `go tool frank version` for that.
const FrameworkVersion Version = "v0.1.0-alpha.2"

// Schema names the format of an inspection envelope.
type Schema string

// Version is the type of [FrameworkVersion], the protocol identity in an
// envelope. It doesn't identify a Frank release.
type Version string

// Code identifies a stable inspection protocol failure.
type Code string

const (
	// CodeInvalidState reports a nil dependency or canceled inspection operation.
	CodeInvalidState Code = "invalid_state"
	// CodeGraphUnbuilt reports inspection before a successful graph build.
	CodeGraphUnbuilt Code = "graph_unbuilt"
	// CodeInvalidSource reports source metadata outside the explicit project root.
	CodeInvalidSource Code = "invalid_source"
	// CodeMalformedEnvelope reports an invalid v1 document.
	CodeMalformedEnvelope Code = "malformed_envelope"
	// CodeWriteFailed reports failure to emit a validated envelope.
	CodeWriteFailed Code = "write_failed"
	// CodeUnsupportedSchema reports a schema other than frank.inspect/v1.
	CodeUnsupportedSchema Code = "unsupported_schema"
)

// Envelope is the exact v1 machine contract.
type Envelope struct {
	Schema      string       `json:"schema"`
	Framework   string       `json:"framework"`
	Routes      []Route      `json:"routes"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

// Route is normalized route metadata.
type Route struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
	Name    string `json:"name"`
	Source  Source `json:"source"`
	Order   int    `json:"order"`
}

// Source is normalized source metadata, relative to the project root. A
// route's source is its registration call site; see the package documentation.
type Source struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

// Diagnostic is normalized diagnostic metadata.
type Diagnostic struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Source  Source `json:"source"`
	Order   int    `json:"order"`
}

// ProtocolError carries a stable inspection error code.
type ProtocolError struct {
	Code    Code
	Message string
	cause   error
}

func (e *ProtocolError) Error() string {
	if e == nil {
		return "nil *inspection.ProtocolError returned as an error"
	}
	return string(e.Code) + ": " + e.Message
}
func (e *ProtocolError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// FromApp validates a built app and normalizes source paths under projectRoot.
func FromApp(ctx context.Context, app *frank.App, projectRoot string) (Envelope, error) {
	if err := contextErr(ctx); err != nil {
		return Envelope{}, err
	}
	if app == nil {
		return Envelope{}, &ProtocolError{Code: CodeInvalidState, Message: "application is nil"}
	}
	routes, err := app.Routes()
	if err != nil {
		return Envelope{}, &ProtocolError{Code: CodeGraphUnbuilt, Message: "application graph is not built", cause: fmt.Errorf("read application routes: %w", err)}
	}
	root, err := canonicalRoot(ctx, projectRoot)
	if err != nil {
		return Envelope{}, err
	}
	out := Envelope{Schema: string(SchemaV1), Framework: string(FrameworkVersion), Routes: make([]Route, 0, len(routes)), Diagnostics: []Diagnostic{}}
	for _, route := range routes {
		if err := contextErr(ctx); err != nil {
			return Envelope{}, err
		}
		source, sourceErr := normalizeSource(ctx, root, route.Source)
		if sourceErr != nil {
			return Envelope{}, sourceErr
		}
		out.Routes = append(out.Routes, Route{Method: route.Method, Pattern: route.Pattern, Name: route.Name, Source: source, Order: route.Order})
	}
	if err := Validate(out); err != nil {
		return Envelope{}, err
	}
	return out, nil
}

func canonicalRoot(ctx context.Context, root string) (string, error) {
	if err := contextErr(ctx); err != nil {
		return "", err
	}
	if root == "" {
		return "", invalidSource("project root is required", nil)
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", invalidSource("project root is invalid", err)
	}
	if err := contextErr(ctx); err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", invalidSource("project root does not exist", err)
	}
	if err := contextErr(ctx); err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", invalidSource("project root is not a directory", err)
	}
	return resolved, nil
}
func normalizeSource(ctx context.Context, root string, source frank.Source) (Source, error) {
	if err := contextErr(ctx); err != nil {
		return Source{}, err
	}
	if !filepath.IsAbs(source.File) || source.Line <= 0 {
		return Source{}, invalidSource("route source must be an absolute existing file with a positive line", nil)
	}
	absolute, err := filepath.Abs(source.File)
	if err != nil {
		return Source{}, invalidSource("route source is invalid", err)
	}
	if err := contextErr(ctx); err != nil {
		return Source{}, err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return Source{}, invalidSource("route source does not exist", err)
	}
	if err := contextErr(ctx); err != nil {
		return Source{}, err
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return Source{}, invalidSource("route source is not a regular file", err)
	}
	relative, err := filepath.Rel(root, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return Source{}, invalidSource("route source is outside project root", err)
	}
	return Source{File: filepath.ToSlash(relative), Line: source.Line}, nil
}
func invalidSource(message string, cause error) error {
	return &ProtocolError{Code: CodeInvalidSource, Message: message, cause: cause}
}

// Encode writes canonical JSON only after complete validation and encoding.
func Encode(ctx context.Context, w io.Writer, envelope Envelope) error {
	if w == nil {
		return &ProtocolError{Code: CodeWriteFailed, Message: "writer is required"}
	}
	if err := contextErr(ctx); err != nil {
		return err
	}
	if err := Validate(envelope); err != nil {
		return err
	}
	data, err := json.MarshalIndent(envelope, "", "  ")
	if err != nil {
		return &ProtocolError{Code: CodeMalformedEnvelope, Message: "cannot encode envelope", cause: fmt.Errorf("encode envelope: %w", err)}
	}
	if err := contextErr(ctx); err != nil {
		return err
	}
	data = append(data, '\n')
	if _, err = w.Write(data); err != nil {
		return &ProtocolError{Code: CodeWriteFailed, Message: "cannot write envelope", cause: fmt.Errorf("write envelope: %w", err)}
	}
	return nil
}

// Decode decodes exactly one v1 JSON document from r and validates it. It
// doesn't limit the document's size, so limit r yourself if you don't trust its
// source. Fields that v1 doesn't define are ignored.
func Decode(ctx context.Context, r io.Reader) (Envelope, error) {
	if r == nil {
		return Envelope{}, &ProtocolError{Code: CodeMalformedEnvelope, Message: "reader is required"}
	}
	if err := contextErr(ctx); err != nil {
		return Envelope{}, err
	}
	decoder := json.NewDecoder(r)
	var envelope Envelope
	if err := decoder.Decode(&envelope); err != nil {
		return Envelope{}, &ProtocolError{Code: CodeMalformedEnvelope, Message: "invalid inspection envelope", cause: fmt.Errorf("decode envelope: %w", err)}
	}
	if err := contextErr(ctx); err != nil {
		return Envelope{}, err
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return Envelope{}, &ProtocolError{Code: CodeMalformedEnvelope, Message: "inspection envelope has trailing data", cause: fmt.Errorf("decode trailing envelope data: %w", err)}
	}
	if err := Validate(envelope); err != nil {
		return Envelope{}, err
	}
	return envelope, nil
}

// Validate validates the complete v1 contract.
func Validate(e Envelope) error {
	if e.Schema != string(SchemaV1) {
		return &ProtocolError{Code: CodeUnsupportedSchema, Message: "unsupported inspection schema"}
	}
	if e.Framework != string(FrameworkVersion) || e.Routes == nil || e.Diagnostics == nil {
		return malformed("invalid framework or missing arrays")
	}
	if len(e.Diagnostics) != 0 {
		return malformed("successful envelope contains diagnostics")
	}
	seenRoute, seenName := map[string]bool{}, map[string]bool{}
	for i, r := range e.Routes {
		cleanSource := filepath.ToSlash(filepath.Clean(r.Source.File))
		if !validMethod(r.Method) || !validPattern(r.Pattern) || r.Source.File == "" || filepath.IsAbs(r.Source.File) || strings.Contains(r.Source.File, "\\") || cleanSource != r.Source.File || cleanSource == ".." || strings.HasPrefix(cleanSource, "../") || r.Source.Line <= 0 || r.Order < 0 {
			return malformed("invalid route")
		}
		key := r.Method + " " + r.Pattern
		if seenRoute[key] || (r.Name != "" && seenName[r.Name]) {
			return malformed("duplicate route or name")
		}
		seenRoute[key] = true
		if r.Name != "" {
			seenName[r.Name] = true
		}
		if i > 0 && routeLess(r, e.Routes[i-1]) {
			return malformed("routes are not in canonical order")
		}
	}
	return nil
}
func routeLess(a, b Route) bool {
	if a.Pattern != b.Pattern {
		return a.Pattern < b.Pattern
	}
	if a.Method != b.Method {
		return a.Method < b.Method
	}
	if a.Name != b.Name {
		return a.Name < b.Name
	}
	return a.Order < b.Order
}
func validMethod(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < 33 || r > 126 || strings.ContainsRune("()<>@,;:\\\"/[]?={} \t", r) {
			return false
		}
	}
	return true
}
func validPattern(s string) (valid bool) {
	if !strings.HasPrefix(s, "/") || strings.ContainsAny(s, "?# \t\r\n") {
		return false
	}
	defer func() {
		if recover() != nil {
			valid = false
		}
	}()
	mux := http.NewServeMux()
	mux.Handle("GET "+s, http.NotFoundHandler())
	return true
}
func malformed(message string) error {
	return &ProtocolError{Code: CodeMalformedEnvelope, Message: message}
}

// Canonical returns canonical bytes.
func Canonical(ctx context.Context, e Envelope) ([]byte, error) {
	var b strings.Builder
	if err := Encode(ctx, &b, e); err != nil {
		return nil, fmt.Errorf("encode canonical envelope: %w", err)
	}
	return []byte(b.String()), nil
}

func contextErr(ctx context.Context) error {
	if ctx == nil {
		return &ProtocolError{Code: CodeInvalidState, Message: "context is required"}
	}
	if err := ctx.Err(); err != nil {
		return &ProtocolError{Code: CodeInvalidState, Message: "inspection canceled", cause: err}
	}
	return nil
}
