// Package frank provides an immutable net/http application graph.
//
// # Find your way
//
//   - Render HTML pages: package view.
//   - Serve a front end that Vite builds: package vite.
//   - Run the server and Vite together while you develop: "go tool frank dev".
//   - List an app's routes: "go tool frank routes", with the small program that
//     package inspection shows.
//   - Link to a named route: [App.Path].
//   - Find out why a request failed: [WithErrorHandler].
//
// Packages frank, view and inspection have runnable examples in their
// example_test.go files.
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
// The vite package's Assets.Handler is for public files only, and checks no
// authorization. It serves embedded files that the Vite manifest lists, cached
// for a year, or that a built script names, with no-cache. It answers Range
// only when the request accepts no compression.
//
// Serve private or large media from its own authenticated route instead. That
// route's handler can call [http.ServeContent] to answer Range and conditional
// requests. Frank GET routes also answer HEAD, because [http.ServeMux] matches
// HEAD requests to GET patterns; ServeContent writes no body for HEAD.
//
// # Errors after the response starts
//
// A handler that writes part of a response and then returns an error can't
// take that part back. Frank leaves the response alone, so visitors get the
// partial page as if it were complete. To avoid that, build the page before
// writing any of it. If you can't, panic with
// [http.ErrAbortHandler], which makes the client see a failed request. Neither
// Frank nor net/http logs that panic, so log the cause first. Middleware that
// recovers from panics must panic again with http.ErrAbortHandler.
//
// A deferred Close, such as a zip or gzip writer's, also starts the response
// when a handler returns an error, and can send a valid empty file, so close it
// only after everything has worked, or build the file first.
//
// A flush starts the response too. If middleware has a Flush method that
// silently does nothing, Frank can't tell, and visitors get an empty page when
// the handler then fails. Remove that method.
//
// # When something fails
//
// Declarations such as [App.Get] return an error, and [App.Build] returns
// every problem at once, with the file and line of each. Check both.
//
// When a handler returns an error before the response starts, the visitor gets
// a short JSON body without the cause. Frank discards the error itself unless
// you ask for it. [WithLogger] logs that a handler failed, with its route and
// status but not the error. To read the error, set [WithErrorHandler]:
//
//	app, err := frank.New(
//		frank.WithLogger(slog.Default()),
//		frank.WithErrorHandler(func(c *frank.Ctx, err error) {
//			slog.Error("handler failed", "error", err)
//			var failed *view.Error
//			if errors.As(err, &failed) {
//				slog.Error("view failed", "reason", errors.Unwrap(failed))
//			}
//		}),
//	)
//
// An error from the view package names the template and the line, and
// [errors.Unwrap] on its Error gives the reason. The reason can hold visitors'
// data, so treat it as private.
//
// If a route is missing or answers the wrong path, list the app's routes with
// "go tool frank routes". Package inspection shows the program it needs.
package frank

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"
)

// Handler is a Frank HTTP handler.
type Handler func(*Ctx) error

// Middleware is ordinary net/http middleware.
type Middleware func(http.Handler) http.Handler

// Ctx contains only HTTP request state.
//
// To flush, hijack or set deadlines, pass Response to
// [http.NewResponseController] and check the error. In a route handler,
// Response always has Flush and Hijack methods, so a type assertion succeeds
// even when the connection can't do either. It has no ReadFrom, so large copies
// go through a buffer, and it has no Push.
//
// Libraries that look for Flush and Hijack can be misled when middleware hides
// the connection, as [http.TimeoutHandler] and loggers without an Unwrap method
// do. Then a WebSocket can seem to open when it can't. And if a route serves
// another App or router, middleware there can take a refused flush for the start
// of the response, so a handler that flushes and then fails can send a 200. Give
// the middleware that hides the connection an Unwrap method, keep those routes
// outside http.TimeoutHandler, and flush only once the handler can no longer
// fail.
//
// In a route handler, Response also has a CloseNotify method, for older code such
// as gin's c.Stream. It signals when the request's context ends, so a deadline set by
// middleware signals it too, and when the handler returns. New code should use
// c.Request.Context().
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
	file := filepath.Base(s.File)
	if !utf8.ValidString(file) || strings.ContainsFunc(file, func(r rune) bool { return !unicode.IsPrint(r) }) {
		file = strconv.Quote(file)
	}
	return fmt.Sprintf("%s:%d", file, s.Line)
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
	// DiagnosticNilMiddleware reports a nil middleware declaration, or
	// middleware that returned a nil handler during Build.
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
	built            atomic.Pointer[graph]
	logger           *slog.Logger
	errorHandler     func(*Ctx, error)
	middleware       []Middleware
	declarations     []declaration
	diagnostics      []Diagnostic
	nextOrder        int
	buildErr         error
	buildDiagnostics []Diagnostic
	buildRevision    int
	revision         int
}

type graph struct {
	routes []Route
	mux    *http.ServeMux
}

func (a *App) frozen() bool { return a.built.Load() != nil }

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
// [WithErrorHandler]. If Frank then can't write its own JSON response, it also
// logs handler_response_write_failed.
func WithLogger(logger *slog.Logger) Option {
	return func(a *App) error {
		if logger == nil {
			return &StateError{Code: string(StateInvalid), Message: "logger must not be nil"}
		}
		return a.configure(func() { a.logger = logger })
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
		return a.configure(func() { a.errorHandler = handle })
	}
}

func (a *App) configure(set func()) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.frozen() {
		return frozen("options")
	}
	set()
	return nil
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

func firstSpace(s string) (space rune, found bool) {
	for _, r := range s {
		if unicode.IsSpace(r) {
			return r, true
		}
	}
	return 0, false
}

func validatePattern(pattern string) bool {
	if !strings.HasPrefix(pattern, "/") || strings.ContainsAny(pattern, "?#") {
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
//
// Build calls each middleware once for each route it wraps. State that the
// middleware creates, such as a rate limiter's counters, belongs to one route.
// To share it between routes, create it outside the middleware.
func (a *App) Use(middleware ...Middleware) error {
	if a == nil {
		return &StateError{Code: string(StateInvalid), Message: nilApp}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.logger == nil {
		return &StateError{Code: string(StateInvalid), Message: zeroApp}
	}
	if a.frozen() {
		return frozen("app middleware")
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
		return &StateError{Code: string(StateInvalid), Message: nilApp}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.logger == nil {
		return &StateError{Code: string(StateInvalid), Message: zeroApp}
	}
	if a.frozen() {
		return frozen(fmt.Sprintf("route %q", method+" "+pathPrefix+pattern))
	}
	effective := pathPrefix + pattern
	key := method + " " + effective
	if h == nil {
		return a.declarationError(DiagnosticNilHandler, fmt.Sprintf("handler for route %q must not be nil", key), source)
	}
	if !validMethod(method) {
		return a.declarationError(DiagnosticInvalidMethod, fmt.Sprintf("method %q for pattern %q must be an RFC 9110 token", method, effective), source)
	}
	_, spaced := firstSpace(pattern)
	if spaced || pathPrefix != "" && !strings.HasPrefix(pattern, "/") || !patternValid(effective) {
		return a.declarationError(DiagnosticInvalidPattern, patternMessage(pattern, pathPrefix), source)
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
		return nil, &StateError{Code: string(StateInvalid), Message: nilApp}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.logger == nil {
		return nil, &StateError{Code: string(StateInvalid), Message: zeroApp}
	}
	if a.frozen() {
		return nil, frozen(fmt.Sprintf("group %q", prefix))
	}
	source := callerSource(2)
	if space, found := firstSpace(prefix); found {
		return nil, a.declarationError(DiagnosticInvalidGroupPrefix, fmt.Sprintf("group prefix %q must be a static path without trailing slash or white space, but has %U", prefix, space), source)
	}
	if prefix == "" || !strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") || strings.ContainsAny(prefix, "{}?#") || !patternValid(prefix+"/") {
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

// Use adds middleware to a group. It covers only the routes that the group
// declares afterwards. [App.Use] covers every route, in any order.
func (g *Group) Use(middleware ...Middleware) error {
	if g == nil || g.app == nil {
		return &StateError{Code: string(StateInvalid), Message: zeroGroup}
	}
	g.app.mu.Lock()
	defer g.app.mu.Unlock()
	if g.app.frozen() {
		return frozen(fmt.Sprintf("middleware for group %q", g.prefix))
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
		return &StateError{Code: string(StateInvalid), Message: zeroGroup}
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
		return &StateError{Code: string(StateInvalid), Message: nilApp}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.logger == nil {
		return &StateError{Code: string(StateInvalid), Message: zeroApp}
	}
	if a.frozen() {
		return nil
	}
	if a.buildRevision == a.revision && a.buildErr != nil {
		return cloneBuildError(a.buildErr)
	}
	diagnostics := slices.Clone(a.diagnostics)
	seenRoute, seenName := map[string]Route{}, map[string]Route{}
	mux := http.NewServeMux()
	var registered []Route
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
			if nilHandler(h) {
				diagnostics = append(diagnostics, Diagnostic{Code: string(DiagnosticNilMiddleware), Message: fmt.Sprintf("middleware %d of %d for route %q returned a nil handler", i+1, len(chain), key), Source: d.route.Source, Order: d.route.Order})
				h = http.NotFoundHandler()
			}
		}
		if err := safeMuxHandle(mux, key, h); err != nil {
			diagnostics = append(diagnostics, Diagnostic{Code: string(DiagnosticRouteConflict), Message: conflictMessage(key, registered), Source: d.route.Source, Order: d.route.Order})
		} else {
			registered = append(registered, d.route)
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
	a.buildErr = nil
	a.built.Store(&graph{routes: routes, mux: mux})
	return nil
}

func nilHandler(h http.Handler) bool {
	f, ok := h.(http.HandlerFunc)
	return h == nil || ok && f == nil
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
	routes, err := a.builtRoutes()
	return slices.Clone(routes), err
}

func (a *App) builtRoutes() ([]Route, error) {
	if a == nil {
		return nil, &StateError{Code: string(StateInvalid), Message: nilApp}
	}
	if built := a.built.Load(); built != nil {
		return built.routes, nil
	}

	if a.logger == nil {
		return nil, &StateError{Code: string(StateInvalid), Message: zeroApp}
	}
	return nil, &StateError{Code: string(StateGraphUnbuilt), Message: "the app is not built; call Build first and check its error"}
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
	built := a.built.Load()
	if built == nil {
		http.Error(w, "Internal Server Error", 500)
		return
	}
	if outer, ok := w.(*trackingWriter); ok && !canFlush(outer) {
		w = mountedWriter{outer}
	}
	built.mux.ServeHTTP(w, r)
}

func (a *App) serveHandler(w http.ResponseWriter, r *http.Request, h Handler, pattern string) {
	tw := &trackingWriter{ResponseWriter: w, request: r}
	defer tw.endCloseNotify()
	saved := saveBodyHeaders(w.Header())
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
	if !tw.committed {
		restoreBodyHeaders(w.Header(), saved)
	}
	if a.errorHandler != nil {
		var response http.ResponseWriter = tw
		if tw.committed {
			response = &sealedWriter{header: w.Header().Clone()}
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

func saveBodyHeaders(header http.Header) (saved [len(bodyHeaders)][]string) {
	for i, key := range bodyHeaders {
		saved[i] = slices.Clone(header[key])
	}
	return saved
}

func restoreBodyHeaders(header http.Header, saved [len(bodyHeaders)][]string) {
	for i, key := range bodyHeaders {
		if saved[i] == nil {
			delete(header, key)
		} else {
			header[key] = slices.Clone(saved[i])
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
	request   *http.Request

	closeMu   sync.Mutex
	returned  bool
	closed    chan bool
	stopWatch func() bool
}

func (w *trackingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// WriteHeader counts as a start only for 101 and the final statuses that
// net/http accepts. Other informational statuses come before the response, and
// net/http panics on the rest without sending anything.
func (w *trackingWriter) WriteHeader(status int) {
	if status == http.StatusSwitchingProtocols || status >= 200 && status <= 999 {
		w.committed = true
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *trackingWriter) Write(p []byte) (int, error) {
	w.committed = true
	return w.ResponseWriter.Write(p)
}

// Flush asks through FlushError, so that a writer with both methods can say it
// can't flush.
func (w *trackingWriter) Flush() {
	_ = w.FlushError()
}

// FlushError counts as a start unless the flush isn't supported. It can't see
// what middleware sent before it refused the flush.
func (w *trackingWriter) FlushError() error {
	before := w.committed
	w.committed = true
	target := flushTarget(w.ResponseWriter)
	if f, ok := target.(interface{ FlushError() error }); ok {
		err := f.FlushError()
		if errors.Is(err, http.ErrNotSupported) {
			w.committed = before
		}
		return err
	}
	if f, ok := target.(http.Flusher); ok {
		f.Flush()
		return nil
	}
	w.committed = before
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

func (w *trackingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h := hijackTarget(w.ResponseWriter)
	if h == nil {
		return nil, nil, http.ErrNotSupported
	}
	c, b, err := h.Hijack()
	if err == nil {
		w.committed = true
	}
	return c, b, err
}

func hijackTarget(w http.ResponseWriter) http.Hijacker {
	for {
		switch t := w.(type) {
		case http.Hijacker:
			return t
		case interface{ Unwrap() http.ResponseWriter }:
			w = t.Unwrap()
		default:
			return nil
		}
	}
}

// CloseNotify returns the same channel on every call, because older code calls
// it inside a loop. The channel gets one value, when the request's context ends
// or the handler returns.
func (w *trackingWriter) CloseNotify() <-chan bool {
	w.closeMu.Lock()
	defer w.closeMu.Unlock()
	if w.closed == nil {
		closed := make(chan bool, 1)
		w.closed = closed
		if w.returned {
			closed <- true
			return closed
		}
		w.stopWatch = context.AfterFunc(w.request.Context(), func() { closed <- true })
	}
	return w.closed
}

func (w *trackingWriter) endCloseNotify() {
	w.closeMu.Lock()
	defer w.closeMu.Unlock()
	w.returned = true
	if w.stopWatch != nil && w.stopWatch() {
		w.closed <- true
	}
}

type mountedWriter struct{ outer *trackingWriter }

func (w mountedWriter) Header() http.Header         { return w.outer.Header() }
func (w mountedWriter) Write(p []byte) (int, error) { return w.outer.Write(p) }
func (w mountedWriter) WriteHeader(status int)      { w.outer.WriteHeader(status) }
func (w mountedWriter) Unwrap() http.ResponseWriter { return w.outer }
func (w mountedWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.outer.Hijack()
}

func canFlush(w http.ResponseWriter) bool {
	for {
		switch t := w.(type) {
		case *trackingWriter:
			w = t.ResponseWriter
		case interface{ FlushError() error }, http.Flusher:
			return true
		case interface{ Unwrap() http.ResponseWriter }:
			w = t.Unwrap()
		default:
			return false
		}
	}
}

// Path reverses a named route with exact wildcard values.
//
// Path refuses values that aren't valid UTF-8, an empty value for a
// single-segment wildcard, and values that would make a link to another page.
// For a single-segment wildcard, those are ".", ".." and "/". For a catch-all,
// they are values with a "." or ".." segment, and values that would make the
// link start with "//".
//
// Path accepts a catch-all value that puts two slashes in a row later in the
// link, but it's better to clean it first. The server redirects to the address
// with one slash, so the handler gets "a/b" for "a//b". Before Go 1.27, that
// redirect also escapes the address twice. Then "a b" arrives as "a%20b", and a
// route such as /my%20files/{path...} isn't found. On Go 1.25, a browser that
// submits a POST form to such a link follows the redirect without its data.
//
// A value can match a more specific route. If an app has both /posts/{slug} and
// /posts/about, the slug "about" makes a link to /posts/about.
//
// Path's errors never show a value, but they repeat an unknown route name or an
// unexpected key when it is short and plain. If you take a name or a key from a
// request, a visitor's text can therefore appear in your logs.
func (a *App) Path(name string, values map[string]string) (string, error) {
	routes, err := a.builtRoutes()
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
		return "", &StateError{Code: string(StateUnknownRouteName), Message: unknownNameMessage(name, routes)}
	}
	return reverse(*found, values)
}

func reverse(route Route, values map[string]string) (string, error) {
	used := map[string]bool{}
	parts := strings.Split(route.Pattern, "/")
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
			return "", mismatch(route, values)
		}
		v, ok := values[key]
		if !ok || !utf8.ValidString(v) || (!catch && (v == "" || v == "/")) {
			return "", mismatch(route, values)
		}
		used[key] = true
		segments := []string{v}
		if catch {
			segments = strings.Split(v, "/")
		}
		for j, segment := range segments {
			if segment == "." || segment == ".." {
				return "", mismatch(route, values)
			}
			segments[j] = url.PathEscape(segment)
		}
		parts[i] = strings.Join(segments, "/")
	}
	if len(used) != len(values) {
		return "", mismatch(route, values)
	}
	path := strings.Join(parts, "/")
	if strings.HasPrefix(path, "//") {
		return "", mismatch(route, values)
	}
	return path, nil
}
func mismatch(route Route, values map[string]string) error {
	return &StateError{Code: string(StateReverseValueMismatch), Message: mismatchMessage(route, values)}
}

var _ http.Handler = (*App)(nil)
var _ interface{ Unwrap() http.ResponseWriter } = (*trackingWriter)(nil)

const (
	nilApp    = "nil app; create one with frank.New and check its error"
	zeroApp   = "zero-value app; create one with frank.New"
	zeroGroup = "zero-value group; create one with App.Group and check its error"
)

func frozen(declared string) error {
	return &StateError{Code: string(StateGraphFrozen), Message: "cannot add " + declared + " because the app is already built; call Build last"}
}

func conflictMessage(key string, registered []Route) string {
	for _, route := range registered {
		other := route.Method + " " + route.Pattern
		mux := http.NewServeMux()
		if safeMuxHandle(mux, other, http.NotFoundHandler()) != nil {
			continue
		}
		if safeMuxHandle(mux, key, http.NotFoundHandler()) != nil {
			overlap := "both match some paths"
			if !strings.HasPrefix(key, route.Method+" ") {
				overlap = "a GET route also answers HEAD,"
			}
			return fmt.Sprintf("route %q conflicts with route %q%s; %s and neither is more specific", key, other, at(route.Source), overlap)
		}
	}
	return fmt.Sprintf("route %q could not be registered; check that its middleware returns a handler", key)
}

func patternMessage(pattern, prefix string) string {
	if i := strings.IndexAny(pattern, " \t"); i > 0 {
		method, rest := pattern[:i], strings.TrimLeft(pattern[i:], " \t")
		if validMethod(method) && strings.HasPrefix(rest, "/") {
			if _, spaced := firstSpace(rest); spaced || !patternValid(prefix+rest) {
				return fmt.Sprintf("pattern %q must not include a method, and %s", pattern, patternMessage(rest, prefix))
			}
			return fmt.Sprintf("pattern %q must not include a method; pass only the path to a method such as Get, or use Handle(%q, %q, handler)", pattern, method, rest)
		}
	}
	effective := prefix + pattern
	if space, found := firstSpace(effective); found {
		return fmt.Sprintf("pattern %q must be a path-only ServeMux pattern without white space, but has %U", pattern, space)
	}
	clean := path.Clean(effective)
	if strings.HasSuffix(effective, "/") && clean != "/" {
		clean += "/"
	}
	switch {
	case !strings.HasPrefix(pattern, "/") && prefix != "":
		return fmt.Sprintf("pattern %q in group %q must begin with a slash", pattern, prefix)
	case !strings.HasPrefix(pattern, "/"):
		return fmt.Sprintf("pattern %q must begin with a slash", pattern)
	case strings.ContainsAny(effective, "?#"):
		return fmt.Sprintf("pattern %q must be a path without a query or a fragment", effective)
	case clean != effective:
		return fmt.Sprintf("pattern %q can never match, because requests use the clean path %q", effective, clean)
	default:
		return fmt.Sprintf("pattern %q has a malformed wildcard; use a whole segment such as {id}, or {path...} or {$} at the end, and name each one with a different Go identifier", effective)
	}
}

const (
	maxSuggestions = 3

	minContainedLength = 3
	maxAddedLength     = 2
	maxListedKeys      = 5
)

var plainName = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,100}$`)

func unknownNameMessage(name string, routes []Route) string {
	if name == "" {
		return "a route name is required"
	}
	const advice = "; use a name declared with frank.Name, including any group prefix"
	if !plainName.MatchString(name) {
		return "no route has that name" + advice
	}
	var similar, prefixed, partial []string
	for _, route := range routes {
		switch {
		case strings.HasSuffix(route.Name, "."+name):
			prefixed = append(prefixed, route.Name)
			similar = append(similar, route.Name)
		case strings.EqualFold(route.Name, name):
			similar = append(similar, route.Name)
		case similarByPart(name, route.Name):
			partial = append(partial, route.Name)
		}
	}
	unknown := fmt.Sprintf("no route is named %q", name)
	if len(prefixed) > maxSuggestions {
		return fmt.Sprintf("%s; %d route names end in %q, such as %q; use the full name, including any group prefix", unknown, len(prefixed), "."+name, slices.Min(prefixed))
	}
	if len(similar) == 0 {
		similar = partial
	}
	if len(similar) == 0 || len(similar) > maxSuggestions {
		return unknown + advice
	}
	slices.Sort(similar)
	return fmt.Sprintf("%s; did you mean %s?", unknown, quoted(similar, " or "))
}

func similarByPart(name, declared string) bool {
	nameLength, declaredLength := utf8.RuneCountInString(name), utf8.RuneCountInString(declared)
	if min(nameLength, declaredLength) < minContainedLength {
		return false
	}
	if strings.Contains(declared, name) {
		return true
	}
	return strings.HasSuffix(name, "/"+declared) ||
		strings.Contains(name, declared) && nameLength-declaredLength <= maxAddedLength
}

func mismatchMessage(route Route, values map[string]string) string {
	wildcards := map[string]bool{}
	var missing, empty, invalid, elsewhere, unexpected []string
	for i, segment := range strings.Split(route.Pattern, "/") {
		if !strings.HasPrefix(segment, "{") || segment == "{$}" {
			continue
		}
		key, catchAll := strings.CutSuffix(strings.Trim(segment, "{}"), "...")
		wildcards[key] = true
		switch value, ok := values[key]; {
		case !ok:
			missing = append(missing, key)
		case value == "" && !catchAll:
			empty = append(empty, key)
		case !utf8.ValidString(value):
			invalid = append(invalid, key)
		case leadsElsewhere(value, catchAll, i == 1):
			elsewhere = append(elsewhere, key)
		}
	}
	unexpectedCount := 0
	for key := range values {
		if wildcards[key] {
			continue
		}
		unexpectedCount++
		if plainName.MatchString(key) {
			unexpected = append(unexpected, key)
		}
	}
	var problems []string
	add := func(label string, keys []string) {
		if len(keys) > 0 {
			slices.Sort(keys)
			problems = append(problems, label+" "+quoted(keys, ", "))
		}
	}
	add("missing", missing)
	if unexpectedCount > 0 {
		problems = append(problems, unexpectedKeys(unexpected, unexpectedCount))
	}
	add("empty", empty)
	add("not valid UTF-8", invalid)
	add("would link to another page", elsewhere)
	return fmt.Sprintf("values for route %q must match the wildcards in %q: %s", route.Name, route.Pattern, strings.Join(problems, "; "))
}

func leadsElsewhere(value string, catchAll, leading bool) bool {
	if !catchAll {
		return value == "." || value == ".." || value == "/"
	}
	if leading && strings.HasPrefix(value, "/") {
		return true
	}
	return slices.ContainsFunc(strings.Split(value, "/"), func(segment string) bool { return segment == "." || segment == ".." })
}

func unexpectedKeys(plain []string, count int) string {
	if len(plain) == 0 {
		if count == 1 {
			return "1 unexpected key"
		}
		return fmt.Sprintf("%d unexpected keys", count)
	}
	slices.Sort(plain)
	plain = plain[:min(len(plain), maxListedKeys)]
	text := "unexpected " + quoted(plain, ", ")
	if more := count - len(plain); more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return text
}

func quoted(values []string, separator string) string {
	quotes := make([]string, len(values))
	for i, value := range values {
		quotes[i] = fmt.Sprintf("%q", value)
	}
	return strings.Join(quotes, separator)
}
