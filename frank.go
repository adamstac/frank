// Package frank provides an immutable net/http application graph.
//
// # Application shape
//
// Declare the graph in one application constructor, and call it from every
// entrypoint. The constructor declares routes, keeps its dependencies for
// request time, and builds the App. It calls no services and does no IO. The
// serving entrypoint passes real services and serves the built App. The
// inspection entrypoint passes inert services, opens no stores or listeners,
// and gives the built App to the inspection package's FromApp. Both call the
// same constructor, so inspection reports the routes that serving runs. The
// package example shows this shape, including a private media route.
//
// # Public assets and private media
//
// The vite package's Assets.Handler is for public, immutable assets only. It
// serves files embedded in the binary and listed in the Vite manifest, reads
// each one whole, marks every hit "Cache-Control: public, max-age=31536000,
// immutable", checks no authorization, and ignores Range headers.
//
// Serve private or large media from its own authenticated route instead. That
// route's handler can call [http.ServeContent] to answer Range and conditional
// requests. Frank GET routes also answer HEAD, because [http.ServeMux] matches
// HEAD requests to GET patterns; ServeContent writes no body for HEAD.
package frank

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

// Handler is a Frank HTTP handler.
type Handler func(*Ctx) error

// Middleware is ordinary net/http middleware.
type Middleware func(http.Handler) http.Handler

// Ctx contains only HTTP request state.
type Ctx struct {
	Response http.ResponseWriter
	Request  *http.Request
}

// Param returns a ServeMux wildcard value.
func (c *Ctx) Param(name string) string { return c.Request.PathValue(name) }

// Source identifies a Go declaration site.
type Source struct {
	File string
	Line int
}

func (s Source) short() string {
	if s.File == "" {
		return ""
	}
	return fmt.Sprintf("%s:%d", filepath.Base(s.File), s.Line)
}

// Route is immutable route metadata returned by an App.
//
// Source is the call site that registered the route: the file and line of the
// App or Group method call (Get, Post, Put, Patch, Delete or Handle). Frank
// records only that caller and looks no further up the stack, so routes
// registered through a shared helper all report the helper's line. A grouped
// route reports its Group method call, not the Group call that created the
// group.
type Route struct {
	Method, Pattern, Name string
	Source                Source
	Order                 int
}

// Diagnostic describes an invalid declaration or graph conflict.
type Diagnostic struct {
	Code    string
	Message string
	Source  Source
	Order   int
}

func (d Diagnostic) text() string {
	text := d.Code + ": " + d.Message
	if location := d.Source.short(); location != "" {
		return location + ": " + text
	}
	return text
}

const maxErrorDiagnostics = 10

// BuildError reports every problem that Build found.
//
// Error lists one problem per line, with the source file's base name, the
// line, the code and the message. It shows at most 10 problems and then says
// how many it left out. Diagnostics always holds the full list, with full
// source paths.
type BuildError struct{ Diagnostics []Diagnostic }

func (e *BuildError) Error() string {
	if e == nil {
		return "nil *frank.BuildError returned as an error"
	}
	total := len(e.Diagnostics)
	if total == 0 {
		return "frank build failed"
	}
	noun := "diagnostics"
	if total == 1 {
		noun = "diagnostic"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "frank build failed with %d %s:", total, noun)
	for _, d := range e.Diagnostics[:min(total, maxErrorDiagnostics)] {
		b.WriteString("\n" + d.text())
	}
	if total > maxErrorDiagnostics {
		fmt.Fprintf(&b, "\nand %d more in BuildError.Diagnostics", total-maxErrorDiagnostics)
	}
	return b.String()
}

// Failure describes a known public HTTP failure.
type Failure struct {
	Status       int
	Code, Public string
	Cause        error
}

func (e *Failure) Error() string {
	if e == nil {
		return "nil *frank.Failure returned as an error"
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return e.Public
}
func (e *Failure) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// DiagnosticError is returned for invalid declarations. Its text holds the
// source file's base name, the line, the code and the message.
type DiagnosticError struct{ Diagnostic Diagnostic }

func (e *DiagnosticError) Error() string {
	if e == nil {
		return "nil *frank.DiagnosticError returned as an error"
	}
	return e.Diagnostic.text()
}

// StateError is a stable graph lifecycle or reverse-path error.
type StateError struct {
	Code    string
	Message string
}

// DiagnosticCode identifies a Frank-owned declaration or build diagnostic.
type DiagnosticCode string

// StateCode identifies a Frank-owned runtime state failure.
type StateCode string

const (
	// DiagnosticNilMiddleware reports a nil middleware declaration.
	DiagnosticNilMiddleware DiagnosticCode = "nil_middleware"
	// DiagnosticNilHandler reports a nil handler declaration.
	DiagnosticNilHandler DiagnosticCode = "nil_handler"
	// DiagnosticInvalidMethod reports a malformed HTTP method.
	DiagnosticInvalidMethod DiagnosticCode = "invalid_method"
	// DiagnosticInvalidPattern reports a malformed route pattern.
	DiagnosticInvalidPattern DiagnosticCode = "invalid_pattern"
	// DiagnosticInvalidState reports an invalid declaration option or state.
	DiagnosticInvalidState DiagnosticCode = "invalid_state"
	// DiagnosticInvalidGroupPrefix reports a malformed static group prefix.
	DiagnosticInvalidGroupPrefix DiagnosticCode = "invalid_group_prefix"
	// DiagnosticDuplicateRoute reports a repeated method and pattern.
	DiagnosticDuplicateRoute DiagnosticCode = "duplicate_route"
	// DiagnosticDuplicateName reports a repeated non-empty route name.
	DiagnosticDuplicateName DiagnosticCode = "duplicate_name"
	// DiagnosticRouteConflict reports overlapping ServeMux patterns.
	DiagnosticRouteConflict DiagnosticCode = "route_conflict"
	// StateInvalid reports a nil or zero-value runtime object.
	StateInvalid StateCode = "invalid_state"
	// StateGraphFrozen reports mutation after a successful build.
	StateGraphFrozen StateCode = "graph_frozen"
	// StateGraphUnbuilt reports a graph read before a successful build.
	StateGraphUnbuilt StateCode = "graph_unbuilt"
	// StateUnknownRouteName reports reverse lookup of an unknown route.
	StateUnknownRouteName StateCode = "unknown_route_name"
	// StateReverseValueMismatch reports non-exact reverse-path values.
	StateReverseValueMismatch StateCode = "reverse_value_mismatch"
)

func (e *StateError) Error() string {
	if e == nil {
		return "nil *frank.StateError returned as an error"
	}
	return e.Code + ": " + e.Message
}

// Option configures an App.
type Option func(*App) error

// RouteOption configures a route.
type RouteOption func(*routeOptions) error

// GroupOption configures a group.
type GroupOption func(*groupOptions) error

type declaration struct {
	route      Route
	handler    Handler
	middleware []Middleware
}
type routeOptions struct {
	name       string
	middleware []Middleware
}
type groupOptions struct {
	namePrefix string
	middleware []Middleware
}

// App owns declarations and publishes frozen serving state after Build.
type App struct {
	mu               sync.RWMutex
	logger           *slog.Logger
	errorHandler     func(*Ctx, error)
	middleware       []Middleware
	declarations     []declaration
	diagnostics      []Diagnostic
	nextOrder        int
	frozen           bool
	routes           []Route
	mux              http.Handler
	buildErr         error
	buildDiagnostics []Diagnostic
	buildRevision    int
	revision         int
}

// Group composes a path/name prefix and middleware.
type Group struct {
	app                *App
	prefix, namePrefix string
	middleware         []Middleware
}

// New constructs an inert App.
func New(options ...Option) (*App, error) {
	a := &App{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for i, option := range options {
		if option == nil {
			return nil, fmt.Errorf("apply app option %d: %w", i, &StateError{Code: string(StateInvalid), Message: "nil app option"})
		}
		if err := option(a); err != nil {
			return nil, fmt.Errorf("apply app option %d: %w", i, err)
		}
	}
	return a, nil
}

// WithLogger sets the logger for Frank's events. Without it, Frank discards
// every event.
//
// Frank logs one handler_error event for each error a handler returns. The
// event records whether the response had started (committed), whether the error
// is a valid [Failure] (class), the status and failure code, the request
// method and the matched route pattern. It leaves out the URL and the error
// text, because both can hold private data. To log the cause, use
// [WithErrorHandler].
func WithLogger(logger *slog.Logger) Option {
	return func(a *App) error {
		if logger == nil {
			return &StateError{Code: string(StateInvalid), Message: "logger must not be nil"}
		}
		a.logger = logger
		return nil
	}
}

// WithErrorHandler sets a function that decides what visitors see when a
// handler fails. It is also the place to log the cause.
//
// Frank calls handle once for each non-nil error that a handler returns, after
// it logs handler_error. The error is the one the handler returned, so
// [errors.Is] and [errors.As] work. The Ctx is new and holds the request that
// Frank gave the handler. Requests can fail at the same time, so handle must be
// safe to call concurrently.
//
// What visitors get depends on what handle does:
//   - If handle writes a response, visitors get that response.
//   - If handle writes nothing, Frank sends its usual JSON. Headers that handle
//     sets stay on that response, except Content-Type, Content-Length and
//     Content-Encoding.
//   - If the response had already started when the handler returned, handle
//     can't change it. Writes return an error, and header changes are ignored.
//
// Before calling handle, Frank removes any Content-Length and Content-Encoding
// that the failed handler set, because they describe a body that was never
// sent. Its other headers stay. If the handler might have set Cache-Control,
// Content-Disposition or ETag, set or delete them in handle. A leftover
// Content-Disposition can make a browser download the error page.
//
// Frank sees only what the handler wrote. If middleware starts the response
// before it calls the handler, Frank can't tell, and adds the output of handle
// or its own JSON to that response. Middleware should leave the response
// unstarted when it calls the next handler.
//
// The status in handler_error is Frank's own reading of the error. It isn't
// the status that handle sends.
//
// Frank doesn't call handle for panics, for errors inside middleware, or for
// the built-in 404s, 405s and redirects.
func WithErrorHandler(handle func(c *Ctx, err error)) Option {
	return func(a *App) error {
		if handle == nil {
			return &StateError{Code: string(StateInvalid), Message: "error handler must not be nil"}
		}
		a.errorHandler = handle
		return nil
	}
}

// Name assigns a route name.
func Name(name string) RouteOption { return func(o *routeOptions) error { o.name = name; return nil } }

// RouteMiddleware adds route middleware.
func RouteMiddleware(middleware ...Middleware) RouteOption {
	copyMiddleware := slices.Clone(middleware)
	return func(o *routeOptions) error { o.middleware = append(o.middleware, copyMiddleware...); return nil }
}

// NamePrefix assigns a group name prefix.
func NamePrefix(prefix string) GroupOption {
	return func(o *groupOptions) error { o.namePrefix = prefix; return nil }
}

// GroupMiddleware adds group middleware.
func GroupMiddleware(middleware ...Middleware) GroupOption {
	copyMiddleware := slices.Clone(middleware)
	return func(o *groupOptions) error { o.middleware = append(o.middleware, copyMiddleware...); return nil }
}

func callerSource(skip int) Source {
	_, file, line, ok := runtime.Caller(skip)
	if !ok {
		return Source{}
	}
	return Source{File: file, Line: line}
}

func (a *App) declarationError(code DiagnosticCode, message string, source Source) error {
	d := Diagnostic{Code: string(code), Message: message, Source: source, Order: a.nextOrder}
	a.nextOrder++
	a.diagnostics = append(a.diagnostics, d)
	a.revision++
	return &DiagnosticError{Diagnostic: d}
}

func validMethod(method string) bool {
	if method == "" {
		return false
	}
	for _, r := range method {
		if r > 127 || strings.ContainsRune("()<>@,;:\\\"/[]?={} \t", r) || r < 33 || r == 127 {
			return false
		}
	}
	return true
}

func validatePattern(pattern string) bool {
	if !strings.HasPrefix(pattern, "/") || strings.ContainsAny(pattern, "?# \t\r\n") {
		return false
	}
	defer func() { recover() }()
	m := http.NewServeMux()
	m.Handle("GET "+pattern, http.NotFoundHandler())
	return true
}

func patternValid(pattern string) (valid bool) {
	defer func() {
		if recover() != nil {
			valid = false
		}
	}()
	return validatePattern(pattern)
}

// Use adds app middleware. It wraps each declared route, not the router.
//
// It doesn't run on the built-in 404s and 405s, or on redirects such as an
// added trailing slash. To cover those too, wrap the built App, for example
// secureHeaders(app).
func (a *App) Use(middleware ...Middleware) error {
	if a == nil {
		return &StateError{Code: string(StateInvalid), Message: "nil app"}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.logger == nil {
		return &StateError{Code: string(StateInvalid), Message: "zero-value app"}
	}
	if a.frozen {
		return &StateError{Code: string(StateGraphFrozen), Message: "graph is frozen"}
	}
	for _, m := range middleware {
		if m == nil {
			return a.declarationError(DiagnosticNilMiddleware, "app middleware must not be nil", callerSource(2))
		}
	}
	a.middleware = append(a.middleware, middleware...)
	a.revision++
	return nil
}

// Handle declares a route.
func (a *App) Handle(method, pattern string, h Handler, options ...RouteOption) error {
	return a.handle(method, pattern, h, "", "", nil, callerSource(2), options...)
}

func (a *App) handle(method, pattern string, h Handler, pathPrefix, namePrefix string, groupMiddleware []Middleware, source Source, options ...RouteOption) error {
	if a == nil {
		return &StateError{Code: string(StateInvalid), Message: "nil app"}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.logger == nil {
		return &StateError{Code: string(StateInvalid), Message: "zero-value app"}
	}
	if a.frozen {
		return &StateError{Code: string(StateGraphFrozen), Message: "graph is frozen"}
	}
	effective := pathPrefix + pattern
	key := method + " " + effective
	if h == nil {
		return a.declarationError(DiagnosticNilHandler, fmt.Sprintf("handler for route %q must not be nil", key), source)
	}
	if !validMethod(method) {
		return a.declarationError(DiagnosticInvalidMethod, fmt.Sprintf("method %q for pattern %q must be an RFC 9110 token", method, effective), source)
	}
	if pathPrefix != "" && !strings.HasPrefix(pattern, "/") {
		return a.declarationError(DiagnosticInvalidPattern, fmt.Sprintf("pattern %q in group %q must begin with a slash", pattern, pathPrefix), source)
	}
	if !patternValid(effective) {
		return a.declarationError(DiagnosticInvalidPattern, fmt.Sprintf("pattern %q must be a path-only ServeMux pattern", effective), source)
	}
	o := routeOptions{}
	for i, option := range options {
		if option == nil {
			return a.declarationError(DiagnosticInvalidState, fmt.Sprintf("option for route %q must not be nil", key), source)
		}
		if err := option(&o); err != nil {
			return fmt.Errorf("apply route option %d: %w", i, a.declarationError(DiagnosticInvalidState, fmt.Sprintf("option for route %q is invalid", key), source))
		}
	}
	for _, m := range append(slices.Clone(groupMiddleware), o.middleware...) {
		if m == nil {
			return a.declarationError(DiagnosticNilMiddleware, fmt.Sprintf("middleware for route %q must not be nil", key), source)
		}
	}
	name := o.name
	if name != "" {
		name = namePrefix + name
	}
	r := Route{Method: method, Pattern: effective, Name: name, Source: source, Order: a.nextOrder}
	a.nextOrder++
	a.declarations = append(a.declarations, declaration{route: r, handler: h, middleware: append(slices.Clone(groupMiddleware), o.middleware...)})
	a.revision++
	return nil
}

// Get declares GET.
func (a *App) Get(p string, h Handler, o ...RouteOption) error {
	return a.handle("GET", p, h, "", "", nil, callerSource(2), o...)
}

// Post declares POST.
func (a *App) Post(p string, h Handler, o ...RouteOption) error {
	return a.handle("POST", p, h, "", "", nil, callerSource(2), o...)
}

// Put declares PUT.
func (a *App) Put(p string, h Handler, o ...RouteOption) error {
	return a.handle("PUT", p, h, "", "", nil, callerSource(2), o...)
}

// Patch declares PATCH.
func (a *App) Patch(p string, h Handler, o ...RouteOption) error {
	return a.handle("PATCH", p, h, "", "", nil, callerSource(2), o...)
}

// Delete declares DELETE.
func (a *App) Delete(p string, h Handler, o ...RouteOption) error {
	return a.handle("DELETE", p, h, "", "", nil, callerSource(2), o...)
}

// Group constructs a non-nested route group.
func (a *App) Group(prefix string, options ...GroupOption) (*Group, error) {
	if a == nil {
		return nil, &StateError{Code: string(StateInvalid), Message: "nil app"}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.logger == nil {
		return nil, &StateError{Code: string(StateInvalid), Message: "zero-value app"}
	}
	if a.frozen {
		return nil, &StateError{Code: string(StateGraphFrozen), Message: "graph is frozen"}
	}
	source := callerSource(2)
	if prefix == "" || !strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") || strings.ContainsAny(prefix, "{}?# \t\r\n") || !patternValid(prefix+"/") {
		return nil, a.declarationError(DiagnosticInvalidGroupPrefix, fmt.Sprintf("group prefix %q must be a static path without trailing slash", prefix), source)
	}
	o := groupOptions{}
	for i, option := range options {
		if option == nil {
			return nil, fmt.Errorf("apply group option %d: %w", i, a.declarationError(DiagnosticInvalidState, fmt.Sprintf("option for group %q must not be nil", prefix), source))
		}
		if err := option(&o); err != nil {
			return nil, fmt.Errorf("apply group option %d: %w", i, a.declarationError(DiagnosticInvalidState, fmt.Sprintf("option for group %q is invalid", prefix), source))
		}
	}
	for _, m := range o.middleware {
		if m == nil {
			return nil, a.declarationError(DiagnosticNilMiddleware, fmt.Sprintf("middleware for group %q must not be nil", prefix), source)
		}
	}
	a.revision++
	return &Group{app: a, prefix: prefix, namePrefix: o.namePrefix, middleware: slices.Clone(o.middleware)}, nil
}

// Use adds middleware to a group.
func (g *Group) Use(middleware ...Middleware) error {
	if g == nil || g.app == nil {
		return &StateError{Code: string(StateInvalid), Message: "zero-value group"}
	}
	g.app.mu.Lock()
	defer g.app.mu.Unlock()
	if g.app.frozen {
		return &StateError{Code: string(StateGraphFrozen), Message: "graph is frozen"}
	}
	for _, m := range middleware {
		if m == nil {
			return g.app.declarationError(DiagnosticNilMiddleware, fmt.Sprintf("middleware for group %q must not be nil", g.prefix), callerSource(2))
		}
	}
	g.middleware = append(g.middleware, middleware...)
	g.app.revision++
	return nil
}
func (g *Group) route(method, p string, h Handler, o ...RouteOption) error {
	if g == nil || g.app == nil {
		return &StateError{Code: string(StateInvalid), Message: "zero-value group"}
	}
	return g.app.handle(method, p, h, g.prefix, g.namePrefix, slices.Clone(g.middleware), callerSource(3), o...)
}

// Handle declares a grouped route.
func (g *Group) Handle(m, p string, h Handler, o ...RouteOption) error { return g.route(m, p, h, o...) }

// Get declares grouped GET.
func (g *Group) Get(p string, h Handler, o ...RouteOption) error { return g.route("GET", p, h, o...) }

// Post declares grouped POST.
func (g *Group) Post(p string, h Handler, o ...RouteOption) error { return g.route("POST", p, h, o...) }

// Put declares grouped PUT.
func (g *Group) Put(p string, h Handler, o ...RouteOption) error { return g.route("PUT", p, h, o...) }

// Patch declares grouped PATCH.
func (g *Group) Patch(p string, h Handler, o ...RouteOption) error {
	return g.route("PATCH", p, h, o...)
}

// Delete declares grouped DELETE.
func (g *Group) Delete(p string, h Handler, o ...RouteOption) error {
	return g.route("DELETE", p, h, o...)
}

func diagLess(a, b Diagnostic) bool {
	if a.Order != b.Order {
		return a.Order < b.Order
	}
	if a.Code != b.Code {
		return a.Code < b.Code
	}
	return a.Message < b.Message
}

// Build validates and freezes the graph.
func (a *App) Build() error {
	if a == nil {
		return &StateError{Code: string(StateInvalid), Message: "nil app"}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.logger == nil {
		return &StateError{Code: string(StateInvalid), Message: "zero-value app"}
	}
	if a.frozen {
		return nil
	}
	if a.buildRevision == a.revision && a.buildErr != nil {
		return cloneBuildError(a.buildErr)
	}
	diagnostics := slices.Clone(a.diagnostics)
	seenRoute, seenName := map[string]Route{}, map[string]Route{}
	mux := http.NewServeMux()
	for _, d := range a.declarations {
		key := d.route.Method + " " + d.route.Pattern
		first, duplicateRoute := seenRoute[key]
		if duplicateRoute {
			diagnostics = append(diagnostics, Diagnostic{Code: string(DiagnosticDuplicateRoute), Message: fmt.Sprintf("route %q is already declared%s", key, at(first.Source)), Source: d.route.Source, Order: d.route.Order})
		} else {
			seenRoute[key] = d.route
		}
		if d.route.Name != "" {
			if first, ok := seenName[d.route.Name]; ok {
				diagnostics = append(diagnostics, Diagnostic{Code: string(DiagnosticDuplicateName), Message: fmt.Sprintf("route name %q is already used%s", d.route.Name, at(first.Source)), Source: d.route.Source, Order: d.route.Order})
			} else {
				seenName[d.route.Name] = d.route
			}
		}
		if duplicateRoute {
			continue
		}
		h := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.serveHandler(w, r, d.handler, d.route.Pattern) }))
		chain := append(slices.Clone(a.middleware), d.middleware...)
		for i := len(chain) - 1; i >= 0; i-- {
			h = chain[i](h)
		}
		if err := safeMuxHandle(mux, key, h); err != nil {
			diagnostics = append(diagnostics, Diagnostic{Code: string(DiagnosticRouteConflict), Message: fmt.Sprintf("route %q conflicts with another pattern", key), Source: d.route.Source, Order: d.route.Order})
		}
	}
	sort.SliceStable(diagnostics, func(i, j int) bool { return diagLess(diagnostics[i], diagnostics[j]) })
	a.buildRevision = a.revision
	a.buildDiagnostics = slices.Clone(diagnostics)
	if len(diagnostics) > 0 {
		a.buildErr = &BuildError{Diagnostics: slices.Clone(diagnostics)}
		return cloneBuildError(a.buildErr)
	}
	routes := make([]Route, 0, len(a.declarations))
	for _, d := range a.declarations {
		routes = append(routes, d.route)
	}
	sort.SliceStable(routes, func(i, j int) bool {
		x, y := routes[i], routes[j]
		if x.Pattern != y.Pattern {
			return x.Pattern < y.Pattern
		}
		if x.Method != y.Method {
			return x.Method < y.Method
		}
		if x.Name != y.Name {
			return x.Name < y.Name
		}
		return x.Order < y.Order
	})
	a.routes = routes
	a.mux = mux
	a.frozen = true
	a.buildErr = nil
	return nil
}

func at(source Source) string {
	if location := source.short(); location != "" {
		return " at " + location
	}
	return ""
}

func safeMuxHandle(mux *http.ServeMux, pattern string, h http.Handler) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("mux conflict")
		}
	}()
	mux.Handle(pattern, h)
	return nil
}
func cloneBuildError(err error) error {
	var b *BuildError
	if errors.As(err, &b) {
		return &BuildError{Diagnostics: slices.Clone(b.Diagnostics)}
	}
	return err
}

// Routes returns a defensive graph copy.
func (a *App) Routes() ([]Route, error) {
	if a == nil {
		return nil, &StateError{Code: string(StateInvalid), Message: "nil app"}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.logger == nil {
		return nil, &StateError{Code: string(StateInvalid), Message: "zero-value app"}
	}
	if !a.frozen {
		return nil, &StateError{Code: string(StateGraphUnbuilt), Message: "graph is not built"}
	}
	return slices.Clone(a.routes), nil
}

// Diagnostics returns a defensive diagnostic copy.
func (a *App) Diagnostics() []Diagnostic {
	if a == nil {
		return []Diagnostic{}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.buildRevision == a.revision {
		return slices.Clone(a.buildDiagnostics)
	}
	return slices.Clone(a.diagnostics)
}

// ServeHTTP serves only frozen state.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if a == nil {
		http.Error(w, "Internal Server Error", 500)
		return
	}
	a.mu.RLock()
	mux := a.mux
	frozen := a.frozen
	a.mu.RUnlock()
	if !frozen || mux == nil {
		http.Error(w, "Internal Server Error", 500)
		return
	}
	mux.ServeHTTP(w, r)
}

func (a *App) serveHandler(w http.ResponseWriter, r *http.Request, h Handler, pattern string) {
	tw := &trackingWriter{ResponseWriter: w, finalOnly: a.errorHandler != nil}
	var saved http.Header
	if a.errorHandler != nil {
		saved = saveBodyHeaders(w.Header())
	}
	err := h(&Ctx{Response: tw, Request: r})
	if err == nil {
		return
	}
	status, code, message := 500, "internal_error", "Internal Server Error"
	var failure *Failure
	known := errors.As(err, &failure) && failure != nil && failure.Status >= 400 && failure.Status <= 599 && failure.Code != "" && failure.Public != ""
	if known {
		status, code, message = failure.Status, failure.Code, failure.Public
	}
	class := handlerClassUnknown
	if known {
		class = handlerClassKnown
	}
	a.logger.ErrorContext(r.Context(), "handler_error", "committed", tw.committed, "class", string(class), "status", status, "code", map[bool]string{true: code, false: ""}[known], "method", r.Method, "route_pattern", pattern)
	if a.errorHandler != nil {
		var response http.ResponseWriter = tw
		if tw.committed {
			response = &sealedWriter{header: tw.Header().Clone()}
		} else {
			restoreBodyHeaders(w.Header(), saved)
		}
		a.errorHandler(&Ctx{Response: response, Request: r}, err)
		if !tw.committed {
			restoreBodyHeaders(w.Header(), saved)
		}
	}
	if tw.committed {
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	tw.WriteHeader(status)
	body, marshalErr := json.Marshal(struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{Code: code, Message: message})
	if marshalErr != nil {
		a.logger.ErrorContext(r.Context(), "handler_response_encode_failed", "committed", tw.committed)
		return
	}
	body = append(body, '\n')
	if _, writeErr := tw.Write(body); writeErr != nil {
		a.logger.ErrorContext(r.Context(), "handler_response_write_failed", "committed", tw.committed)
	}
}

type handlerClass string

const (
	handlerClassKnown   handlerClass = "known"
	handlerClassUnknown handlerClass = "unknown"
)

var bodyHeaders = [...]string{"Content-Length", "Content-Encoding"}

func saveBodyHeaders(header http.Header) http.Header {
	saved := http.Header{}
	for _, key := range bodyHeaders {
		if values, ok := header[key]; ok {
			saved[key] = slices.Clone(values)
		}
	}
	return saved
}

func restoreBodyHeaders(header, saved http.Header) {
	for _, key := range bodyHeaders {
		if values, ok := saved[key]; ok {
			header[key] = slices.Clone(values)
		} else {
			delete(header, key)
		}
	}
}

var errResponseStarted = errors.New("response already started")

type sealedWriter struct{ header http.Header }

func (w *sealedWriter) Header() http.Header       { return w.header }
func (w *sealedWriter) Write([]byte) (int, error) { return 0, errResponseStarted }
func (w *sealedWriter) WriteHeader(int)           {}

type trackingWriter struct {
	http.ResponseWriter
	committed bool

	finalOnly bool
}

func (w *trackingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *trackingWriter) WriteHeader(status int) {
	informational := status >= 100 && status <= 199 && status != http.StatusSwitchingProtocols
	if !w.finalOnly || !informational {
		w.committed = true
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *trackingWriter) Write(p []byte) (int, error) {
	w.committed = true
	return w.ResponseWriter.Write(p)
}
func (w *trackingWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		w.committed = true
		f.Flush()
		return
	}
	_ = w.FlushError()
}
func (w *trackingWriter) FlushError() error {
	before := w.committed
	w.committed = true
	target := flushTarget(w.ResponseWriter)
	if f, ok := target.(interface{ FlushError() error }); ok {
		err := f.FlushError()
		if errors.Is(err, http.ErrNotSupported) {
			w.flushUnsupported(before)
		}
		return err
	}
	if f, ok := target.(http.Flusher); ok {
		f.Flush()
		return nil
	}
	w.flushUnsupported(before)
	return http.ErrNotSupported
}

func flushTarget(w http.ResponseWriter) http.ResponseWriter {
	for {
		switch t := w.(type) {
		case interface{ FlushError() error }, http.Flusher:
			return w
		case interface{ Unwrap() http.ResponseWriter }:
			w = t.Unwrap()
		default:
			return nil
		}
	}
}

func (w *trackingWriter) flushUnsupported(before bool) {
	if w.finalOnly {
		w.committed = before
	}
}
func (w *trackingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	c, b, err := h.Hijack()
	if err == nil {
		w.committed = true
	}
	return c, b, err
}

// Path reverses a named route with exact wildcard values.
func (a *App) Path(name string, values map[string]string) (string, error) {
	routes, err := a.Routes()
	if err != nil {
		return "", fmt.Errorf("read routes for reverse path: %w", err)
	}
	var found *Route
	for i := range routes {
		if routes[i].Name == name {
			found = &routes[i]
			break
		}
	}
	if found == nil || name == "" {
		return "", &StateError{Code: string(StateUnknownRouteName), Message: "unknown route name"}
	}
	return reverse(found.Pattern, values)
}

func reverse(pattern string, values map[string]string) (string, error) {
	used := map[string]bool{}
	parts := strings.Split(pattern, "/")
	for i, p := range parts {
		if !strings.HasPrefix(p, "{") || !strings.HasSuffix(p, "}") {
			continue
		}
		key := strings.TrimSuffix(strings.TrimPrefix(p, "{"), "}")
		if key == "$" {
			parts[i] = ""
			continue
		}
		catch := strings.HasSuffix(key, "...")
		key = strings.TrimSuffix(key, "...")
		if used[key] {
			return "", mismatch()
		}
		v, ok := values[key]
		if !ok || !utf8.ValidString(v) || (!catch && v == "") {
			return "", mismatch()
		}
		used[key] = true
		if catch {
			segments := strings.Split(v, "/")
			for j := range segments {
				segments[j] = url.PathEscape(segments[j])
			}
			parts[i] = strings.Join(segments, "/")
		} else {
			parts[i] = url.PathEscape(v)
		}
	}
	if len(used) != len(values) {
		return "", mismatch()
	}
	return strings.Join(parts, "/"), nil
}
func mismatch() error {
	return &StateError{Code: string(StateReverseValueMismatch), Message: "route values do not exactly match wildcards"}
}

var _ http.Handler = (*App)(nil)
var _ interface{ Unwrap() http.ResponseWriter } = (*trackingWriter)(nil)
