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
// Before you run "go tool frank", add it to your module once. That can also update
// Frank, unless you add @ and the version you use to the end:
//
//	go get -tool frankgo.dev/frank/cmd/frank
//
// Packages frank, view and inspection have runnable examples in their
// example_test.go files.
//
// # Guides
//
// Frank's guides come with this module as Markdown files, with all of their
// code. This command prints their folder:
//
//	go list -mod=readonly -m -f '{{.Dir}}/guides' frankgo.dev/frank
//
// If it prints only /guides, run "go mod download frankgo.dev/frank" and try
// again. A project with a vendor folder needs that when Frank isn't in Go's
// module cache.
//
//   - start.md builds a small app with named routes, a page, CSS and tests.
//   - routes.md covers names, links, groups and mistakes found at build time.
//   - views.md covers templates, CSS and embedding files.
//   - forms.md covers checking input, refusing posts from other websites,
//     security headers, error pages, logging and server timeouts.
//   - frontend.md covers TypeScript, npm and Vite, from hot reload to one binary.
//   - frameworks.md covers React, Vue, Svelte, Solid, Preact, Tailwind CSS and
//     htmx, or no build step at all.
//   - development.md covers running the server with "go tool frank dev".
//   - inspection.md covers the list of routes as a table or JSON.
//
// The files that the guides print are in _examples, in the same folder. Go keeps
// downloaded modules read-only, so run "chmod -R u+w" on your copy of an example
// before you change it. Without a network, put GOPROXY=off in front of a guide's
// go get commands, and Go uses the modules it already has.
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
// every problem at once, with the file and line of each. Check both. An app that
// is served before Build succeeds answers every request with status 500, and
// says why once, to your logger or else to standard error.
//
// When a handler returns an error before the response starts, the visitor gets
// a short JSON body without the cause. If the status is 500 or more, Frank
// writes a handler_error line to standard error, with the method, the route
// pattern and the status. Under frank dev, the line has the error too.
// Elsewhere it leaves the error out, because an error's text can hold visitors'
// data. [WithLogger] sends that event, and the events for other statuses, to
// your logger instead. To read the error in production, set [WithErrorHandler],
// which also stops the line on standard error:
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
// Frank doesn't catch panics. If a handler panics, net/http's server logs the
// panic with its value, which can hold visitors' data too.
//
// If a route is missing or answers the wrong path, list the app's routes with
// "go tool frank routes". Package inspection shows the program it needs. If
// "go tool frank dev" stops, its last lines say why and what to do next.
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
	"os"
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

	"frankgo.dev/frank/internal/plaintext"
)

// Handler is a Frank HTTP handler.
type Handler func(*Ctx) error

// Middleware is ordinary net/http middleware.
type Middleware func(http.Handler) http.Handler

// Ctx contains only HTTP request state.
//
// To flush, hijack or set deadlines, pass Response to
// [http.NewResponseController] and check the error. When Frank refuses a route
// handler's flush or hijack, the error matches [http.ErrNotSupported] with
// [errors.Is], but not with ==, and its text says why. A refused deadline gets
// only net/http's "feature not supported". Then check that every middleware's
// writer has an Unwrap method, and that the route isn't inside
// [http.TimeoutHandler]; in a test, use httptest.NewServer. Once a response has
// started, an error handler's Response refuses all of them with that same short
// text.
//
// In a route handler, Response always has Flush and Hijack methods, so a type
// assertion succeeds even when the connection can't do either. It has no
// ReadFrom, so large copies go through a buffer, and it has no Push.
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
	return fmt.Sprintf("%s:%d", plaintext.File(filepath.Base(s.File)), s.Line)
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
		return "nil *frank.BuildError returned as an error; return a plain nil instead"
	}
	total := len(e.Diagnostics)
	if total == 0 {
		return "frank build failed without diagnostics; only App.Build makes a complete BuildError"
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

// Failure describes a known public HTTP failure. Set Status from 400 to 599, Code
// and Public. If any of them is missing or out of range, Frank treats the error
// as unknown: its log line and its own JSON say 500, and Error starts by saying
// that the Failure is incomplete. An error handler decides for itself what
// visitors get.
type Failure struct {
	Status       int
	Code, Public string
	Cause        error
}

func (e *Failure) Error() string {
	if e == nil {
		return "nil *frank.Failure returned as an error; return a plain nil instead"
	}
	text := e.Public
	if e.Cause != nil {
		text = e.Cause.Error()
	}
	if e.Status >= 400 && e.Status <= 599 && e.Code != "" && e.Public != "" {
		return text
	}
	const incomplete = "incomplete frank.Failure: set Status from 400 to 599, Code and Public"
	if text == "" {
		return incomplete
	}
	return incomplete + ": " + text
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
		return "nil *frank.DiagnosticError returned as an error; return a plain nil instead"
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
		return "nil *frank.StateError returned as an error; return a plain nil instead"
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
	building         bool
	built            atomic.Pointer[graph]
	saidUnbuilt      atomic.Bool
	logger           *slog.Logger
	hasLogger        bool
	dev              bool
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
	a := &App{logger: slog.New(slog.NewTextHandler(io.Discard, nil)), dev: os.Getenv(devVariable) != ""}
	for i, option := range options {
		if option == nil {
			return nil, fmt.Errorf("apply app option %d: %w", i, &StateError{Code: string(StateInvalid), Message: "app option must not be nil; pass one such as frank.WithLogger(logger), or leave it out"})
		}
		if err := option(a); err != nil {
			return nil, fmt.Errorf("apply app option %d: %w", i, err)
		}
	}
	return a, nil
}

// WithLogger sets the logger for Frank's events. Without it, Frank discards
// them, with two exceptions, which go to standard error. If [WithErrorHandler]
// isn't set either, an error with status 500 or more writes one handler_error
// line. That line has only the method, the route pattern and the status, and one
// line per process says how to log the error. A [context.Canceled] after the
// visitor has left writes none. The other exception is app_not_built, which
// [App.ServeHTTP] describes.
//
// Writing to standard error has the limits of Go's log package. If it's a pipe
// that nobody reads, failing requests wait once it's full. If the pipe's reader
// has gone, the process ends. With any logger here, even one that discards
// everything, Frank writes nothing there for this app.
//
// Frank logs one handler_error event for each error a handler returns. The
// event records whether the response had started (committed), whether the error
// is a valid [Failure] (class), the status and failure code, the request
// method and the matched route pattern. It leaves out the URL and the error
// text, because both can hold private data. To log the cause, use
// [WithErrorHandler]. If Frank then can't write its own JSON response, it also
// logs handler_response_write_failed. Usually the visitor left, and there's nothing
// to do.
//
// Under frank dev, handler_error also has the error's text, here and on
// standard error. If unwrapping the error gives text that it leaves out, such
// as the reason behind an error from the view package, the event has that too,
// as cause. Frank does this for every app that [New] makes while the
// FRANK_DEV_READY_TOKEN environment variable is set. The frank dev command sets
// it. Never set it in production, because it puts visitors' data in your logs.
func WithLogger(logger *slog.Logger) Option {
	return func(a *App) error {
		if logger == nil {
			return &StateError{Code: string(StateInvalid), Message: "logger must not be nil; pass one such as slog.Default(), or leave out WithLogger"}
		}
		return a.configure(func() { a.logger, a.hasLogger = logger, true })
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
			return &StateError{Code: string(StateInvalid), Message: "error handler must not be nil; pass a func(*frank.Ctx, error), or leave out WithErrorHandler"}
		}
		return a.configure(func() { a.errorHandler = handle })
	}
}

func (a *App) configure(set func()) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.frozen() {
		return frozen("options" + at(callerSource(3)))
	}
	if a.building {
		return a.refuseWhileBuilding("options", callerSource(3))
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

// NamePrefix assigns a group name prefix. Frank adds it as it is, without a dot:
// NamePrefix("users.") and Name("edit") make "users.edit".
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

func (a *App) refuseWhileBuilding(declared string, source Source) error {
	message := "cannot add " + declared + " while Build is running; do that before calling Build, not inside middleware"
	for _, d := range a.diagnostics {
		if d.Message == message && d.Source == source {
			return &DiagnosticError{Diagnostic: d}
		}
	}
	return a.declarationError(DiagnosticInvalidState, message, source)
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

func escapePercent(s string) string {
	var b strings.Builder
	for i := range len(s) {
		b.WriteByte(s[i])
		if s[i] == '%' && (i+2 >= len(s) || !isHex(s[i+1]) || !isHex(s[i+2])) {
			b.WriteString("25")
		}
	}
	return b.String()
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func validatePattern(pattern string) bool {
	if !strings.HasPrefix(pattern, "/") || strings.ContainsAny(pattern, "?#") || escapePercent(pattern) != pattern {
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
		return frozen("app middleware" + at(callerSource(2)))
	}
	if a.building {
		return a.refuseWhileBuilding("app middleware", callerSource(2))
	}
	for _, m := range middleware {
		if m == nil {
			return a.declarationError(DiagnosticNilMiddleware, "app middleware must not be nil"+middlewareAdvice, callerSource(2))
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
		return frozen(fmt.Sprintf("route %s", shown(method+" "+pathPrefix+pattern)))
	}
	effective := pathPrefix + pattern
	key := method + " " + effective
	if a.building {
		return a.refuseWhileBuilding(fmt.Sprintf("route %s", shown(key)), source)
	}
	if h == nil {
		return a.declarationError(DiagnosticNilHandler, fmt.Sprintf("handler for route %s must not be nil; pass a func(*frank.Ctx) error", shown(key)), source)
	}
	if !validMethod(method) {
		return a.declarationError(DiagnosticInvalidMethod, fmt.Sprintf("method %s for pattern %s must be one HTTP method, such as \"GET\"", shown(method), shown(effective)), source)
	}
	_, spaced := firstSpace(pattern)
	if spaced || pathPrefix != "" && !strings.HasPrefix(pattern, "/") || !patternValid(effective) {
		message := patternMessage(pattern, pathPrefix)
		if pattern == "" && pathPrefix != "" {
			message += fmt.Sprintf("; for %s itself, declare it on the App, which doesn't add the group's middleware or name prefix", shown(pathPrefix))
		}
		return a.declarationError(DiagnosticInvalidPattern, message, source)
	}
	o := routeOptions{}
	for i, option := range options {
		if option == nil {
			return a.declarationError(DiagnosticInvalidState, fmt.Sprintf("option for route %s must not be nil; pass one such as frank.Name(\"home\"), or leave it out", shown(key)), source)
		}
		if err := option(&o); err != nil {
			return fmt.Errorf("apply route option %d: %w", i, a.declarationError(DiagnosticInvalidState, fmt.Sprintf("option for route %s is invalid; use only the options that Frank provides", shown(key)), source))
		}
	}
	for _, m := range append(slices.Clone(groupMiddleware), o.middleware...) {
		if m == nil {
			return a.declarationError(DiagnosticNilMiddleware, fmt.Sprintf("middleware for route %s must not be nil"+middlewareAdvice, shown(key)), source)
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
		return nil, frozen(fmt.Sprintf("group %s", shown(prefix)))
	}
	source := callerSource(2)
	if a.building {
		return nil, a.refuseWhileBuilding(fmt.Sprintf("group %s", shown(prefix)), source)
	}
	_, spaced := firstSpace(prefix)
	if spaced || prefix == "" || !strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") || strings.ContainsAny(prefix, "{}?#") || !patternValid(prefix+"/") {
		return nil, a.declarationError(DiagnosticInvalidGroupPrefix, prefixMessage(prefix), source)
	}
	o := groupOptions{}
	for i, option := range options {
		if option == nil {
			return nil, fmt.Errorf("apply group option %d: %w", i, a.declarationError(DiagnosticInvalidState, fmt.Sprintf("option for group %s must not be nil; pass one such as frank.NamePrefix(\"api.\"), or leave it out", shown(prefix)), source))
		}
		if err := option(&o); err != nil {
			return nil, fmt.Errorf("apply group option %d: %w", i, a.declarationError(DiagnosticInvalidState, fmt.Sprintf("option for group %s is invalid; use only the options that Frank provides", shown(prefix)), source))
		}
	}
	for _, m := range o.middleware {
		if m == nil {
			return nil, a.declarationError(DiagnosticNilMiddleware, fmt.Sprintf("middleware for group %s must not be nil"+middlewareAdvice, shown(prefix)), source)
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
		return frozen(fmt.Sprintf("middleware for group %s", shown(g.prefix)))
	}
	if g.app.building {
		return g.app.refuseWhileBuilding(fmt.Sprintf("middleware for group %s", shown(g.prefix)), callerSource(2))
	}
	for _, m := range middleware {
		if m == nil {
			return g.app.declarationError(DiagnosticNilMiddleware, fmt.Sprintf("middleware for group %s must not be nil"+middlewareAdvice, shown(g.prefix)), callerSource(2))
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
	if a.building {
		return &StateError{Code: string(StateGraphUnbuilt), Message: "Build is already running; call it once, not inside middleware, and check the error of that call"}
	}
	if a.buildRevision == a.revision && a.buildErr != nil {
		return cloneBuildError(a.buildErr)
	}
	a.building = true
	defer func() { a.building = false }()
	mux, conflicts := a.assemble()
	diagnostics := append(slices.Clone(a.diagnostics), conflicts...)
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

func (a *App) assemble() (mux *http.ServeMux, diagnostics []Diagnostic) {
	a.mu.Unlock()
	defer a.mu.Lock()
	seenRoute, seenName := map[string]Route{}, map[string]Route{}
	mux = http.NewServeMux()
	var registered []Route
	for _, d := range a.declarations {
		key := d.route.Method + " " + d.route.Pattern
		first, duplicateRoute := seenRoute[key]
		if duplicateRoute {
			diagnostics = append(diagnostics, Diagnostic{Code: string(DiagnosticDuplicateRoute), Message: fmt.Sprintf("change or remove route %s, because it is already declared%s", shown(key), at(first.Source)), Source: d.route.Source, Order: d.route.Order})
		} else {
			seenRoute[key] = d.route
		}
		if d.route.Name != "" {
			if first, ok := seenName[d.route.Name]; ok {
				diagnostics = append(diagnostics, Diagnostic{Code: string(DiagnosticDuplicateName), Message: fmt.Sprintf("change or remove route name %s, because it is already used%s", shown(d.route.Name), at(first.Source)), Source: d.route.Source, Order: d.route.Order})
			} else {
				seenName[d.route.Name] = d.route
			}
		}
		if duplicateRoute {
			continue
		}
		h := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.serveHandler(w, r, d.handler, d.route) }))
		chain := append(slices.Clone(a.middleware), d.middleware...)
		for i := len(chain) - 1; i >= 0; i-- {
			h = chain[i](h)
			if nilHandler(h) {
				diagnostics = append(diagnostics, Diagnostic{Code: string(DiagnosticNilMiddleware), Message: fmt.Sprintf("middleware %d of %d (App.Use first, then the group's, then the route's) for route %s returned a nil handler; make it return an http.Handler", i+1, len(chain), shown(key)), Source: d.route.Source, Order: d.route.Order})
				h = http.NotFoundHandler()
			}
		}
		if err := safeMuxHandle(mux, key, h); err != nil {
			diagnostics = append(diagnostics, Diagnostic{Code: string(DiagnosticRouteConflict), Message: conflictMessage(key, registered), Source: d.route.Source, Order: d.route.Order})
		} else {
			registered = append(registered, d.route)
		}
	}
	return mux, diagnostics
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
	return nil, &StateError{Code: string(StateGraphUnbuilt), Message: "the app is not built; call Build first and check its error, or in middleware call this inside the handler it returns"}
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

// ServeHTTP serves only frozen state. Before Build succeeds, it answers every
// request with status 500. The first time, it also logs app_not_built, with the
// reason: Build's error, or that the app is not built. Without [WithLogger],
// that line goes to standard error.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if a == nil {
		terminal.appNotBuilt(r.Context(), &terminal.saidNil, nilApp)
		http.Error(w, "Internal Server Error", 500)
		return
	}
	built := a.built.Load()
	if built == nil {
		a.sayUnbuilt(r.Context())
		http.Error(w, "Internal Server Error", 500)
		return
	}
	if outer, ok := w.(*trackingWriter); ok && !canFlush(outer) {
		w = mountedWriter{outer}
	}
	built.mux.ServeHTTP(w, r)
}

func (a *App) sayUnbuilt(ctx context.Context) {
	if a.saidUnbuilt.Load() || !a.mu.TryRLock() {
		return
	}
	silent, logger, hasLogger, err := a.frozen() || a.building, a.logger, a.hasLogger, a.buildErr
	a.mu.RUnlock()
	if logger == nil {
		terminal.appNotBuilt(ctx, &terminal.saidZero, zeroApp)
		return
	}
	if silent || !a.saidUnbuilt.CompareAndSwap(false, true) {
		return
	}
	reason := "the app is not built; call Build and check its error before serving"
	if err != nil {
		reason = err.Error()
	}
	if hasLogger {
		logger.ErrorContext(ctx, "app_not_built", "reason", reason)
		return
	}
	terminal.write(ctx, "app_not_built", []any{"reason", reason})
}

func (a *App) serveHandler(w http.ResponseWriter, r *http.Request, h Handler, route Route) {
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
	if a.hasLogger {
		attributes := []any{"committed", tw.committed, "class", string(class), "status", status, "code", map[bool]string{true: code, false: ""}[known], "method", r.Method, "route_pattern", route.Pattern}
		a.logger.ErrorContext(r.Context(), "handler_error", append(attributes, a.errorText(err)...)...)
	} else if a.errorHandler == nil && status >= 500 && !visitorLeft(r, err) {
		terminal.handlerError(r.Context(), route, status, a.errorText(err))
	}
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

func visitorLeft(r *http.Request, err error) bool {
	return r.Context().Err() != nil && errors.Is(err, context.Canceled)
}

const devVariable = "FRANK_DEV_READY_TOKEN"

func (a *App) errorText(err error) (attributes []any) {
	if !a.dev {
		return nil
	}
	defer func() { _ = recover() }()
	text := fmt.Sprint(err)
	attributes = []any{"error", text}
	if cause := hiddenCause(err, text); cause != "" {
		attributes = append(attributes, "cause", cause)
	}
	return attributes
}

func hiddenCause(err error, shown string) string {
	var causes []error
	switch err := err.(type) {
	case interface{ Unwrap() error }:
		causes = []error{err.Unwrap()}
	case interface{ Unwrap() []error }:
		causes = err.Unwrap()
	}
	for _, cause := range causes {
		if cause == nil {
			continue
		}
		if text := fmt.Sprint(cause); !strings.Contains(shown, text) {
			return text
		}
		if text := hiddenCause(cause, shown); text != "" {
			return text
		}
	}
	return ""
}

var terminal stderrLog

type stderrLog struct {
	hinted, saidNil, saidZero atomic.Bool
}

const errorHint = "the error isn't shown, because it can hold visitors' data; to log it, pass frank.WithErrorHandler(func(c *frank.Ctx, err error) { log.Print(err) }) to frank.New"

func (l *stderrLog) handlerError(ctx context.Context, route Route, status int, errorText []any) {
	attributes := []any{"method", route.Method, "route_pattern", route.Pattern, "status", status}
	if errorText == nil && l.hinted.CompareAndSwap(false, true) {
		errorText = []any{"hint", errorHint}
	}
	l.write(ctx, "handler_error", append(attributes, errorText...))
}

func (l *stderrLog) appNotBuilt(ctx context.Context, said *atomic.Bool, reason string) {
	if said.CompareAndSwap(false, true) {
		l.write(ctx, "app_not_built", []any{"reason", reason})
	}
}

func (l *stderrLog) write(ctx context.Context, event string, attributes []any) {
	slog.New(slog.NewTextHandler(os.Stderr, nil)).ErrorContext(ctx, event, attributes...)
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

const startedAdvice = "; for an error handler to answer, the handler must not write, flush or hijack before it returns the error"

var errResponseStarted = errors.New("response already started" + startedAdvice)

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
			return explainRefusal("flush", "FlushError", target, err)
		}
		return err
	}
	if f, ok := target.(http.Flusher); ok {
		f.Flush()
		return nil
	}
	w.committed = before
	return hiddenConnection(w.ResponseWriter, "flush", "http.Flusher")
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
		if w.overHTTP2() {
			return nil, nil, errHijackHTTP2
		}
		return nil, nil, hiddenConnection(w.ResponseWriter, "hijack", "http.Hijacker")
	}
	c, b, err := h.Hijack()
	switch {
	case err == nil:
		w.committed = true
	case bareRefusal(err) && w.overHTTP2():
		err = errHijackHTTP2
	default:
		err = explainRefusal("hijack", "Hijack", h, err)
	}
	return c, b, err
}

var errHijackHTTP2 = fmt.Errorf("%w: can't hijack an HTTP/2 connection, with or without middleware; the client must use HTTP/1.1", http.ErrNotSupported)

func (w *trackingWriter) overHTTP2() bool {
	if w.request.ProtoMajor == 2 {
		return true
	}
	last, _ := lastWriter(w.ResponseWriter)
	switch fmt.Sprintf("%T", last) {
	case "*http.http2responseWriter",
		"http.http2ResponseWriter",
		"*http2.responseWriter":
		return true
	}
	return false
}

func lastWriter(w http.ResponseWriter) (last http.ResponseWriter, returnedNil bool) {
	for {
		t, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return w, false
		}
		next := t.Unwrap()
		if next == nil {
			return w, true
		}
		w = next
	}
}

func hiddenConnection(w http.ResponseWriter, action, wanted string) error {
	last, returnedNil := lastWriter(w)
	if _, sealed := last.(*sealedWriter); sealed {
		return fmt.Errorf("%w: can't %s, because the response started before the error handler ran%s", http.ErrNotSupported, action, startedAdvice)
	}
	if returnedNil {
		return fmt.Errorf("%w: can't %s, because Unwrap on %T returned nil; make it return the writer it wraps, or leave middleware that uses that type off this route", http.ErrNotSupported, action, last)
	}
	if name := fmt.Sprintf("%T", last); name == "*httptest.ResponseRecorder" {
		return fmt.Errorf("%w: can't %s, because %s has no connection; in a test, use httptest.NewServer; otherwise, leave middleware that uses a recorder off this route", http.ErrNotSupported, action, name)
	}
	return fmt.Errorf("%w: can't %s, because %T isn't an %s and has no Unwrap() http.ResponseWriter; add Unwrap if the type is yours, or leave middleware that uses it off this route", http.ErrNotSupported, action, last, wanted)
}

func bareRefusal(err error) bool {
	return errors.Is(err, http.ErrNotSupported) && err.Error() == http.ErrNotSupported.Error()
}

func explainRefusal(action, method string, writer any, err error) error {
	if !bareRefusal(err) {
		return err
	}
	return fmt.Errorf("%w: can't %s, because %s on %T refused; check that method and the writer it wraps, or leave middleware that uses that type off this route", err, action, method, writer)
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

	middlewareAdvice = "; pass a func(http.Handler) http.Handler, or leave it out"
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
			return fmt.Sprintf("route %s conflicts with route %s%s; %s and neither is more specific; change one of the patterns so that no path matches both", shown(key), shown(other), at(route.Source), overlap)
		}
	}
	return fmt.Sprintf("route %s could not be registered; check that its middleware returns a handler", shown(key))
}

func prefixMessage(prefix string) string {
	text := "group prefix " + shown(prefix)
	clean := path.Clean("/" + prefix)
	space, spaced := firstSpace(prefix)
	switch {
	case spaced:
		return text + spaceProblem(prefix, space)
	case strings.ContainsAny(prefix, "{}"):
		return text + " must not have a wildcard; put it in the patterns of the group's routes"
	case strings.ContainsAny(prefix, "?#"):
		return text + " must be a path without a query or a fragment"
	case clean == "/":
		return text + " must be a path such as \"/api\"; for routes at the root, use App.Get with RouteMiddleware"
	case escapePercent(clean) != clean:
		return text + percentProblem(escapePercent(clean))
	default:
		return text + " must be a clean path that begins with a slash and doesn't end with one, such as " + shown(clean)
	}
}

func spaceProblem(text string, space rune) string {
	advice := ""
	if escapePercent(text) != text {
		advice = "; write a percent sign as %25"
	}
	if !strings.HasPrefix(text, "/") {
		return " must be only a path that begins with a slash, without a method or white space" + advice
	}
	return fmt.Sprintf(" has white space, %U; remove it, or write a space as %%20", space) + advice
}

func percentProblem(corrected string) string {
	return " has a percent sign without two hex digits after it; write a percent sign as %25, such as " + shown(corrected)
}

func patternMessage(pattern, prefix string) string {
	if i := strings.IndexAny(pattern, " \t"); i > 0 {
		embedded, rest := pattern[:i], strings.TrimLeft(pattern[i:], " \t")
		if validMethod(embedded) && strings.HasPrefix(rest, "/") {
			if _, spaced := firstSpace(rest); spaced || !patternValid(prefix+rest) {
				return fmt.Sprintf("pattern %s must not include a method, and %s", shown(pattern), patternMessage(rest, prefix))
			}
			return fmt.Sprintf("pattern %s must not include a method; pass only the path to a method such as Get, or use Handle(%s, %s, handler)", shown(pattern), shown(embedded), shown(rest))
		}
	}
	effective := prefix + pattern
	if space, found := firstSpace(effective); found {
		return "pattern " + shown(pattern) + spaceProblem(pattern, space)
	}
	clean := path.Clean(pattern)
	if strings.HasSuffix(pattern, "/") && clean != "/" {
		clean += "/"
	}
	switch {
	case !strings.HasPrefix(pattern, "/") && prefix != "":
		return fmt.Sprintf("pattern %s in group %s must begin with a slash", shown(pattern), shown(prefix))
	case !strings.HasPrefix(pattern, "/"):
		return fmt.Sprintf("pattern %s must begin with a slash", shown(pattern))
	case strings.ContainsAny(effective, "?#"):
		return fmt.Sprintf("pattern %s must be a path without a query or a fragment", shown(effective))
	case clean != pattern && patternValid(prefix+clean) && prefix != "":
		return fmt.Sprintf("pattern %s in group %s must be a clean path, such as %s", shown(pattern), shown(prefix), shown(clean))
	case clean != pattern && patternValid(clean):
		return fmt.Sprintf("pattern %s must be a clean path, such as %s", shown(pattern), shown(clean))
	case escapePercent(clean) != clean && patternValid(prefix+escapePercent(clean)):
		return "pattern " + shown(pattern) + percentProblem(escapePercent(clean))
	default:
		return fmt.Sprintf("pattern %s has a malformed wildcard; use a whole segment such as {id}, or {path...} or {$} at the end, and name each one with a different Go identifier", shown(effective))
	}
}

const (
	maxSuggestions = 3

	minContainedLength = 3
	maxAddedLength     = 2
	maxListedKeys      = 5
	maxListedNames     = 10
)

var plainName = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,100}$`)

func unknownNameMessage(name string, routes []Route) string {
	if name == "" {
		return "a route name is required" + declaredNames(routes)
	}
	if !plainName.MatchString(name) {
		return "no route has that name" + declaredNames(routes)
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
		return fmt.Sprintf("%s; %d route names end in %q, such as %s; use the full name, including any group prefix", unknown, len(prefixed), "."+name, shown(slices.Min(prefixed)))
	}
	if len(similar) == 0 {
		similar = partial
	}
	if len(similar) == 0 || len(similar) > maxSuggestions {
		return unknown + declaredNames(routes)
	}
	slices.Sort(similar)
	return fmt.Sprintf("%s; did you mean %s?", unknown, quoted(similar, " or "))
}

func declaredNames(routes []Route) string {
	var names []string
	for _, route := range routes {
		if route.Name != "" {
			names = append(names, route.Name)
		}
	}
	switch {
	case len(names) == 0:
		return "; no route has a name, so declare one with frank.Name"
	case len(names) > maxListedNames:
		return "; App.Routes lists the declared names, including any group prefix"
	}
	slices.Sort(names)
	return "; the declared names are " + quoted(names, ", ")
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
	var missing, broken, unexpected []string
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
			broken = append(broken, shown(key)+" must not be empty")
		case !utf8.ValidString(value):
			broken = append(broken, shown(key)+" must be valid UTF-8")
		case leadsElsewhere(value, catchAll, i == 1):
			broken = append(broken, shown(key)+" must not "+elsewhereRule(catchAll, i == 1))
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
	if len(missing) > 0 {
		slices.Sort(missing)
		problems = append(problems, "missing "+quoted(missing, ", "))
	}
	if unexpectedCount > 0 {
		problems = append(problems, unexpectedKeys(unexpected, unexpectedCount))
	}
	problems = append(problems, broken...)
	return fmt.Sprintf("values for route %s must match the wildcards in %s: %s", shown(route.Name), shown(route.Pattern), strings.Join(problems, "; "))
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

func elsewhereRule(catchAll, leading bool) string {
	switch {
	case !catchAll:
		return `be ".", ".." or "/", which link to another page`
	case leading:
		return `start with "/" or have a "." or ".." segment, which link to another page`
	default:
		return `have a "." or ".." segment, which links to another page`
	}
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

const maxShownLength = 200

func shown(text string) string {
	if length := utf8.RuneCountInString(text); length > maxShownLength {
		return fmt.Sprintf("%.*q... (%d characters)", maxShownLength, text, length)
	}
	return strconv.Quote(text)
}

func quoted(values []string, separator string) string {
	quotes := make([]string, len(values))
	for i, value := range values {
		quotes[i] = shown(value)
	}
	return strings.Join(quotes, separator)
}
