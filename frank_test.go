package frank_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"html/template"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"frankgo.dev/frank"
	"frankgo.dev/frank/inspection"
	"frankgo.dev/frank/view"
	"frankgo.dev/frank/vite"
)

func ok(c *frank.Ctx) error { _, err := c.Response.Write([]byte("ok")); return err }

func TestLifecycleDiagnosticsAndCopies(t *testing.T) {
	app, _ := frank.New()
	if _, err := app.Routes(); code(err) != "graph_unbuilt" {
		t.Fatalf("unbuilt: %v", err)
	}
	if err := app.Get("bad", ok); code(err) != "invalid_pattern" {
		t.Fatalf("pattern: %v", err)
	}
	if err := app.Get("/ok", ok, frank.Name("ok")); err != nil {
		t.Fatal(err)
	}
	var build *frank.BuildError
	if !errors.As(app.Build(), &build) || len(build.Diagnostics) != 1 {
		t.Fatalf("build diagnostics: %#v", build)
	}
	if err := app.Get("/more", ok); err != nil {
		t.Fatal(err)
	}
	var second *frank.BuildError
	if !errors.As(app.Build(), &second) || len(second.Diagnostics) != 1 {
		t.Fatal("poison was repaired")
	}
	clean, _ := frank.New()
	_ = clean.Get("/x/{id}", ok, frank.Name("x"))
	if err := clean.Build(); err != nil {
		t.Fatal(err)
	}
	routes, _ := clean.Routes()
	routes[0].Name = "mutated"
	again, _ := clean.Routes()
	if again[0].Name != "x" {
		t.Fatal("route copy mutated graph")
	}
	if err := clean.Get("/later", ok); code(err) != "graph_frozen" {
		t.Fatalf("frozen: %v", err)
	}
	if p, err := clean.Path("x", map[string]string{"id": "a b"}); err != nil || p != "/x/a%20b" {
		t.Fatalf("path %q %v", p, err)
	}
}

func TestBuildConflictsAndZeroValues(t *testing.T) {
	var zero frank.App
	if err := zero.Build(); code(err) != "invalid_state" {
		t.Fatalf("zero app: %v", err)
	}
	var group frank.Group
	if err := group.Get("/x", ok); code(err) != "invalid_state" {
		t.Fatalf("zero group: %v", err)
	}
	app, _ := frank.New()
	_ = app.Get("/{x}", ok)
	_ = app.Get("/{y}", ok)
	var build *frank.BuildError
	if !errors.As(app.Build(), &build) {
		t.Fatal("wanted conflict")
	}
	found := false
	for _, d := range build.Diagnostics {
		found = found || d.Code == "route_conflict"
	}
	if !found {
		t.Fatalf("missing route conflict: %#v", build.Diagnostics)
	}
}

func TestGroupedValidationAndIndependentBuildDiagnostics(t *testing.T) {
	app, _ := frank.New()
	for _, prefix := range []string{"/api?x", "/api#x", "host/api"} {
		if _, err := app.Group(prefix); code(err) != "invalid_group_prefix" {
			t.Fatalf("prefix %q: %v", prefix, err)
		}
	}
	group, _ := app.Group("/api")
	if err := group.Get("items", ok); code(err) != "invalid_pattern" {
		t.Fatalf("relative grouped pattern accepted: %v", err)
	}

	graph, _ := frank.New()
	_ = graph.Get("/same", ok, frank.Name("same"))
	_ = graph.Get("/same", ok, frank.Name("same"))
	_ = graph.Get("/{x}", ok, frank.Name("wild"))
	_ = graph.Get("/{y}", ok, frank.Name("wild"))
	var build *frank.BuildError
	if !errors.As(graph.Build(), &build) {
		t.Fatal("expected diagnostics")
	}
	counts := map[string]int{}
	for _, diagnostic := range build.Diagnostics {
		counts[string(diagnostic.Code)]++
	}
	if counts["duplicate_route"] != 1 || counts["duplicate_name"] != 2 || counts["route_conflict"] != 1 {
		t.Fatalf("independent diagnostics missing: %#v", build.Diagnostics)
	}
}

func TestServingFailuresMiddlewareAndConcurrentReads(t *testing.T) {
	var logs bytes.Buffer
	app, _ := frank.New(frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	order := []string{}
	middleware := func(label string) frank.Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { order = append(order, label); next.ServeHTTP(w, r) })
		}
	}
	_ = app.Use(middleware("app"))
	group, _ := app.Group("/api", frank.GroupMiddleware(middleware("group")))
	_ = group.Get("/known", func(*frank.Ctx) error { return &frank.Failure{Status: 418, Code: "teapot", Public: "Short and stout"} }, frank.RouteMiddleware(middleware("route")))
	_ = group.Get("/committed", func(c *frank.Ctx) error { _, _ = c.Response.Write([]byte("partial")); return errors.New("secret") })
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	app.ServeHTTP(rr, httptest.NewRequest("GET", "/api/known", nil))
	if rr.Code != 418 || rr.Header().Get("Content-Type") != "application/problem+json" || rr.Body.String() != "{\"code\":\"teapot\",\"message\":\"Short and stout\"}\n" {
		t.Fatalf("known: %d %q", rr.Code, rr.Body.String())
	}
	if strings.Join(order, ",") != "app,group,route" {
		t.Fatalf("order %v", order)
	}
	rr = httptest.NewRecorder()
	app.ServeHTTP(rr, httptest.NewRequest("GET", "/api/committed", nil))
	if rr.Body.String() != "partial" {
		t.Fatalf("post commit changed: %q", rr.Body.String())
	}
	if strings.Count(logs.String(), "handler_error") != 2 {
		t.Fatalf("logs: %s", logs.String())
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = app.Build()
			_, _ = app.Routes()
			_, _ = app.Path("missing", nil)
			app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/none", nil))
		}()
	}
	wg.Wait()
}

func TestUnbuiltOpaque(t *testing.T) {
	app, _ := frank.New()
	rr := httptest.NewRecorder()
	app.ServeHTTP(rr, httptest.NewRequest("GET", "/", nil))
	if rr.Code != 500 || strings.Contains(rr.Body.String(), "graph") {
		t.Fatalf("response %d %q", rr.Code, rr.Body.String())
	}
}

func TestKnownFailureJSONUnknownNonLeakAndReverseRoutes(t *testing.T) {
	var logs bytes.Buffer
	app, _ := frank.New(frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	_ = app.Get("/known", func(*frank.Ctx) error {
		return &frank.Failure{Status: 400, Code: "bad\ncode", Public: "quote \" and \u0001"}
	})
	_ = app.Get("/unknown", func(*frank.Ctx) error { return errors.New("do-not-leak") })
	_ = app.Get("/static", ok, frank.Name("static"))
	_ = app.Get("/one/{id}", ok, frank.Name("one"))
	_ = app.Get("/all/{rest...}", ok, frank.Name("all"))
	_ = app.Get("/slash/{$}", ok, frank.Name("slash"))
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	app.ServeHTTP(rr, httptest.NewRequest("GET", "/known", nil))
	if rr.Body.String() != "{\"code\":\"bad\\ncode\",\"message\":\"quote \\\" and \\u0001\"}\n" {
		t.Fatalf("invalid JSON: %q", rr.Body.String())
	}
	rr = httptest.NewRecorder()
	app.ServeHTTP(rr, httptest.NewRequest("GET", "/unknown", nil))
	if strings.Contains(rr.Body.String(), "do-not-leak") || rr.Body.String() != "{\"code\":\"internal_error\",\"message\":\"Internal Server Error\"}\n" {
		t.Fatalf("unknown leak: %q", rr.Body.String())
	}
	if strings.Count(logs.String(), "handler_error") != 2 {
		t.Fatalf("logs: %s", logs.String())
	}
	cases := []struct {
		name   string
		values map[string]string
		want   string
		ok     bool
	}{
		{"static", nil, "/static", true}, {"one", map[string]string{"id": "a/b"}, "/one/a%2Fb", true},
		{"all", map[string]string{"rest": ""}, "/all/", true}, {"all", map[string]string{"rest": "a b/c"}, "/all/a%20b/c", true},
		{"slash", nil, "/slash/", true}, {"one", nil, "", false}, {"static", map[string]string{"x": "y"}, "", false},
		{"one", map[string]string{"id": string([]byte{0xff})}, "", false},
	}
	for _, tc := range cases {
		got, err := app.Path(tc.name, tc.values)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("%s: %q %v", tc.name, got, err)
		}
	}
}

type commitmentWriter struct {
	header  http.Header
	body    bytes.Buffer
	status  int
	flushes int
	hijack  bool
}

func (w *commitmentWriter) Header() http.Header         { return w.header }
func (w *commitmentWriter) WriteHeader(status int)      { w.status = status }
func (w *commitmentWriter) Write(p []byte) (int, error) { return w.body.Write(p) }
func (w *commitmentWriter) FlushError() error           { w.flushes++; return nil }
func (w *commitmentWriter) Flush()                      { w.flushes++ }
func (w *commitmentWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	a, b := net.Pipe()
	if err := b.Close(); err != nil {
		return nil, nil, errors.Join(err, a.Close())
	}
	w.hijack = true
	return a, bufio.NewReadWriter(bufio.NewReader(a), bufio.NewWriter(a)), nil
}

func TestFlushAndHijackCommitment(t *testing.T) {
	for _, mode := range []string{"flush", "flush_error", "hijack"} {
		var logs bytes.Buffer
		app, _ := frank.New(frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
		_ = app.Get("/", func(c *frank.Ctx) error {
			if mode == "flush" {
				c.Response.(http.Flusher).Flush()
			} else if mode == "flush_error" {
				if err := http.NewResponseController(c.Response).Flush(); err != nil {
					return err
				}
			} else {
				conn, _, err := http.NewResponseController(c.Response).Hijack()
				if err != nil {
					return err
				}
				if err := conn.Close(); err != nil {
					return err
				}
			}
			return errors.New("after commitment")
		})
		if err := app.Build(); err != nil {
			t.Fatal(err)
		}
		w := &commitmentWriter{header: make(http.Header)}
		app.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.body.Len() != 0 || w.status != 0 || strings.Count(logs.String(), "handler_error") != 1 || ((mode == "flush" || mode == "flush_error") && w.flushes != 1) || (mode == "hijack" && !w.hijack) {
			t.Fatalf("%s not committed: %#v logs=%s", mode, w, logs.String())
		}
	}
}

func code(err error) string {
	var state *frank.StateError
	if errors.As(err, &state) {
		return string(state.Code)
	}
	var diagnostic *frank.DiagnosticError
	if errors.As(err, &diagnostic) {
		return string(diagnostic.Diagnostic.Code)
	}
	return ""
}

func TestRouterMethodsAndMiddlewareCoverage(t *testing.T) {
	app, _ := frank.New()
	var seen []string
	record := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, r.Method+" "+r.URL.Path)
			next.ServeHTTP(w, r)
		})
	}
	if err := app.Use(record); err != nil {
		t.Fatal(err)
	}
	if err := app.Get("/get", ok, frank.Name("get")); err != nil {
		t.Fatal(err)
	}
	for method, declare := range map[string]func(string, frank.Handler, ...frank.RouteOption) error{
		http.MethodPost: app.Post, http.MethodPut: app.Put, http.MethodPatch: app.Patch, http.MethodDelete: app.Delete,
	} {
		if err := declare("/verb/"+strings.ToLower(method), ok); err != nil {
			t.Fatalf("declare %s: %v", method, err)
		}
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		method, path string
		status       int
		allow        string
	}{
		{http.MethodGet, "/get", http.StatusOK, ""},
		{http.MethodHead, "/get", http.StatusOK, ""},
		{http.MethodPost, "/get", http.StatusMethodNotAllowed, "GET, HEAD"},
		{http.MethodGet, "/missing", http.StatusNotFound, ""},
		{http.MethodPost, "/verb/post", http.StatusOK, ""},
		{http.MethodPut, "/verb/put", http.StatusOK, ""},
		{http.MethodPatch, "/verb/patch", http.StatusOK, ""},
		{http.MethodDelete, "/verb/delete", http.StatusOK, ""},
	}
	for _, test := range tests {
		recorder := httptest.NewRecorder()
		app.ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, nil))
		if recorder.Code != test.status || recorder.Header().Get("Allow") != test.allow {
			t.Errorf("%s %s = %d Allow %q, want %d Allow %q", test.method, test.path, recorder.Code, recorder.Header().Get("Allow"), test.status, test.allow)
		}
	}

	for _, request := range seen {
		if request == "POST /get" || request == "GET /missing" {
			t.Fatalf("app middleware ran on an unmatched request: %v", seen)
		}
	}
	if len(seen) != 6 {
		t.Fatalf("app middleware saw %d matched requests, want 6: %v", len(seen), seen)
	}
}

func TestGroupMiddlewareIsCapturedAtDeclaration(t *testing.T) {
	app, _ := frank.New()
	group, err := app.Group("/g")
	if err != nil {
		t.Fatal(err)
	}
	tag := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Group", "1")
			next.ServeHTTP(w, r)
		})
	}
	if err := group.Get("/before", ok); err != nil {
		t.Fatal(err)
	}
	if err := group.Use(tag); err != nil {
		t.Fatal(err)
	}
	if err := group.Post("/after", ok); err != nil {
		t.Fatal(err)
	}
	for method, declare := range map[string]func(string, frank.Handler, ...frank.RouteOption) error{
		http.MethodPut: group.Put, http.MethodPatch: group.Patch, http.MethodDelete: group.Delete,
	} {
		if err := declare("/verb", ok); err != nil {
			t.Fatalf("group %s: %v", method, err)
		}
	}
	if err := group.Use(nil); code(err) != string(frank.DiagnosticNilMiddleware) {
		t.Fatalf("nil group middleware: %v", err)
	}
	if err := app.Build(); err == nil {
		t.Fatal("build accepted a graph with a nil-middleware diagnostic")
	}

	app, _ = frank.New()
	group, _ = app.Group("/g")
	_ = group.Get("/before", ok)
	_ = group.Use(tag)
	_ = group.Post("/after", ok)
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	if err := group.Use(tag); code(err) != string(frank.StateGraphFrozen) {
		t.Fatalf("Use after Build: %v", err)
	}
	for path, want := range map[string]string{"/g/before": "", "/g/after": "1"} {
		method := http.MethodGet
		if path == "/g/after" {
			method = http.MethodPost
		}
		recorder := httptest.NewRecorder()
		app.ServeHTTP(recorder, httptest.NewRequest(method, path, nil))
		if recorder.Code != http.StatusOK || recorder.Header().Get("X-Group") != want {
			t.Errorf("%s %s = %d X-Group %q, want 200 %q", method, path, recorder.Code, recorder.Header().Get("X-Group"), want)
		}
	}
	routes, err := app.Routes()
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range routes {
		if filepath.Base(route.Source.File) != "frank_test.go" || route.Source.Line <= 0 {
			t.Errorf("route %s %s attributed to %s:%d, want the declaring test line", route.Method, route.Pattern, route.Source.File, route.Source.Line)
		}
	}
	var zero frank.Group
	if err := zero.Use(tag); code(err) != string(frank.StateInvalid) {
		t.Fatalf("zero-value group Use: %v", err)
	}
	if err := zero.Get("/x", ok); code(err) != string(frank.StateInvalid) {
		t.Fatalf("zero-value group Get: %v", err)
	}
}

var errPrivate = errors.New("private-cause")

func failingApp(t *testing.T, options ...frank.Option) *frank.App {
	t.Helper()
	app, err := frank.New(options...)
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/group")
	if err != nil {
		t.Fatal(err)
	}
	unknown := func(*frank.Ctx) error { return fmt.Errorf("load: %w", errPrivate) }
	known := func(*frank.Ctx) error {
		return fmt.Errorf("find: %w", &frank.Failure{Status: 404, Code: "no_song", Public: "No such song", Cause: errPrivate})
	}
	if err := errors.Join(
		app.Get("/unknown", unknown),
		app.Get("/known", known),
		group.Get("/unknown/{id}", unknown),
		group.Get("/known/{id}", known),
		app.Get("/invalid", func(*frank.Ctx) error { return &frank.Failure{Status: 200, Code: "x", Public: "x", Cause: errPrivate} }),
		app.Get("/headers", func(c *frank.Ctx) error {
			c.Response.Header().Set("X-Handler", "1")
			c.Response.Header().Set("Content-Type", "text/plain")
			return errPrivate
		}),
		app.Get("/status", func(c *frank.Ctx) error {
			c.Response.WriteHeader(http.StatusAccepted)
			return errPrivate
		}),
		app.Get("/written", func(c *frank.Ctx) error {
			if _, err := io.WriteString(c.Response, "partial"); err != nil {
				return err
			}
			return errPrivate
		}),
		app.Get("/flushed", func(c *frank.Ctx) error {
			if err := http.NewResponseController(c.Response).Flush(); err != nil {
				return err
			}
			return errPrivate
		}),
		app.Get("/trailer", func(c *frank.Ctx) error {
			c.Response.Header().Set("Trailer", "X-Sum")
			if _, err := io.WriteString(c.Response, "partial"); err != nil {
				return err
			}
			if err := http.NewResponseController(c.Response).Flush(); err != nil {
				return err
			}
			c.Response.Header().Set("X-Sum", "handler")
			return errPrivate
		}),
		app.Build(),
	); err != nil {
		t.Fatal(err)
	}
	return app
}

var dateHeader = regexp.MustCompile(`Date: [^\r]+`)

func rawResponse(t *testing.T, app http.Handler, method, path string) string {
	t.Helper()
	server := httptest.NewServer(app)
	defer server.Close()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: example.test\r\nConnection: close\r\n\r\n", method, path); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	return dateHeader.ReplaceAllString(string(raw), "Date: X")
}

const (
	unknownBody = "{\"code\":\"internal_error\",\"message\":\"Internal Server Error\"}\n"
	knownBody   = "{\"code\":\"no_song\",\"message\":\"No such song\"}\n"
	unknownHead = "HTTP/1.1 500 Internal Server Error\r\nContent-Type: application/problem+json\r\nDate: X\r\nContent-Length: 60\r\nConnection: close\r\n\r\n"
	knownHead   = "HTTP/1.1 404 Not Found\r\nContent-Type: application/problem+json\r\nDate: X\r\nContent-Length: 44\r\nConnection: close\r\n\r\n"
)

var defaultResponses = []struct {
	path, head, body string
	started          bool
}{
	{"/unknown", unknownHead, unknownBody, false},
	{"/known", knownHead, knownBody, false},
	{"/group/unknown/7", unknownHead, unknownBody, false},
	{"/group/known/7", knownHead, knownBody, false},
	{"/invalid", unknownHead, unknownBody, false},
	{"/headers", strings.Replace(unknownHead, "Date: X", "X-Handler: 1\r\nDate: X", 1), unknownBody, false},
	{"/status", "HTTP/1.1 202 Accepted\r\nDate: X\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", "", true},
	{"/written", "HTTP/1.1 200 OK\r\nDate: X\r\nContent-Length: 7\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\n\r\n", "partial", true},
	{"/flushed", "HTTP/1.1 200 OK\r\nDate: X\r\nConnection: close\r\nTransfer-Encoding: chunked\r\n\r\n", "0\r\n\r\n", true},
	{"/trailer", "HTTP/1.1 200 OK\r\nTrailer: X-Sum\r\nDate: X\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\nTransfer-Encoding: chunked\r\n\r\n", "7\r\npartial\r\n0\r\nX-Sum: handler\r\n\r\n", true},
}

func TestDefaultHandlerErrorResponses(t *testing.T) {
	for _, tc := range defaultResponses {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(method+tc.path, func(t *testing.T) {
				want := tc.head + tc.body
				if method == http.MethodHead {
					want = headResponse(want)
				}
				if got := rawResponse(t, failingApp(t), method, tc.path); got != want {
					t.Errorf("no error handler:\n got %q\nwant %q", got, want)
				}
				calls := 0
				quiet := frank.WithErrorHandler(func(*frank.Ctx, error) { calls++ })
				if got := rawResponse(t, failingApp(t, quiet), method, tc.path); got != want {
					t.Errorf("quiet error handler:\n got %q\nwant %q", got, want)
				}
				if calls != 1 {
					t.Errorf("error handler ran %d times, want 1", calls)
				}
			})
		}
	}
}

func headResponse(raw string) string {
	head, _, _ := strings.Cut(raw, "\r\n\r\n")
	head = strings.Replace(head, "\r\nContent-Length: 0", "", 1)
	return strings.Replace(head, "\r\nTransfer-Encoding: chunked", "", 1) + "\r\n\r\n"
}

func TestErrorHandlerCannotChangeStartedResponse(t *testing.T) {
	for _, tc := range defaultResponses {
		if !tc.started {
			continue
		}
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(method+tc.path, func(t *testing.T) {
				calls := 0
				tamper := frank.WithErrorHandler(func(c *frank.Ctx, err error) {
					calls++
					if !errors.Is(err, errPrivate) {
						t.Errorf("error = %v, want the handler's error", err)
					}
					w := c.Response
					w.Header().Set("X-Sum", "hook")
					w.Header().Set("X-Hook", "1")
					w.Header().Set(http.TrailerPrefix+"X-Late", "1")
					if w.Header().Get("X-Hook") != "1" {
						t.Error("Header returned a different map on the second call")
					}
					w.WriteHeader(http.StatusTeapot)
					for range 2 {
						if n, err := io.WriteString(w, "hook"); n != 0 || err == nil {
							t.Errorf("Write = %d, %v; want 0 and an error", n, err)
						}
					}
					if _, ok := w.(interface{ Unwrap() http.ResponseWriter }); ok {
						t.Error("the writer unwraps")
					}
					if _, ok := w.(http.Flusher); ok {
						t.Error("the writer flushes")
					}
					control := http.NewResponseController(w)
					if err := control.Flush(); !errors.Is(err, http.ErrNotSupported) {
						t.Errorf("Flush = %v, want ErrNotSupported", err)
					}
					if err := control.EnableFullDuplex(); !errors.Is(err, http.ErrNotSupported) {
						t.Errorf("EnableFullDuplex = %v, want ErrNotSupported", err)
					}
					if conn, _, err := control.Hijack(); !errors.Is(err, http.ErrNotSupported) {
						t.Errorf("Hijack = %v, want ErrNotSupported", err)
						if err == nil {
							if err := conn.Close(); err != nil {
								t.Error(err)
							}
						}
					}
				})
				got := rawResponse(t, failingApp(t, tamper), method, tc.path)
				if want := rawResponse(t, failingApp(t), method, tc.path); got != want {
					t.Errorf("response changed:\n got %q\nwant %q", got, want)
				}
				if calls != 1 {
					t.Errorf("error handler ran %d times, want 1", calls)
				}
			})
		}
	}
}

func TestErrorHandlerSeesStartedHeaders(t *testing.T) {
	var got string
	app := failingApp(t, frank.WithErrorHandler(func(c *frank.Ctx, _ error) { got = c.Response.Header().Get("X-Sum") }))
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/trailer", nil))
	if got != "handler" {
		t.Fatalf("X-Sum = %q, want the value the handler set", got)
	}
}

func TestErrorHandlerResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		handle func(*frank.Ctx) error
		want   string
	}{
		{"write", func(c *frank.Ctx) error {
			sorryHandler(c, nil)
			return nil
		}, sorryResponse},
		{"status only", func(c *frank.Ctx) error {
			c.Response.WriteHeader(http.StatusNoContent)
			return nil
		}, "HTTP/1.1 204 No Content\r\nDate: X\r\nConnection: close\r\n\r\n"},
		{"flush", func(c *frank.Ctx) error {
			return http.NewResponseController(c.Response).Flush()
		}, "HTTP/1.1 200 OK\r\nDate: X\r\nConnection: close\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n"},
	} {
		for _, path := range []string{"/unknown", "/known", "/group/unknown/7", "/group/known/7"} {
			t.Run(tc.name+path, func(t *testing.T) {
				app := failingApp(t, frank.WithErrorHandler(func(c *frank.Ctx, _ error) {
					if err := tc.handle(c); err != nil {
						t.Error(err)
					}
				}))
				if got := rawResponse(t, app, http.MethodGet, path); got != tc.want {
					t.Errorf("GET:\n got %q\nwant %q", got, tc.want)
				}
				if got, want := rawResponse(t, app, http.MethodHead, path), headResponse(tc.want); got != want {
					t.Errorf("HEAD:\n got %q\nwant %q", got, want)
				}
			})
		}
	}
	t.Run("headers only", func(t *testing.T) {
		app := failingApp(t, frank.WithErrorHandler(func(c *frank.Ctx, _ error) {
			c.Response.Header().Set("Content-Type", "text/html")
			c.Response.Header().Set("Retry-After", "9")
		}))
		want := strings.Replace(unknownHead, "Date: X", "Retry-After: 9\r\nDate: X", 1) + unknownBody
		if got := rawResponse(t, app, http.MethodGet, "/unknown"); got != want {
			t.Errorf("got %q\nwant %q", got, want)
		}
	})
}

const sorryPage = "<h1>Sorry</h1>"

const sorryResponse = "HTTP/1.1 503 Service Unavailable\r\nContent-Type: text/html\r\nDate: X\r\nContent-Length: 14\r\nConnection: close\r\n\r\n" + sorryPage

func sorryHandler(c *frank.Ctx, _ error) {
	c.Response.Header().Set("Content-Type", "text/html")
	c.Response.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(c.Response, sorryPage)
}

func oneRoute(t *testing.T, h frank.Handler, options ...frank.Option) *frank.App {
	t.Helper()
	app, err := frank.New(options...)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(app.Get("/{$}", h), app.Build()); err != nil {
		t.Fatal(err)
	}
	return app
}

func TestErrorHandlerDropsAbandonedBodyHeaders(t *testing.T) {
	abandon := func(c *frank.Ctx) error {
		c.Response.Header().Set("Content-Length", "5")
		c.Response.Header().Set("Content-Encoding", "gzip")
		c.Response.Header().Set("Retry-After", "9")
		return errPrivate
	}
	quiet := func(c *frank.Ctx, _ error) {
		if got := c.Response.Header()["Content-Length"]; got != nil {
			t.Errorf("the error handler saw Content-Length %q", got)
		}
		c.Response.Header().Set("Content-Length", "3")
		c.Response.Header().Set("Content-Encoding", "br")
	}
	outer := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", "outer")
			next.ServeHTTP(w, r)
		})
	}
	retry := func(response string) string {
		return strings.Replace(response, "Date: X", "Retry-After: 9\r\nDate: X", 1)
	}
	encoded := func(response string) string {
		return strings.Replace(response, "Content-Type", "Content-Encoding: outer\r\nContent-Type", 1)
	}
	for _, tc := range []struct {
		name string
		app  http.Handler
		want string
	}{
		{"writes", oneRoute(t, abandon, frank.WithErrorHandler(sorryHandler)), retry(sorryResponse)},
		{"quiet", oneRoute(t, abandon, frank.WithErrorHandler(quiet)), retry(unknownHead + unknownBody)},
		{"outer value, writes", outer(oneRoute(t, abandon, frank.WithErrorHandler(sorryHandler))), encoded(retry(sorryResponse))},
		{"outer value, quiet", outer(oneRoute(t, abandon, frank.WithErrorHandler(quiet))), encoded(retry(unknownHead + unknownBody))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := rawResponse(t, tc.app, http.MethodGet, "/"); got != tc.want {
				t.Errorf("GET:\n got %q\nwant %q", got, tc.want)
			}
			if got, want := rawResponse(t, tc.app, http.MethodHead, "/"), headResponse(tc.want); got != want {
				t.Errorf("HEAD:\n got %q\nwant %q", got, want)
			}
		})
	}
}

func hideFlush(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(struct{ http.ResponseWriter }{w}, r)
	})
}

func refuseFlush(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(refusingWriter{w}, r)
	})
}

type refusingWriter struct{ http.ResponseWriter }

func (refusingWriter) FlushError() error { return fmt.Errorf("wrapped: %w", http.ErrNotSupported) }

func refuseFlushBehindUnwrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unwrapOnly(next).ServeHTTP(refusingFlusher{w}, r)
	})
}

type refusingFlusher struct{ http.ResponseWriter }

func (refusingFlusher) Flush()            {}
func (refusingFlusher) FlushError() error { return http.ErrNotSupported }

func unwrapOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(unwrappingWriter{w}, r)
	})
}

type unwrappingWriter struct{ http.ResponseWriter }

func (w unwrappingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func hideFlushBehindUnwrap(next http.Handler) http.Handler { return hideFlush(unwrapOnly(next)) }

const (
	emptyOK    = "HTTP/1.1 200 OK\r\nDate: X\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
	earlyHints = "HTTP/1.1 103 Early Hints\r\n\r\n"
)

var abandonedStarts = []struct {
	name    string
	wrap    func(http.Handler) http.Handler
	handler frank.Handler
	prefix  string
}{
	{"FlushError", hideFlush, flushThenFail, ""},
	{"refused FlushError", refuseFlush, flushThenFail, ""},
	{"FlushError behind Unwrap", hideFlushBehindUnwrap, flushThenFail, ""},
	{"Flush", hideFlush, flusherThenFail, ""},
	{"Flush behind Unwrap", hideFlushBehindUnwrap, flusherThenFail, ""},
	{"refused Flush behind Unwrap", refuseFlushBehindUnwrap, flusherThenFail, ""},
	{"103", func(next http.Handler) http.Handler { return next }, func(c *frank.Ctx) error {
		c.Response.WriteHeader(http.StatusEarlyHints)
		return errPrivate
	}, earlyHints},
}

func flushThenFail(c *frank.Ctx) error { return http.NewResponseController(c.Response).Flush() }

func flusherThenFail(c *frank.Ctx) error {
	c.Response.(http.Flusher).Flush()
	return errPrivate
}

func TestAbandonedStartsWithErrorHandler(t *testing.T) {
	for _, tc := range abandonedStarts {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			app := oneRoute(t, tc.handler, frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))), frank.WithErrorHandler(sorryHandler))
			if got, want := rawResponse(t, tc.wrap(app), http.MethodGet, "/"), tc.prefix+sorryResponse; got != want {
				t.Errorf("writes:\n got %q\nwant %q", got, want)
			}
			if got := events(t, &logs); len(got) != 1 || got[0]["committed"] != false {
				t.Errorf("events = %v, want one uncommitted handler_error", got)
			}

			app = oneRoute(t, tc.handler, frank.WithErrorHandler(func(c *frank.Ctx, _ error) { _ = tc.handler(c) }))
			if got, want := rawResponse(t, tc.wrap(app), http.MethodGet, "/"), tc.prefix+tc.prefix+unknownHead+unknownBody; got != want {
				t.Errorf("quiet:\n got %q\nwant %q", got, want)
			}
		})
	}
}

func TestAbandonedStartsWithoutErrorHandler(t *testing.T) {
	for _, tc := range abandonedStarts {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := rawResponse(t, tc.wrap(oneRoute(t, tc.handler)), http.MethodGet, "/"), tc.prefix+unknownHead+unknownBody; got != want {
				t.Errorf("got %q\nwant %q", got, want)
			}
		})
	}
	t.Run("body headers", func(t *testing.T) {
		app := oneRoute(t, func(c *frank.Ctx) error {
			c.Response.Header().Set("Content-Encoding", "gzip")
			return errPrivate
		})
		want := unknownHead + unknownBody
		if got := rawResponse(t, app, http.MethodGet, "/"); got != want {
			t.Errorf("got %q\nwant %q", got, want)
		}
	})
}

func TestRealStartsStayStarted(t *testing.T) {
	for name, handler := range map[string]frank.Handler{
		"write then flush": func(c *frank.Ctx) error {
			if _, err := io.WriteString(c.Response, "partial"); err != nil {
				return err
			}
			c.Response.(http.Flusher).Flush()
			return flushThenFail(c)
		},
		"103 then status": func(c *frank.Ctx) error {
			c.Response.WriteHeader(http.StatusEarlyHints)
			c.Response.WriteHeader(http.StatusAccepted)
			return errPrivate
		},
		"101": func(c *frank.Ctx) error {
			c.Response.WriteHeader(http.StatusSwitchingProtocols)
			return errPrivate
		},
	} {
		t.Run(name, func(t *testing.T) {
			want := rawResponse(t, hideFlush(oneRoute(t, handler)), http.MethodGet, "/")
			var logs bytes.Buffer
			app := oneRoute(t, handler, frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))), frank.WithErrorHandler(sorryHandler))
			if got := rawResponse(t, hideFlush(app), http.MethodGet, "/"); got != want {
				t.Errorf("got %q\nwant %q", got, want)
			}
			if got := events(t, &logs); len(got) != 1 || got[0]["committed"] != true {
				t.Errorf("events = %v, want one committed handler_error", got)
			}
		})
	}
}

func TestUnsupportedFlushError(t *testing.T) {
	for name, wrap := range map[string]func(http.Handler) http.Handler{"direct": hideFlush, "behind Unwrap": hideFlushBehindUnwrap} {
		t.Run(name, func(t *testing.T) {
			var got error
			app := oneRoute(t, func(c *frank.Ctx) error {
				got = http.NewResponseController(c.Response).Flush()
				return nil
			})
			wrap(app).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
			if want := noInterface("flush", "struct { http.ResponseWriter }", "http.Flusher"); !errors.Is(got, http.ErrNotSupported) || got.Error() != want {
				t.Errorf("got  %v\nwant %s", got, want)
			}
		})
	}
}

var flushers = map[string]func(http.ResponseWriter) error{
	"controller": func(w http.ResponseWriter) error { return http.NewResponseController(w).Flush() },
	"Flusher": func(w http.ResponseWriter) error {
		w.(http.Flusher).Flush()
		return nil
	},
}

type flushErrorWriter struct{ http.ResponseWriter }

func (w flushErrorWriter) FlushError() error {
	return http.NewResponseController(w.ResponseWriter).Flush()
}

type flushWriter struct{ http.ResponseWriter }

func (w flushWriter) Flush() { w.ResponseWriter.(http.Flusher).Flush() }

func TestFlushThroughWrappers(t *testing.T) {
	for name, wrap := range map[string]func(http.ResponseWriter) http.ResponseWriter{
		"one Unwrap":        func(w http.ResponseWriter) http.ResponseWriter { return unwrappingWriter{w} },
		"two Unwraps":       func(w http.ResponseWriter) http.ResponseWriter { return unwrappingWriter{unwrappingWriter{w}} },
		"FlushError only":   func(w http.ResponseWriter) http.ResponseWriter { return flushErrorWriter{w} },
		"Unwrap then Flush": func(w http.ResponseWriter) http.ResponseWriter { return unwrappingWriter{flushWriter{w}} },
	} {
		for how, flush := range flushers {
			for _, major := range []int{1, 2} {
				t.Run(fmt.Sprintf("%s/%s/HTTP%d", name, how, major), func(t *testing.T) {
					t.Parallel()
					ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
					release := make(chan struct{})
					app := oneRoute(t, func(c *frank.Ctx) error {
						if _, err := io.WriteString(c.Response, "early "); err != nil {
							return err
						}
						if err := flush(c.Response); err != nil {
							t.Errorf("flush: %v", err)
						}
						select {
						case <-release:
						case <-ctx.Done():
							return ctx.Err()
						}
						_, err := io.WriteString(c.Response, "late")
						return err
					})
					server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						app.ServeHTTP(wrap(w), r)
					}))
					server.EnableHTTP2 = major == 2
					server.StartTLS()
					defer server.Close()
					defer cancel()

					request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
					if err != nil {
						t.Fatal(err)
					}
					response, err := server.Client().Do(request)
					if err != nil {
						t.Fatalf("no response while the handler was running: %v", err)
					}
					defer func() {
						if err := response.Body.Close(); err != nil {
							t.Error(err)
						}
					}()
					if response.ProtoMajor != major {
						t.Fatalf("protocol = %s, want HTTP/%d", response.Proto, major)
					}
					early := make([]byte, len("early "))
					if _, err := io.ReadFull(response.Body, early); err != nil || string(early) != "early " {
						t.Fatalf("read %q, %v while the handler was running", early, err)
					}
					close(release)
					if late, err := io.ReadAll(response.Body); err != nil || string(late) != "late" {
						t.Errorf("then read %q, %v", late, err)
					}
				})
			}
		}
	}
}

func TestFlushThroughUnwrapStartsResponse(t *testing.T) {
	for how, flush := range flushers {
		for hook, extra := range map[string][]frank.Option{"none": nil, "writes": {frank.WithErrorHandler(sorryHandler)}} {
			t.Run(how+"/"+hook, func(t *testing.T) {
				var logs bytes.Buffer
				app := oneRoute(t, func(c *frank.Ctx) error {
					if err := flush(c.Response); err != nil {
						t.Errorf("flush: %v", err)
					}
					return errPrivate
				}, append(extra, frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))...)
				const want = "HTTP/1.1 200 OK\r\nDate: X\r\nConnection: close\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n"
				if got := rawResponse(t, unwrapOnly(app), http.MethodGet, "/"); got != want {
					t.Errorf("got %q\nwant %q", got, want)
				}
				if got := events(t, &logs); len(got) != 1 || got[0]["committed"] != true {
					t.Errorf("events = %v, want one committed handler_error", got)
				}
			})
		}
	}
}

func TestErrorHandlerReceivesOriginalErrorAndRequest(t *testing.T) {
	failure := &frank.Failure{Status: 404, Code: "no_song", Public: "No such song", Cause: errPrivate}
	for name, returned := range map[string]error{"unknown": errPrivate, "known": failure, "joined": errors.Join(errPrivate, failure)} {
		t.Run(name, func(t *testing.T) {
			var got []error
			app, err := frank.New(frank.WithErrorHandler(func(c *frank.Ctx, err error) {
				got = append(got, err)
				if c.Param("id") != "7" {
					t.Errorf("id = %q, want 7", c.Param("id"))
				}
				c.Response.WriteHeader(http.StatusTeapot)
			}))
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(
				app.Get("/songs/{id}", func(c *frank.Ctx) error {

					c.Request, c.Response = nil, nil
					return returned
				}),
				app.Get("/fine", ok),
				app.Build(),
			); err != nil {
				t.Fatal(err)
			}
			recorder := httptest.NewRecorder()
			app.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/songs/7", nil))
			for _, path := range []string{"/fine", "/missing"} {
				app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
			}
			if len(got) != 1 || got[0] != returned || recorder.Code != http.StatusTeapot {
				t.Fatalf("status %d, errors %v; want one call with the original error", recorder.Code, got)
			}
		})
	}
}

var nilErrors = map[string]error{
	"frank.BuildError":         (*frank.BuildError)(nil),
	"frank.DiagnosticError":    (*frank.DiagnosticError)(nil),
	"frank.Failure":            (*frank.Failure)(nil),
	"frank.StateError":         (*frank.StateError)(nil),
	"inspection.ProtocolError": (*inspection.ProtocolError)(nil),
	"view.Error":               (*view.Error)(nil),
	"vite.Error":               (*vite.Error)(nil),
}

func TestNilErrorsAreUnknown(t *testing.T) {
	for typeName, failure := range nilErrors {
		for name, returned := range map[string]error{
			"plain": failure, "wrapped": fmt.Errorf("find: %w", failure), "joined": errors.Join(errPrivate, failure),
		} {
			for _, hook := range []string{"none", "quiet", "writes"} {
				t.Run(typeName+"/"+name+"/"+hook, func(t *testing.T) {
					var logs bytes.Buffer
					calls := 0
					options := []frank.Option{frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil)))}
					want := unknownHead + unknownBody
					if hook != "none" {
						options = append(options, frank.WithErrorHandler(func(c *frank.Ctx, err error) {
							calls++
							if !strings.Contains(err.Error(), "nil *"+typeName+" returned as an error") {
								t.Errorf("error text = %q", err.Error())
							}
							if got := errors.Is(err, errPrivate); got != (name == "joined") {
								t.Errorf("errors.Is = %v", got)
							}
							if hook == "writes" {
								sorryHandler(c, err)
							}
						}))
					}
					if hook == "writes" {
						want = sorryResponse
					}
					app := oneRoute(t, func(*frank.Ctx) error { return returned }, options...)
					if got := rawResponse(t, app, http.MethodGet, "/"); got != want {
						t.Errorf("got %q\nwant %q", got, want)
					}
					if got := events(t, &logs); len(got) != 1 || got[0]["class"] != "unknown" || got[0]["status"] != 500.0 {
						t.Errorf("events = %v, want one unknown handler_error", got)
					}
					if hook != "none" && calls != 1 {
						t.Errorf("error handler ran %d times, want 1", calls)
					}
				})
			}
		}
	}
}

func TestNilErrorsAreComplete(t *testing.T) {
	var found []string
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == "." {
				return nil
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") || name == "internal" || name == "testdata" || path == "archive" {
				return fs.SkipDir
			}
			_, err := os.Stat(filepath.Join(path, "go.mod"))
			if err == nil {
				return fs.SkipDir
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if file.Name.Name == "main" {
			return nil
		}
		for _, declaration := range file.Decls {
			if name := errorReceiver(declaration); ast.IsExported(name) {
				found = append(found, file.Name.Name+"."+name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(found)
	if want := slices.Sorted(maps.Keys(nilErrors)); !slices.Equal(found, want) {
		t.Errorf("exported error types in the source: %v\nin nilErrors: %v", found, want)
	}
}

func errorReceiver(declaration ast.Decl) string {
	method, ok := declaration.(*ast.FuncDecl)
	if !ok || method.Recv == nil || method.Name.Name != "Error" || method.Type.Params.NumFields() != 0 || method.Type.Results.NumFields() != 1 {
		return ""
	}
	if result, ok := method.Type.Results.List[0].Type.(*ast.Ident); !ok || result.Name != "string" {
		return ""
	}

	name := ""
	ast.Inspect(method.Recv.List[0].Type, func(node ast.Node) bool {
		if identifier, ok := node.(*ast.Ident); ok && name == "" {
			name = identifier.Name
		}
		return name == ""
	})
	return name
}

func events(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	var decoded []map[string]any
	for line := range strings.Lines(logs.String()) {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		delete(event, "time")
		decoded = append(decoded, event)
	}
	return decoded
}

func TestHandlerErrorEvent(t *testing.T) {
	for _, tc := range []struct {
		method, path, pattern, class, code string
		status                             float64
		committed                          bool
	}{
		{"GET", "/unknown", "/unknown", "unknown", "", 500, false},
		{"HEAD", "/known", "/known", "known", "no_song", 404, false},
		{"GET", "/group/unknown/private-id", "/group/unknown/{id}", "unknown", "", 500, false},
		{"HEAD", "/group/known/private-id", "/group/known/{id}", "known", "no_song", 404, false},
		{"GET", "/trailer", "/trailer", "unknown", "", 500, true},
	} {
		for _, hook := range []string{"none", "quiet", "writes"} {
			t.Run(tc.method+tc.path+"/"+hook, func(t *testing.T) {
				var logs bytes.Buffer
				options := []frank.Option{frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil)))}
				if hook != "none" {
					options = append(options, frank.WithErrorHandler(func(c *frank.Ctx, _ error) {
						if !strings.Contains(logs.String(), "handler_error") {
							t.Error("the error handler ran before handler_error was logged")
						}
						if hook == "writes" {
							c.Response.WriteHeader(http.StatusTeapot)
						}
					}))
				}
				app := failingApp(t, options...)
				app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, tc.path+"?token=private-query", nil))
				got := events(t, &logs)
				want := map[string]any{
					"level": "ERROR", "msg": "handler_error", "committed": tc.committed, "class": tc.class,
					"status": tc.status, "code": tc.code, "method": tc.method, "route_pattern": tc.pattern,
				}
				if len(got) != 1 || !maps.Equal(got[0], want) {
					t.Fatalf("events = %v, want only %v", got, want)
				}
			})
		}
	}
}

func TestHandlerErrorEventUsesDeclaredPattern(t *testing.T) {
	var logs bytes.Buffer
	app, _ := frank.New(frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	_ = app.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Pattern = "changed"
			next.ServeHTTP(w, r)
		})
	})
	_ = app.Get("/songs/{id}", func(*frank.Ctx) error { return errPrivate })
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/songs/7", nil))
	if got := events(t, &logs); len(got) != 1 || got[0]["route_pattern"] != "/songs/{id}" {
		t.Fatalf("events = %v, want the declared pattern", got)
	}
}

func TestPanickingErrorHandlerKeepsEvent(t *testing.T) {
	var logs bytes.Buffer
	app := failingApp(t,
		frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
		frank.WithErrorHandler(func(*frank.Ctx, error) { panic("hook") }))
	func() {
		defer func() {
			if recover() != "hook" {
				t.Error("the panic did not reach the caller")
			}
		}()
		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/unknown", nil))
	}()
	if got := events(t, &logs); len(got) != 1 || got[0]["msg"] != "handler_error" {
		t.Fatalf("events = %v, want one handler_error", got)
	}
}

func TestConcurrentErrorHandlerCalls(t *testing.T) {
	const requests = 50
	var logs bytes.Buffer
	app, _ := frank.New(
		frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
		frank.WithErrorHandler(func(c *frank.Ctx, err error) {
			_, _ = fmt.Fprintf(c.Response, "%s %v", c.Param("id"), err)
		}))
	_ = app.Get("/{id}", func(c *frank.Ctx) error { return errors.New("failed " + c.Param("id")) })
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recorder := httptest.NewRecorder()
			app.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/%d", i), nil))
			if want := fmt.Sprintf("%d failed %d", i, i); recorder.Body.String() != want {
				t.Errorf("body = %q, want %q", recorder.Body, want)
			}
		}()
	}
	wg.Wait()
	if got := strings.Count(logs.String(), `"msg":"handler_error"`); got != requests {
		t.Fatalf("%d handler_error events, want %d", got, requests)
	}
}

func TestErrorHandlerRunsForCanceledRequests(t *testing.T) {
	for _, path := range []string{"/unknown", "/known", "/written"} {
		t.Run(path, func(t *testing.T) {
			var logs bytes.Buffer
			calls := 0
			app := failingApp(t,
				frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
				frank.WithErrorHandler(func(c *frank.Ctx, err error) {
					calls++
					if !errors.Is(c.Request.Context().Err(), context.Canceled) || !errors.Is(err, errPrivate) {
						t.Errorf("context %v, error %v; want the canceled request and the original error", c.Request.Context().Err(), err)
					}
				}))
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
			if got := events(t, &logs); calls != 1 || len(got) != 1 {
				t.Fatalf("%d calls, events %v; want one of each", calls, got)
			}
		})
	}
}

func TestNilErrorHandlerRejected(t *testing.T) {
	app, err := frank.New(frank.WithErrorHandler(nil))
	var state *frank.StateError
	if app != nil || !errors.As(err, &state) || state.Code != string(frank.StateInvalid) || state.Message != "error handler must not be nil; pass a func(*frank.Ctx, error), or leave out WithErrorHandler" {
		t.Fatalf("New = %v, %v; want invalid_state", app, err)
	}
}

func TestBuildErrorListsDiagnostics(t *testing.T) {
	app, _ := frank.New()
	_, _, line, _ := runtime.Caller(0)
	_ = app.Get("/{x}", ok, frank.Name("song"))
	_ = app.Get("/{y}", ok, frank.Name("song"))
	_ = app.Get("/{x}", ok)
	_ = app.Post("/{x}", nil)
	at := func(offset int) string { return fmt.Sprintf("frank_test.go:%d", line+offset) }
	want := "frank build failed with 4 diagnostics:\n" +
		at(2) + `: duplicate_name: change or remove route name "song", because it is already used at ` + at(1) + "\n" +
		at(2) + `: route_conflict: route "GET /{y}" conflicts with route "GET /{x}" at ` + at(1) + "; both match some paths and neither is more specific; change one of the patterns so that no path matches both\n" +
		at(3) + `: duplicate_route: change or remove route "GET /{x}", because it is already declared at ` + at(1) + "\n" +
		at(4) + `: nil_handler: handler for route "POST /{x}" must not be nil; pass a func(*frank.Ctx) error`
	if err := app.Build(); err == nil || err.Error() != want {
		t.Fatalf("got:\n%v\nwant:\n%s", err, want)
	}
}

func TestBuildErrorLength(t *testing.T) {
	for _, tc := range []struct {
		total      int
		head, tail string
	}{
		{1, "frank build failed with 1 diagnostic:", ""},
		{10, "frank build failed with 10 diagnostics:", ""},
		{11, "frank build failed with 11 diagnostics:", "\nand 1 more in BuildError.Diagnostics"},
		{15, "frank build failed with 15 diagnostics:", "\nand 5 more in BuildError.Diagnostics"},
	} {
		t.Run(fmt.Sprint(tc.total), func(t *testing.T) {
			app, _ := frank.New()
			for i := range tc.total {
				_ = app.Get(fmt.Sprintf("bad\n%d", i), ok)
			}
			err := app.Build()
			var build *frank.BuildError
			if !errors.As(err, &build) || len(build.Diagnostics) != tc.total {
				t.Fatalf("Build = %v, want all %d diagnostics", err, tc.total)
			}
			want := tc.head
			for i := range min(tc.total, 10) {
				want += fmt.Sprintf("\nfrank_test.go:%d: invalid_pattern: pattern \"bad\\n%d\" must be only a path that begins with a slash, without a method or white space", build.Diagnostics[0].Source.Line, i)
			}
			if got := err.Error(); got != want+tc.tail {
				t.Fatalf("got:\n%s\nwant:\n%s", got, want+tc.tail)
			}
		})
	}
	if got := (&frank.BuildError{}).Error(); got != "frank build failed without diagnostics; only App.Build makes a complete BuildError" {
		t.Errorf("no diagnostics: %q", got)
	}
	unknown := &frank.BuildError{Diagnostics: []frank.Diagnostic{{Code: "code", Message: "message"}}}
	if got := unknown.Error(); got != "frank build failed with 1 diagnostic:\ncode: message" {
		t.Errorf("no source: %q", got)
	}
}

func TestDeclarationErrorsNameTheFault(t *testing.T) {
	app, _ := frank.New()
	group, err := app.Group("/api")
	if err != nil {
		t.Fatal(err)
	}
	groupError := func(prefix string, options ...frank.GroupOption) error {
		_, err := app.Group(prefix, options...)
		return err
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{app.Get("/x", nil), `nil_handler: handler for route "GET /x" must not be nil; pass a func(*frank.Ctx) error`},
		{group.Get("/x", nil), `nil_handler: handler for route "GET /api/x" must not be nil; pass a func(*frank.Ctx) error`},
		{app.Handle("BAD METHOD", "/x", ok), `invalid_method: method "BAD METHOD" for pattern "/x" must be one HTTP method, such as "GET"`},
		{app.Get("bad", ok), `invalid_pattern: pattern "bad" must begin with a slash`},
		{group.Get("/{", ok), `invalid_pattern: pattern "/api/{" has a malformed wildcard; use a whole segment such as {id}, or {path...} or {$} at the end, and name each one with a different Go identifier`},
		{group.Get("items", ok), `invalid_pattern: pattern "items" in group "/api" must begin with a slash`},
		{app.Get("/x", ok, frank.RouteMiddleware(nil)), `nil_middleware: middleware for route "GET /x" must not be nil; pass a func(http.Handler) http.Handler, or leave it out`},
		{app.Get("/x", ok, nil), `invalid_state: option for route "GET /x" must not be nil; pass one such as frank.Name("home"), or leave it out`},
		{app.Use(nil), `nil_middleware: app middleware must not be nil; pass a func(http.Handler) http.Handler, or leave it out`},
		{group.Use(nil), `nil_middleware: middleware for group "/api" must not be nil; pass a func(http.Handler) http.Handler, or leave it out`},
		{groupError("/api/"), `invalid_group_prefix: group prefix "/api/" must be a clean path that begins with a slash and doesn't end with one, such as "/api"`},
		{groupError("/new", frank.GroupMiddleware(nil)), `nil_middleware: middleware for group "/new" must not be nil; pass a func(http.Handler) http.Handler, or leave it out`},
		{groupError("/new", nil), `invalid_state: option for group "/new" must not be nil; pass one such as frank.NamePrefix("api."), or leave it out`},
	} {
		var declaration *frank.DiagnosticError
		if !errors.As(tc.err, &declaration) {
			t.Errorf("got %v, want a DiagnosticError: %s", tc.err, tc.want)
			continue
		}
		if want := fmt.Sprintf("frank_test.go:%d: %s", declaration.Diagnostic.Source.Line, tc.want); declaration.Error() != want {
			t.Errorf("got  %v\nwant %s", declaration, want)
		}
	}
	_, _, line, _ := runtime.Caller(0)
	err = app.Get("bad", ok)
	if want := fmt.Sprintf("frank_test.go:%d: invalid_pattern: ", line+1); err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("got %v, want the prefix %q", err, want)
	}
	unknown := &frank.DiagnosticError{Diagnostic: frank.Diagnostic{Code: "code", Message: "message"}}
	if got := unknown.Error(); got != "code: message" {
		t.Errorf("no source: %q", got)
	}
}

func TestPathValues(t *testing.T) {
	app, _ := frank.New()
	for _, pattern := range []string{
		"/middle/{v}/end", "/last/{v}", "/two/{v}/{w}", "/files/{v...}", "/{v...}", "/posts/{v}", "/posts/about",
	} {
		if err := app.Get(pattern, func(c *frank.Ctx) error {
			return json.NewEncoder(c.Response).Encode([]string{pattern, c.Param("v"), c.Param("w")})
		}, frank.Name(pattern)); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		pattern string
		values  []string
	}{
		{"/middle/{v}/end", []string{"", ".", "..", "/"}},
		{"/last/{v}", []string{"", ".", "..", "/"}},
		{"/files/{v...}", []string{".", "..", "./a", "../a", "a/.", "a/..", "a/./b", "a/../b", "/..", "../", "a//../b"}},
		{"/{v...}", []string{".", "..", "a/../b", "../a", "/", "//", "/a", "/a/b", "//a", "/images/x.png"}},
	} {
		for _, value := range tc.values {
			if link, err := app.Path(tc.pattern, map[string]string{"v": value}); code(err) != "reverse_value_mismatch" || link != "" {
				t.Errorf("%s with %q: got %q, %v, want reverse_value_mismatch", tc.pattern, value, link, err)
			}
		}
	}
	for _, value := range []string{"", ".", "..", "/"} {
		for _, values := range []map[string]string{{"v": value, "w": "x"}, {"v": "x", "w": value}} {
			if link, err := app.Path("/two/{v}/{w}", values); code(err) != "reverse_value_mismatch" || link != "" {
				t.Errorf("/two/{v}/{w} with %q: got %q, %v, want reverse_value_mismatch", values, link, err)
			}
		}
	}

	server := httptest.NewServer(app)
	defer server.Close()

	accept := func(pattern string, values map[string]string, want string, reached ...string) {
		t.Helper()
		link, err := app.Path(pattern, values)
		if err != nil || link != want || strings.HasPrefix(link, "//") {
			t.Errorf("%s with %q: got %q, %v, want %q", pattern, values, link, err, want)
			return
		}
		response, err := server.Client().Get(server.URL + link)
		if err != nil {
			t.Errorf("get %q: %v", link, err)
			return
		}
		body, err := io.ReadAll(response.Body)
		if closeErr := response.Body.Close(); err != nil || closeErr != nil {
			t.Errorf("read %q: %v, %v", link, err, closeErr)
			return
		}
		var got []string
		if err := json.Unmarshal(body, &got); err != nil || !slices.Equal(got, reached) {
			t.Errorf("%q reached %q, want %q", link, body, reached)
		}
	}

	for value, escaped := range map[string]string{
		"a": "a", "a b": "a%20b", " ": "%20", "\t": "%09", "a\nb": "a%0Ab", "\r\n": "%0D%0A", "\x00": "%00",
		"...": "...", "....": "....", ".a": ".a", "a.": "a.", "..a": "..a", ". ": ".%20", "a..b": "a..b",
		"%": "%25", "%2F": "%252F", "%2e%2e": "%252e%252e", "100%": "100%25", "a+b": "a+b",
		"?": "%3F", "a?b=c": "a%3Fb=c", "#": "%23", "a#b": "a%23b", ";": "%3B", "a;b=c": "a%3Bb=c", "a&b": "a&b",
		"\\": "%5C", "..\\a": "..%5Ca", "\\\\a": "%5C%5Ca", ":": ":", "a:b": "a:b", "@": "@", "{v}": "%7Bv%7D",
		"é": "%C3%A9", "日本": "%E6%97%A5%E6%9C%AC", "🎵": "%F0%9F%8E%B5", "\u00a0": "%C2%A0", "\u2028": "%E2%80%A8",
		"．．": "%EF%BC%8E%EF%BC%8E", "／": "%EF%BC%8F", "\"<>'": "%22%3C%3E%27",
	} {
		v := map[string]string{"v": value}
		accept("/middle/{v}/end", v, "/middle/"+escaped+"/end", "/middle/{v}/end", value, "")
		accept("/last/{v}", v, "/last/"+escaped, "/last/{v}", value, "")
		accept("/two/{v}/{w}", map[string]string{"v": value, "w": "x"}, "/two/"+escaped+"/x", "/two/{v}/{w}", value, "x")
		accept("/two/{v}/{w}", map[string]string{"v": "x", "w": value}, "/two/x/"+escaped, "/two/{v}/{w}", "x", value)
		accept("/files/{v...}", v, "/files/"+escaped, "/files/{v...}", value, "")
		accept("/files/{v...}", map[string]string{"v": "x/" + value + "/y"}, "/files/x/"+escaped+"/y", "/files/{v...}", "x/"+value+"/y", "")
		accept("/{v...}", v, "/"+escaped, "/{v...}", value, "")
	}
	for value, escaped := range map[string]string{
		"a/b": "a%2Fb", "/a": "%2Fa", "a/": "a%2F", "//": "%2F%2F", "../a": "..%2Fa", "/..": "%2F..",
	} {
		v := map[string]string{"v": value}
		accept("/middle/{v}/end", v, "/middle/"+escaped+"/end", "/middle/{v}/end", value, "")
		accept("/last/{v}", v, "/last/"+escaped, "/last/{v}", value, "")
	}
	for _, tc := range []struct{ pattern, value, link, route, reached string }{
		{"/files/{v...}", "", "/files/", "/files/{v...}", ""},
		{"/files/{v...}", "a/", "/files/a/", "/files/{v...}", "a/"},
		{"/{v...}", "", "/", "/{v...}", ""},
		{"/{v...}", "a/b/", "/a/b/", "/{v...}", "a/b/"},

		{"/files/{v...}", "/", "/files//", "/files/{v...}", ""},
		{"/files/{v...}", "/images/x.png", "/files//images/x.png", "/files/{v...}", "images/x.png"},
		{"/files/{v...}", "a//b", "/files/a//b", "/files/{v...}", "a/b"},
		{"/files/{v...}", "a//", "/files/a//", "/files/{v...}", "a/"},
		{"/{v...}", "a//b", "/a//b", "/{v...}", "a/b"},

		{"/posts/{v}", "about", "/posts/about", "/posts/about", ""},
		{"/{v...}", "posts/about", "/posts/about", "/posts/about", ""},
	} {
		accept(tc.pattern, map[string]string{"v": tc.value}, tc.link, tc.route, tc.reached, "")
	}
}

func TestWhiteSpaceInPatternsAndPrefixes(t *testing.T) {
	app, _ := frank.New()
	group, err := app.Group("/api")
	if err != nil {
		t.Fatal(err)
	}
	refused := func(text string, space rune) {
		t.Helper()
		_, _, line, _ := runtime.Caller(0)
		routeErr := app.Get(text, ok)
		groupedErr := group.Get(text, ok)
		_, prefixErr := app.Group(text)
		problem := fmt.Sprintf("has white space, U+%04X; remove it, or write a space as %%20", space)
		if !strings.HasPrefix(text, "/") {
			problem = "must be only a path that begins with a slash, without a method or white space"
		}
		pattern := fmt.Sprintf("invalid_pattern: pattern %q %s", text, problem)
		prefix := fmt.Sprintf("invalid_group_prefix: group prefix %q %s", text, problem)
		for i, tc := range []struct {
			err  error
			want string
		}{{routeErr, pattern}, {groupedErr, pattern}, {prefixErr, prefix}} {
			if want := fmt.Sprintf("frank_test.go:%d: %s", line+1+i, tc.want); tc.err == nil || tc.err.Error() != want {
				t.Errorf("got  %v\nwant %s", tc.err, want)
			}
		}
	}
	for r := range unicode.MaxRune + 1 {
		if unicode.Is(unicode.White_Space, r) {
			refused("/a"+string(r)+"b", r)
			refused(string(r)+"/a", r)
			refused("/a"+string(r), r)
		}
	}
	refused("/a\u00a0b c", '\u00a0')

	app, _ = frank.New()
	for _, text := range []string{"/a\u200bb", "/a%C2%A0b", "/a%20b"} {
		if err := app.Get(text, ok); err != nil {
			t.Errorf("pattern %q: %v", text, err)
		}
		group, err := app.Group("/api" + text)
		if err != nil {
			t.Errorf("prefix %q: %v", "/api"+text, err)
			continue
		}
		if err := group.Get("/x", ok); err != nil {
			t.Errorf("group %q: %v", "/api"+text, err)
		}
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/a%E2%80%8Bb", "/a%C2%A0b", "/a%20b", "/api/a%E2%80%8Bb/x", "/api/a%C2%A0b/x", "/api/a%20b/x"} {
		response := httptest.NewRecorder()
		app.ServeHTTP(response, httptest.NewRequest("GET", path, nil))
		if response.Body.String() != "ok" {
			t.Errorf("%s: %d %q", path, response.Code, response.Body)
		}
	}
}

func TestRouteConflictNamesTheOtherRoute(t *testing.T) {
	for _, tc := range []struct {
		name     string
		patterns []string
		conflict int
		with     int
	}{
		{"overlap", []string{"/a/b/{y}", "/a/{x}/b"}, 1, 0},
		{"first of three", []string{"/a/b/{y}", "/other", "/a/{x}/b"}, 2, 0},
		{"second of three", []string{"/other", "/a/b/{y}", "/a/{x}/b"}, 2, 1},
		{"same shape", []string{"/other", "/{x}", "/{y}"}, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, err := frank.New()
			if err != nil {
				t.Fatal(err)
			}
			_, _, line, _ := runtime.Caller(0)
			declare := []func(string) error{
				func(p string) error { return app.Get(p, ok) },
				func(p string) error { return app.Get(p, ok) },
				func(p string) error { return app.Get(p, ok) },
			}
			for i, pattern := range tc.patterns {
				if err := declare[i](pattern); err != nil {
					t.Fatal(err)
				}
			}
			var build *frank.BuildError
			if err := app.Build(); !errors.As(err, &build) || len(build.Diagnostics) != 1 {
				t.Fatalf("Build = %v, want one diagnostic", err)
			}
			got := build.Diagnostics[0]
			want := fmt.Sprintf(`route "GET %s" conflicts with route "GET %s" at frank_test.go:%d; both match some paths and neither is more specific; change one of the patterns so that no path matches both`,
				tc.patterns[tc.conflict], tc.patterns[tc.with], line+2+tc.with)
			if got.Code != string(frank.DiagnosticRouteConflict) || got.Message != want {
				t.Fatalf("got  %s: %s\nwant %s", got.Code, got.Message, want)
			}
		})
	}
}

func TestRouteConflictSkipsRejectedRoutes(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	for _, pattern := range []string{"/{a}/x/{b}", "/{a}/{b}/y", "/z/{b}/y", "/z/x/{c}"} {
		if err := app.Get(pattern, ok); err != nil {
			t.Fatal(err)
		}
	}
	var build *frank.BuildError
	if err := app.Build(); !errors.As(err, &build) || len(build.Diagnostics) != 2 {
		t.Fatalf("Build = %v, want two diagnostics", err)
	}
	for _, d := range build.Diagnostics {
		if strings.Contains(d.Message, `with route "GET /{a}/{b}/y"`) {
			t.Errorf("names a route that was never registered: %s", d.Message)
		}
	}
}

func stateError(t *testing.T, err error, code frank.StateCode) string {
	t.Helper()
	var state *frank.StateError
	if !errors.As(err, &state) || state.Code != string(code) {
		t.Fatalf("got %v, want a StateError with code %s", err, code)
	}
	return state.Message
}

func namedRoutes(t *testing.T) *frank.App {
	t.Helper()
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	for pattern, name := range map[string]string{
		"/records/{id}":                   "record.show",
		"/users/{id}":                     "user.show",
		"/songs":                          "Songs",
		"/files/{owner}/{path...}":        "files",
		"/orgs/{org}/{repo}/issues/{num}": "issue",
		"/unnamed":                        "",
	} {
		if err := app.Get(pattern, ok, frank.Name(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	return app
}

func TestUnknownRouteNameSuggestsDeclaredNames(t *testing.T) {
	app := namedRoutes(t)
	for name, want := range map[string]string{
		"":                 `a route name is required; the declared names are "Songs", "files", "issue", "record.show", "user.show"`,
		"nope":             `no route is named "nope"; the declared names are "Songs", "files", "issue", "record.show", "user.show"`,
		"ow":               `no route is named "ow"; the declared names are "Songs", "files", "issue", "record.show", "user.show"`,
		"how":              `no route is named "how"; did you mean "record.show" or "user.show"?`,
		"record":           `no route is named "record"; did you mean "record.show"?`,
		"record.show.html": `no route is named "record.show.html"; the declared names are "Songs", "files", "issue", "record.show", "user.show"`,
		"songs":            `no route is named "songs"; did you mean "Songs"?`,
		"Record.Show":      `no route is named "Record.Show"; did you mean "record.show"?`,
		"show":             `no route is named "show"; did you mean "record.show" or "user.show"?`,
	} {
		_, err := app.Path(name, nil)
		if got := stateError(t, err, frank.StateUnknownRouteName); got != want {
			t.Errorf("Path(%q)\ngot  %s\nwant %s", name, got, want)
		}
	}
}

func TestUnknownRouteNameNeverShortensSuggestions(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"d.show", "b.show", "a.show", "c.show", "show.x", "ab"} {
		if err := app.Get("/"+name, ok, frank.Name(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"show":  `no route is named "show"; 4 route names end in ".show", such as "a.show"; use the full name, including any group prefix`,
		".show": `no route is named ".show"; the declared names are "a.show", "ab", "b.show", "c.show", "d.show", "show.x"`,
		"xabx":  `no route is named "xabx"; the declared names are "a.show", "ab", "b.show", "c.show", "d.show", "show.x"`,
	} {
		_, err := app.Path(name, nil)
		if got := stateError(t, err, frank.StateUnknownRouteName); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

func TestReverseValueMismatchNamesKeysOnly(t *testing.T) {
	app := namedRoutes(t)
	const secret = "visitor-secret"
	for _, tc := range []struct {
		route  string
		values map[string]string
		want   string
	}{
		{"record.show", nil, `values for route "record.show" must match the wildcards in "/records/{id}": missing "id"`},
		{"record.show", map[string]string{"ID": secret}, `values for route "record.show" must match the wildcards in "/records/{id}": missing "id"; unexpected "ID"`},
		{"record.show", map[string]string{"id": ""}, `values for route "record.show" must match the wildcards in "/records/{id}": "id" must not be empty`},
		{"record.show", map[string]string{"id": secret + "\xff"}, `values for route "record.show" must match the wildcards in "/records/{id}": "id" must be valid UTF-8`},
		{"record.show", map[string]string{"id": secret, "b": secret, "a": secret}, `values for route "record.show" must match the wildcards in "/records/{id}": unexpected "a", "b"`},
		{"issue", map[string]string{"x": secret}, `values for route "issue" must match the wildcards in "/orgs/{org}/{repo}/issues/{num}": missing "num", "org", "repo"; unexpected "x"`},
		{"files", map[string]string{"owner": "", "path": secret + "\xff"}, `values for route "files" must match the wildcards in "/files/{owner}/{path...}": "owner" must not be empty; "path" must be valid UTF-8`},
		{"Songs", map[string]string{"id": secret}, `values for route "Songs" must match the wildcards in "/songs": unexpected "id"`},
	} {
		_, err := app.Path(tc.route, tc.values)
		got := stateError(t, err, frank.StateReverseValueMismatch)
		if got != tc.want {
			t.Errorf("got  %s\nwant %s", got, tc.want)
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error shows a value: %v", err)
		}
	}
	if path, err := app.Path("files", map[string]string{"owner": "o", "path": ""}); err != nil || path != "/files/o/" {
		t.Errorf("empty catch-all: %q, %v", path, err)
	}
}

func TestFrozenGraphNamesTheDeclaration(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/api")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	_, groupErr := app.Group("/late")
	pass := func(next http.Handler) http.Handler { return next }
	for declared, err := range map[string]error{
		`route "GET /x"`:              app.Get("/x", ok),
		`route "POST /api/x"`:         group.Post("/x", ok),
		`group "/late"`:               groupErr,
		`middleware for group "/api"`: group.Use(pass),
	} {
		want := "cannot add " + declared + " because the app is already built; call Build last"
		if got := stateError(t, err, frank.StateGraphFrozen); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

func TestUnusableAppsSayHowToGetOne(t *testing.T) {
	unbuilt, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	var missing *frank.App
	zero := &frank.App{}
	errorOf := func(_ any, err error) error { return err }
	for _, tc := range []struct {
		name string
		err  error
		code frank.StateCode
		want string
	}{
		{"unbuilt Routes", errorOf(unbuilt.Routes()), frank.StateGraphUnbuilt, "the app is not built; call Build first and check its error, or in middleware call this inside the handler it returns"},
		{"unbuilt Path", errorOf(unbuilt.Path("x", nil)), frank.StateGraphUnbuilt, "the app is not built; call Build first and check its error, or in middleware call this inside the handler it returns"},
		{"nil Build", missing.Build(), frank.StateInvalid, "nil app; create one with frank.New and check its error"},
		{"zero Build", zero.Build(), frank.StateInvalid, "zero-value app; create one with frank.New"},
		{"zero Get", zero.Get("/", ok), frank.StateInvalid, "zero-value app; create one with frank.New"},
		{"zero Use", zero.Use(), frank.StateInvalid, "zero-value app; create one with frank.New"},
		{"zero Group", errorOf(zero.Group("/x")), frank.StateInvalid, "zero-value app; create one with frank.New"},
		{"zero Routes", errorOf(zero.Routes()), frank.StateInvalid, "zero-value app; create one with frank.New"},
		{"zero group Get", (&frank.Group{}).Get("/", ok), frank.StateInvalid, "zero-value group; create one with App.Group and check its error"},
		{"zero group Use", (&frank.Group{}).Use(), frank.StateInvalid, "zero-value group; create one with App.Group and check its error"},
	} {
		if got := stateError(t, tc.err, tc.code); got != tc.want {
			t.Errorf("%s\ngot  %s\nwant %s", tc.name, got, tc.want)
		}
	}
}

func TestInvalidPatternSaysWhatIsWrong(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/api")
	if err != nil {
		t.Fatal(err)
	}
	const wildcard = " has a malformed wildcard; use a whole segment such as {id}, or {path...} or {$} at the end, and name each one with a different Go identifier"
	for _, tc := range []struct {
		err  error
		want string
	}{
		{app.Get("GET /songs", ok), `pattern "GET /songs" must not include a method; pass only the path to a method such as Get, or use Handle("GET", "/songs", handler)`},
		{app.Handle("POST", "POST  /songs", ok), `pattern "POST  /songs" must not include a method; pass only the path to a method such as Get, or use Handle("POST", "/songs", handler)`},
		{group.Get("DELETE /songs", ok), `pattern "DELETE /songs" must not include a method; pass only the path to a method such as Get, or use Handle("DELETE", "/songs", handler)`},
		{app.Get("", ok), `pattern "" must begin with a slash`},
		{app.Get("songs", ok), `pattern "songs" must begin with a slash`},
		{app.Get("GET songs", ok), `pattern "GET songs" must be only a path that begins with a slash, without a method or white space`},
		{app.Get("/two words", ok), `pattern "/two words" has white space, U+0020; remove it, or write a space as %20`},
		{app.Get("/songs?q=1", ok), `pattern "/songs?q=1" must be a path without a query or a fragment`},
		{app.Get("/a//b", ok), `pattern "/a//b" must be a clean path, such as "/a/b"`},
		{group.Get("/../b/", ok), `pattern "/../b/" in group "/api" must be a clean path, such as "/b/"`},
		{app.Get("/{user-id}", ok), `pattern "/{user-id}"` + wildcard},
		{app.Get("/v{id}", ok), `pattern "/v{id}"` + wildcard},
		{app.Get("/{path...}/x", ok), `pattern "/{path...}/x"` + wildcard},
		{app.Get("/{id}/{id}", ok), `pattern "/{id}/{id}"` + wildcard},
		{group.Get("/{", ok), `pattern "/api/{"` + wildcard},
	} {
		var declaration *frank.DiagnosticError
		if !errors.As(tc.err, &declaration) || declaration.Diagnostic.Code != string(frank.DiagnosticInvalidPattern) {
			t.Errorf("got %v, want invalid_pattern: %s", tc.err, tc.want)
			continue
		}
		if got := declaration.Diagnostic.Message; got != tc.want {
			t.Errorf("got  %s\nwant %s", got, tc.want)
		}
	}
}

func TestPathErrorsRepeatOnlyShortPlainNames(t *testing.T) {
	app := namedRoutes(t)
	long := strings.Repeat("a", 100)
	const hidden = `no route has that name; the declared names are "Songs", "files", "issue", "record.show", "user.show"`
	for name, want := range map[string]string{
		long:                       `no route is named "` + long + `"; the declared names are "Songs", "files", "issue", "record.show", "user.show"`,
		long + "a":                 hidden,
		strings.Repeat("a", 1<<20): hidden,
		"visitor@example":          hidden,
		"record.show\n":            hidden,
		"record.show visitor":      hidden,
		"café":                     hidden,
	} {
		_, err := app.Path(name, nil)
		if got := stateError(t, err, frank.StateUnknownRouteName); got != want {
			t.Errorf("Path(%.40q)\ngot  %.300s\nwant %.300s", name, got, want)
		}
	}
	const values = `values for route "record.show" must match the wildcards in "/records/{id}": `
	for _, tc := range []struct {
		keys []string
		want string
	}{
		{[]string{"a@b"}, "1 unexpected key"},
		{[]string{"a@b", strings.Repeat("k", 101)}, "2 unexpected keys"},
		{[]string{"b", "a@b", "a"}, `unexpected "a", "b" and 1 more`},
		{[]string{"e", "d", "c", "b", "a"}, `unexpected "a", "b", "c", "d", "e"`},
		{[]string{"g", "f", "e", "d", "c", "b", "a"}, `unexpected "a", "b", "c", "d", "e" and 2 more`},
	} {
		given := map[string]string{"id": "1"}
		for _, key := range tc.keys {
			given[key] = "x"
		}
		_, err := app.Path("record.show", given)
		if got := stateError(t, err, frank.StateReverseValueMismatch); got != values+tc.want {
			t.Errorf("got  %.300s\nwant %s", got, values+tc.want)
		}
	}
}

func TestNilMiddlewareResultIsNotCalledAConflict(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	broken := func(http.Handler) http.Handler { return nil }
	if err := errors.Join(app.Get("/", ok), app.Get("/home", ok, frank.RouteMiddleware(broken))); err != nil {
		t.Fatal(err)
	}
	var build *frank.BuildError
	if err := app.Build(); !errors.As(err, &build) || len(build.Diagnostics) != 1 {
		t.Fatalf("Build = %v, want one diagnostic", err)
	}
	const want = `middleware 1 of 1 (App.Use first, then the group's, then the route's) for route "GET /home" returned a nil handler; make it return an http.Handler`
	if got := build.Diagnostics[0]; got.Code != string(frank.DiagnosticNilMiddleware) || got.Message != want {
		t.Errorf("got  %s: %s\nwant %s", got.Code, got.Message, want)
	}
}

func TestMethodInPatternAdviceWorks(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/api")
	if err != nil {
		t.Fatal(err)
	}
	const wildcard = " has a malformed wildcard; use a whole segment such as {id}, or {path...} or {$} at the end, and name each one with a different Go identifier"
	for _, tc := range []struct {
		err  error
		want string
	}{
		{app.Get("GET /x?q", ok), `pattern "GET /x?q" must not include a method, and pattern "/x?q" must be a path without a query or a fragment`},
		{app.Get("GET /a b", ok), `pattern "GET /a b" must not include a method, and pattern "/a b" has white space, U+0020; remove it, or write a space as %20`},
		{app.Get("GET /a//b", ok), `pattern "GET /a//b" must not include a method, and pattern "/a//b" must be a clean path, such as "/a/b"`},
		{group.Get("GET /{user-id}", ok), `pattern "GET /{user-id}" must not include a method, and pattern "/api/{user-id}"` + wildcard},
		{group.Get("GET /x", ok), `pattern "GET /x" must not include a method; pass only the path to a method such as Get, or use Handle("GET", "/x", handler)`},
	} {
		var declaration *frank.DiagnosticError
		if !errors.As(tc.err, &declaration) || declaration.Diagnostic.Code != string(frank.DiagnosticInvalidPattern) || declaration.Diagnostic.Message != tc.want {
			t.Errorf("got  %v\nwant %s", tc.err, tc.want)
		}
	}
}

func TestRouteSuggestionsNeverHideTheRightName(t *testing.T) {
	const none = "; the declared names are "
	for _, tc := range []struct {
		declared []string
		name     string
		want     string
	}{
		{[]string{"venue.show", "order.show", "artist.show", "appraisal.show", "alarm.show"}, "show", `; 5 route names end in ".show", such as "alarm.show"; use the full name, including any group prefix`},
		{[]string{"venue.show", "order.show", "artist.show"}, "show", `; did you mean "artist.show" or "order.show" or "venue.show"?`},
		{[]string{"page-a", "page-b", "page-c", "page-d"}, "page", none + `"page-a", "page-b", "page-c", "page-d"`},
		{[]string{"page-a", "page-b", "page-c"}, "page", `; did you mean "page-a" or "page-b" or "page-c"?`},
		{[]string{"shelf"}, "shelf-list", none + `"shelf"`},
		{[]string{"shelf"}, "shelves", none + `"shelf"`},
		{[]string{"shelf"}, "shelf-a", `; did you mean "shelf"?`},
		{[]string{"shelf"}, "admin/shelf", `; did you mean "shelf"?`},
		{[]string{"shelf"}, "shelf/admin", none + `"shelf"`},
	} {
		app, err := frank.New()
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range tc.declared {
			if err := app.Get("/"+name, ok, frank.Name(name)); err != nil {
				t.Fatal(err)
			}
		}
		if err := app.Build(); err != nil {
			t.Fatal(err)
		}
		_, err = app.Path(tc.name, nil)
		if got, want := stateError(t, err, frank.StateUnknownRouteName), `no route is named "`+tc.name+`"`+tc.want; got != want {
			t.Errorf("declared %q\ngot  %s\nwant %s", tc.declared, got, want)
		}
	}
}

func TestRouteConflictBetweenHeadAndGet(t *testing.T) {
	for _, routes := range [][2][2]string{
		{{"HEAD", "/x/{a}"}, {"GET", "/x/b"}},
		{{"GET", "/x/b"}, {"HEAD", "/x/{a}"}},
	} {
		app, err := frank.New()
		if err != nil {
			t.Fatal(err)
		}
		for _, route := range routes {
			if err := app.Handle(route[0], route[1], ok); err != nil {
				t.Fatal(err)
			}
		}
		var build *frank.BuildError
		if err := app.Build(); !errors.As(err, &build) || len(build.Diagnostics) != 1 {
			t.Fatalf("Build = %v, want one diagnostic", err)
		}
		got := build.Diagnostics[0]
		begin := fmt.Sprintf("route %q conflicts with route %q at frank_test.go:", routes[1][0]+" "+routes[1][1], routes[0][0]+" "+routes[0][1])
		if got.Code != string(frank.DiagnosticRouteConflict) || !strings.HasPrefix(got.Message, begin) || !strings.HasSuffix(got.Message, "; a GET route also answers HEAD, and neither is more specific; change one of the patterns so that no path matches both") {
			t.Errorf("got %s: %s", got.Code, got.Message)
		}
	}
}

func TestDiagnosticsQuoteUnprintableFileNames(t *testing.T) {
	for file, shown := range map[string]string{
		"e\x1b[31mvil.go": `"e\x1b[31mvil.go"`,
		"a\nb.go":         `"a\nb.go"`,
		"a\xffb.go":       `"a\xffb.go"`,
		"my app.go":       "my app.go",
	} {
		err := &frank.BuildError{Diagnostics: []frank.Diagnostic{{Code: "code", Message: "text", Source: frank.Source{File: "/nowhere/" + file, Line: 7}}}}
		if got, want := err.Error(), "frank build failed with 1 diagnostic:\n"+shown+":7: code: text"; got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
}

func TestReverseNamesValuesThatLeadElsewhere(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(
		app.Get("/songs/{id}", ok, frank.Name("song")),
		app.Get("/files/{path...}", ok, frank.Name("file")),
		app.Get("/{path...}", ok, frank.Name("page")),
		app.Build(),
	); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, pattern, key, rule string
		values                   []string
	}{
		{"song", "/songs/{id}", "id", `be ".", ".." or "/", which link to another page`, []string{".", "..", "/"}},
		{"file", "/files/{path...}", "path", `have a "." or ".." segment, which links to another page`, []string{".", "..", "../secret", "a/./b", "a/.."}},
		{"page", "/{path...}", "path", `start with "/" or have a "." or ".." segment, which link to another page`, []string{"/secret.example", "/", "a/../b"}},
	} {
		want := fmt.Sprintf("values for route %q must match the wildcards in %q: %q must not %s", tc.name, tc.pattern, tc.key, tc.rule)
		for _, value := range tc.values {
			_, err := app.Path(tc.name, map[string]string{tc.key: value})
			if got := stateError(t, err, frank.StateReverseValueMismatch); got != want {
				t.Errorf("%s with %q:\ngot  %s\nwant %s", tc.name, value, got, want)
			}
		}
	}
	for _, tc := range []struct{ name, key, value string }{{"song", "id", "..."}, {"file", "path", "/a//b"}, {"page", "path", "a//b"}} {
		if _, err := app.Path(tc.name, map[string]string{tc.key: tc.value}); err != nil {
			t.Errorf("%s with %q: %v", tc.name, tc.value, err)
		}
	}
	_, err = app.Path("file", map[string]string{"path": "/a", "extra": "1"})
	want := `values for route "file" must match the wildcards in "/files/{path...}": unexpected "extra"`
	if got := stateError(t, err, frank.StateReverseValueMismatch); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestMessagesCutLongDeclarations(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	quotes := strings.Repeat("\"", 300)
	const size = 3 << 20
	long := strings.Repeat("é", size)
	cut := strings.Repeat("é", 199)
	group, err := app.Group("/" + long)
	if err != nil {
		t.Fatal(err)
	}
	_, prefixErr := app.Group(long)
	for _, tc := range []struct {
		err  error
		want string
	}{
		{app.Get("/"+long, nil), `handler for route "GET /` + cut[:len(cut)-8] + `"... (3145733 characters) must not be nil; pass a func(*frank.Ctx) error`},
		{app.Get(quotes, ok), `pattern "` + strings.Repeat(`\"`, 200) + `"... (300 characters) must begin with a slash`},
		{app.Get(long, ok), `pattern "é` + cut + `"... (3145728 characters) must begin with a slash`},
		{app.Get("/"+strings.Repeat("a", 199)+"?", ok), `pattern "/` + strings.Repeat("a", 199) + `"... (201 characters) must be a path without a query or a fragment`},
		{app.Get("/"+strings.Repeat("a", 198)+"?", ok), `pattern "/` + strings.Repeat("a", 198) + `?" must be a path without a query or a fragment`},
		{app.Handle(long, "/x", ok), `method "é` + cut + `"... (3145728 characters) for pattern "/x" must be one HTTP method, such as "GET"`},
		{group.Use(nil), `middleware for group "/` + cut + `"... (3145729 characters) must not be nil; pass a func(http.Handler) http.Handler, or leave it out`},
		{prefixErr, `group prefix "é` + cut + `"... (3145728 characters) must be a clean path that begins with a slash and doesn't end with one, such as "/` + cut + `"... (3145729 characters)`},
	} {
		var declaration *frank.DiagnosticError
		if !errors.As(tc.err, &declaration) {
			t.Fatalf("got %.300v, want a DiagnosticError", tc.err)
		}
		if got := declaration.Diagnostic.Message; got != tc.want {
			t.Errorf("got  %.600s\nwant %s", got, tc.want)
		}
	}

	app, err = frank.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(app.Get("/"+long+"/{a}/b", ok, frank.Name(long)), app.Get("/"+long+"/a/{b}", ok, frank.Name(long))); err != nil {
		t.Fatal(err)
	}
	if err := app.Build(); err == nil || len(err.Error()) > 3000 || strings.Count(err.Error(), "characters)") != 3 {
		t.Errorf("Build = %.3000v, want three cut texts", err)
	}
}

func TestMiddlewareReadsTheGraphInsideItsHandler(t *testing.T) {
	const want = "graph_unbuilt: the app is not built; call Build first and check its error, or in middleware call this inside the handler it returns"
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	link := ""
	if err := errors.Join(
		app.Use(func(next http.Handler) http.Handler {
			if _, err := app.Routes(); err == nil || err.Error() != want {
				t.Errorf("Routes during Build\ngot  %v\nwant %s", err, want)
			}
			if _, err := app.Path("home", nil); err == nil || err.Error() != "read routes for reverse path: "+want {
				t.Errorf("Path during Build\ngot  %v\nwant it to end in %s", err, want)
			}
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var err error
				if link, err = app.Path("home", nil); err != nil {
					t.Error(err)
				}
				next.ServeHTTP(w, r)
			})
		}),
		app.Get("/home", ok, frank.Name("home")),
		app.Build(),
	); err != nil {
		t.Fatal(err)
	}
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/home", nil))
	if link != "/home" {
		t.Errorf("link = %q, want /home", link)
	}
}

func TestGroupPrefixSaysWhichRuleItBroke(t *testing.T) {
	const (
		root  = ` must be a path such as "/api"; for routes at the root, use App.Get with RouteMiddleware`
		clean = " must be a clean path that begins with a slash and doesn't end with one, such as "
	)
	for prefix, want := range map[string]string{
		"":          root,
		"/":         root,
		"//":        root,
		"posts":     clean + `"/posts"`,
		"/posts/":   clean + `"/posts"`,
		"posts/":    clean + `"/posts"`,
		"/a//b":     clean + `"/a/b"`,
		"/a/../b/":  clean + `"/b"`,
		"/{user}":   " must not have a wildcard; put it in the patterns of the group's routes",
		"/a?b":      " must be a path without a query or a fragment",
		"/a#b":      " must be a path without a query or a fragment",
		"GET /api":  " must be only a path that begins with a slash, without a method or white space",
		"/my files": " has white space, U+0020; remove it, or write a space as %20",
		"/a\tb":     " has white space, U+0009; remove it, or write a space as %20",
	} {
		app, err := frank.New()
		if err != nil {
			t.Fatal(err)
		}
		_, err = app.Group(prefix)
		var declaration *frank.DiagnosticError
		if !errors.As(err, &declaration) || declaration.Diagnostic.Code != string(frank.DiagnosticInvalidGroupPrefix) {
			t.Errorf("Group(%q) = %v, want invalid_group_prefix", prefix, err)
			continue
		}
		if got, want := declaration.Diagnostic.Message, fmt.Sprintf("group prefix %q%s", prefix, want); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/my%20files")
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(group.Get("/{id}", ok), app.Build()); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/my%20files/1", nil))
	if w.Code != http.StatusOK {
		t.Errorf("a prefix with %%20 answers %d, want 200", w.Code)
	}
}

func TestEmptyGroupPatternSaysHowToDeclareThePrefix(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/posts")
	if err != nil {
		t.Fatal(err)
	}
	var declaration *frank.DiagnosticError
	if err := group.Get("", ok); !errors.As(err, &declaration) {
		t.Fatalf("got %v, want a DiagnosticError", err)
	}
	const want = `pattern "" in group "/posts" must begin with a slash; for "/posts" itself, declare it on the App, which doesn't add the group's middleware or name prefix`
	if got := declaration.Diagnostic.Message; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestMethodAndPatternMessagesSayWhatToWrite(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{app.Handle("", "/x", ok), `method "" for pattern "/x" must be one HTTP method, such as "GET"`},
		{app.Handle("GET, POST", "/x", ok), `method "GET, POST" for pattern "/x" must be one HTTP method, such as "GET"`},
		{app.Get("/my files", ok), `pattern "/my files" has white space, U+0020; remove it, or write a space as %20`},
		{app.Handle("CONNECT", "/a//b", ok), `pattern "/a//b" must be a clean path, such as "/a/b"`},
		{app.Get("CONNECT /a//b", ok), `pattern "CONNECT /a//b" must not include a method, and pattern "/a//b" must be a clean path, such as "/a/b"`},
	} {
		var declaration *frank.DiagnosticError
		if !errors.As(tc.err, &declaration) {
			t.Errorf("got %v, want a DiagnosticError", tc.err)
			continue
		}
		if got := declaration.Diagnostic.Message; got != tc.want {
			t.Errorf("got  %s\nwant %s", got, tc.want)
		}
	}

	app, err = frank.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(app.Get("/my%20files", ok), app.Handle("CONNECT", "/a/b", ok), app.Build()); err != nil {
		t.Fatal(err)
	}
	for _, target := range [][2]string{{"GET", "/my%20files"}, {"CONNECT", "/a/b"}} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, target[1], nil)
		r.Method = target[0]
		app.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Errorf("%s %s answers %d, want 200", target[0], target[1], w.Code)
		}
	}
}

func TestFrozenGraphLocatesUseAndOptions(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	pass := func(next http.Handler) http.Handler { return next }
	_, _, line, _ := runtime.Caller(0)
	useErr := app.Use(pass)
	loggerErr := frank.WithLogger(slog.Default())(app)
	handlerErr := frank.WithErrorHandler(func(*frank.Ctx, error) {})(app)
	for i, tc := range []struct {
		declared string
		err      error
	}{{"app middleware", useErr}, {"options", loggerErr}, {"options", handlerErr}} {
		want := fmt.Sprintf("cannot add %s at frank_test.go:%d because the app is already built; call Build last", tc.declared, line+1+i)
		if got := stateError(t, tc.err, frank.StateGraphFrozen); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

func TestPathListsEveryMissingOrRefusedKey(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	const pattern = "/{a}/{b}/{c}/{d}/{e}/{f}/{g}"
	if err := errors.Join(app.Get(pattern, ok, frank.Name("deep")), app.Build()); err != nil {
		t.Fatal(err)
	}
	const start = `values for route "deep" must match the wildcards in "` + pattern + `": `
	empty := map[string]string{"a": "", "b": "", "c": "", "d": "", "e": "", "f": "", "g": ""}
	for _, tc := range []struct {
		values map[string]string
		want   string
	}{
		{nil, `missing "a", "b", "c", "d", "e", "f", "g"`},
		{empty, `"a" must not be empty; "b" must not be empty; "c" must not be empty; "d" must not be empty; "e" must not be empty; "f" must not be empty; "g" must not be empty`},
	} {
		_, err := app.Path("deep", tc.values)
		if got := stateError(t, err, frank.StateReverseValueMismatch); got != start+tc.want {
			t.Errorf("got  %s\nwant %s", got, start+tc.want)
		}
	}
}

func TestUnknownRouteNameSaysWhereTheNamesAre(t *testing.T) {
	const listed = `"/n00", "/n01", "/n02", "/n03", "/n04", "/n05", "/n06", "/n07", "/n08", "/n09"`
	for count, want := range map[int]string{
		0:  "; no route has a name, so declare one with frank.Name",
		10: "; the declared names are " + listed,
		11: "; App.Routes lists the declared names, including any group prefix",
	} {
		app, err := frank.New()
		if err != nil {
			t.Fatal(err)
		}
		if err := app.Get("/", ok); err != nil {
			t.Fatal(err)
		}
		for i := range count {
			name := fmt.Sprintf("/n%02d", i)
			if err := app.Get(name, ok, frank.Name(name)); err != nil {
				t.Fatal(err)
			}
		}
		if err := app.Build(); err != nil {
			t.Fatal(err)
		}
		for name, unknown := range map[string]string{"missing": `no route is named "missing"`, "a visitor's text": "no route has that name"} {
			_, err := app.Path(name, nil)
			if got := stateError(t, err, frank.StateUnknownRouteName); got != unknown+want {
				t.Errorf("%d names\ngot  %s\nwant %s", count, got, unknown+want)
			}
		}
	}
}

func TestUnknownRouteNameShowsAPrefixWithoutADot(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/users", frank.NamePrefix("users"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(group.Get("/edit", ok, frank.Name("edit")), app.Build()); err != nil {
		t.Fatal(err)
	}
	_, err = app.Path("users.edit", nil)
	const want = `no route is named "users.edit"; the declared names are "usersedit"`
	if got := stateError(t, err, frank.StateUnknownRouteName); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestIncompleteFailureSaysWhatToSet(t *testing.T) {
	const incomplete = "incomplete frank.Failure: set Status from 400 to 599, Code and Public"
	for _, tc := range []struct {
		failure *frank.Failure
		want    string
	}{
		{&frank.Failure{}, incomplete},
		{&frank.Failure{Status: 404}, incomplete},
		{&frank.Failure{Status: 404, Code: "no_song"}, incomplete},
		{&frank.Failure{Status: 404, Public: "No song"}, incomplete + ": No song"},
		{&frank.Failure{Status: 404, Public: "No song", Cause: errPrivate}, incomplete + ": " + errPrivate.Error()},
		{&frank.Failure{Status: 399, Code: "no_song", Public: "No song"}, incomplete + ": No song"},
		{&frank.Failure{Status: 600, Code: "no_song", Public: "No song"}, incomplete + ": No song"},
		{&frank.Failure{Status: 400, Code: "no_song", Public: "No song"}, "No song"},
		{&frank.Failure{Status: 599, Code: "no_song", Public: "No song", Cause: errPrivate}, errPrivate.Error()},
	} {
		if got := tc.failure.Error(); got != tc.want {
			t.Errorf("%+v\ngot  %s\nwant %s", *tc.failure, got, tc.want)
		}
		if known := !strings.HasPrefix(tc.want, incomplete); known != (oneRouteStatus(t, tc.failure) == tc.failure.Status) {
			t.Errorf("%+v: the text and the response disagree", *tc.failure)
		}
	}
}

func oneRouteStatus(t *testing.T, err error) int {
	t.Helper()
	w := httptest.NewRecorder()
	oneRoute(t, func(*frank.Ctx) error { return err }).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	return w.Code
}

func TestUnwrapGivesTheConnectionBack(t *testing.T) {
	app := oneRoute(t, func(c *frank.Ctx) error {
		if err := http.NewResponseController(c.Response).Flush(); err != nil {
			t.Errorf("Flush = %v", err)
		}
		c.Response.(http.Flusher).Flush()
		conn, _, err := http.NewResponseController(c.Response).Hijack()
		if err != nil {
			t.Errorf("Hijack = %v", err)
			return err
		}
		return conn.Close()
	})
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		app.ServeHTTP(onlyUnwraps{w}, r)
	}))
	defer server.Close()
	response, err := http.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Error(err)
	}
	<-done
}

type onlyUnwraps struct{ inner http.ResponseWriter }

func (w onlyUnwraps) Header() http.Header         { return w.inner.Header() }
func (w onlyUnwraps) Write(p []byte) (int, error) { return w.inner.Write(p) }
func (w onlyUnwraps) WriteHeader(status int)      { w.inner.WriteHeader(status) }
func (w onlyUnwraps) Unwrap() http.ResponseWriter { return w.inner }

func stderrOf(t *testing.T, devToken string, run func()) string {
	t.Helper()
	var stderr bytes.Buffer
	runAlone(t, devToken, &stderr, run)
	return regexp.MustCompile(`(?m)^time=\S+ `).ReplaceAllString(stderr.String(), "")
}

func runAlone(t *testing.T, devToken string, stderr io.Writer, run func()) {
	t.Helper()
	const child = "FRANK_TEST_CHILD"
	if os.Getenv(child) != "" {
		run()
		if t.Failed() {
			os.Exit(1)
		}
		os.Exit(0)
	}
	name := "^" + strings.ReplaceAll(regexp.QuoteMeta(t.Name()), "/", "$/^") + "$"
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run="+name)

	cmd.Env = append(os.Environ(), child+"=1", "FRANK_DEV_READY_TOKEN="+devToken, "GORACE=atexit_sleep_ms=0 "+os.Getenv("GORACE"))
	var stdout bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("child: %v\n%s\n%s", err, stdout.String(), stderr)
	}
}

func answers(t *testing.T, app http.Handler, path string, status int, body string) {
	t.Helper()
	rr := httptest.NewRecorder()
	app.ServeHTTP(rr, httptest.NewRequest("GET", path, nil))
	if rr.Code != status || rr.Body.String() != body {
		t.Errorf("GET %s: %d %q, want %d %q", path, rr.Code, rr.Body.String(), status, body)
	}
}

const (
	internalError = `{"code":"internal_error","message":"Internal Server Error"}` + "\n"
	hintAttribute = ` hint="the error isn't shown, because it can hold visitors' data; to log it, pass frank.WithErrorHandler(func(c *frank.Ctx, err error) { log.Print(err) }) to frank.New"`
)

func appThatFails(t *testing.T, options ...frank.Option) *frank.App {
	t.Helper()
	app, err := frank.New(options...)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(
		app.Get("/orders/{id}", func(*frank.Ctx) error { return errors.New("open orders.db: no such file") }),
		app.Get("/busy", func(*frank.Ctx) error { return &frank.Failure{Status: 503, Code: "busy", Public: "Busy"} }),
		app.Get("/gone", func(*frank.Ctx) error { return &frank.Failure{Status: 404, Code: "gone", Public: "Gone"} }),
		app.Build(),
	); err != nil {
		t.Fatal(err)
	}
	return app
}

func failRequests(t *testing.T, app http.Handler) {
	t.Helper()
	answers(t, app, "/gone", 404, `{"code":"gone","message":"Gone"}`+"\n")
	answers(t, app, "/orders/7", 500, internalError)
	answers(t, app, "/busy", 503, `{"code":"busy","message":"Busy"}`+"\n")
}

func TestFailureWithoutALoggerIsReported(t *testing.T) {
	const orders = `level=ERROR msg=handler_error method=GET route_pattern=/orders/{id} status=500`
	const busy = "level=ERROR msg=handler_error method=GET route_pattern=/busy status=503\n"
	t.Run("two apps", func(t *testing.T) {
		got := stderrOf(t, "", func() {
			failRequests(t, appThatFails(t))
			failRequests(t, appThatFails(t))
		})
		if want := orders + hintAttribute + "\n" + busy + orders + "\n" + busy; got != want {
			t.Errorf("got\n%swant\n%s", got, want)
		}
	})
	t.Run("with a logger", func(t *testing.T) {
		got := stderrOf(t, "", func() {
			var logs bytes.Buffer
			failRequests(t, appThatFails(t, frank.WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
				if a.Key == slog.TimeKey {
					return slog.Attr{}
				}
				return a
			}})))))
			want := "level=ERROR msg=handler_error committed=false class=known status=404 code=gone method=GET route_pattern=/gone\n" +
				"level=ERROR msg=handler_error committed=false class=unknown status=500 code=\"\" method=GET route_pattern=/orders/{id}\n" +
				"level=ERROR msg=handler_error committed=false class=known status=503 code=busy method=GET route_pattern=/busy\n"
			if logs.String() != want {
				t.Errorf("got\n%swant\n%s", logs.String(), want)
			}
		})
		if got != "" {
			t.Errorf("stderr: %s", got)
		}
	})
	t.Run("with an error handler", func(t *testing.T) {
		if got := stderrOf(t, "", func() { failRequests(t, appThatFails(t, frank.WithErrorHandler(func(*frank.Ctx, error) {}))) }); got != "" {
			t.Errorf("stderr: %s", got)
		}
	})
	t.Run("visitor left", func(t *testing.T) {
		got := stderrOf(t, "", func() {
			serve := func(end bool, err error, options ...frank.Option) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				app := oneRoute(t, func(*frank.Ctx) error {
					if end {
						cancel()
					}
					return err
				}, options...)
				rr := httptest.NewRecorder()
				app.ServeHTTP(rr, httptest.NewRequestWithContext(ctx, "GET", "/", nil))
				if rr.Code != 500 || rr.Body.String() != internalError {
					t.Errorf("response: %d %q", rr.Code, rr.Body.String())
				}
			}
			canceled := fmt.Errorf("list: %w", context.Canceled)
			var logs bytes.Buffer
			serve(true, canceled)
			serve(true, canceled, frank.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			serve(true, errors.New("closed"))
			serve(false, canceled)
			if strings.Count(logs.String(), "msg=handler_error") != 1 {
				t.Errorf("logger: %s", logs.String())
			}
		})
		const line = "level=ERROR msg=handler_error method=GET route_pattern=/{$} status=500"
		if want := line + hintAttribute + "\n" + line + "\n"; got != want {
			t.Errorf("got\n%swant\n%s", got, want)
		}
	})
	t.Run("no route and a failed write", func(t *testing.T) {
		got := stderrOf(t, "", func() {
			app := appThatFails(t)
			answers(t, app, "/none", 404, "404 page not found\n")
			app.ServeHTTP(&failedResponse{header: make(http.Header)}, httptest.NewRequest("GET", "/gone", nil))
		})
		if got != "" {
			t.Errorf("stderr: %s", got)
		}
	})
}

func TestStderrHintCompiles(t *testing.T) {
	code := regexp.MustCompile(`pass (frank\.WithErrorHandler\(.*\)) to frank\.New`).FindStringSubmatch(hintAttribute)
	if code == nil || code[1] != "frank.WithErrorHandler(func(c *frank.Ctx, err error) { log.Print(err) })" {
		t.Fatalf("hint code: %q", code)
	}
	if _, err := frank.New(frank.WithErrorHandler(func(c *frank.Ctx, err error) { log.Print(err) })); err != nil {
		t.Error(err)
	}
}

func TestParallelFailuresKeepLinesWhole(t *testing.T) {
	got := stderrOf(t, "", func() {
		apps := []*frank.App{appThatFails(t), appThatFails(t)}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range 200 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				apps[i%2].ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/orders/7", nil))
			}()
		}
		close(start)
		wg.Wait()
	})
	const line = "level=ERROR msg=handler_error method=GET route_pattern=/orders/{id} status=500"
	if strings.Replace(got, hintAttribute, "", 1) != strings.Repeat(line+"\n", 200) || !strings.Contains(got, hintAttribute) {
		t.Errorf("got %d lines and %d hints\n%s", strings.Count(got, "\n"), strings.Count(got, "hint="), got)
	}
}

func fullPipe(t *testing.T) *os.File {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = reader.Close(), writer.Close() })
	if err := writer.SetWriteDeadline(time.Time{}); err != nil {
		t.Skipf("can't fill a pipe here: %v", err)
	}
	for _, size := range []int{4096, 1} {
		for err = nil; err == nil; {
			_ = writer.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
			_, err = writer.Write(make([]byte, size))
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatal(err)
		}
	}
	return writer
}

func TestAStuckLineHoldsUpNothingElse(t *testing.T) {
	soon := func(t *testing.T, what string, run func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { defer close(done); run() }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Errorf("%s waits for the stuck line", what)
		}
	}
	build := func(t *testing.T, options ...frank.Option) *frank.App {
		t.Helper()
		app, err := frank.New(options...)
		if err == nil {
			err = errors.Join(
				app.Get("/fail", func(*frank.Ctx) error { return errors.New("broken") }),
				app.Get("/fine", ok, frank.Name("fine")),
				app.Build(),
			)
		}
		if err != nil {
			t.Error(err)
		}
		return app
	}
	var stderr io.Writer
	if os.Getenv("FRANK_TEST_CHILD") == "" {
		stderr = fullPipe(t)
	}
	runAlone(t, "", stderr, func() {
		stuckInWrite := func(want int) {
			stack := make([]byte, 1<<20)
			for range 1000 {
				if strings.Count(string(stack[:runtime.Stack(stack, true)]), "os.(*File).Write(") == want {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatalf("no %d requests are stuck in a write", want)
		}
		app, other := build(t), build(t)
		go app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/fail", nil))
		stuckInWrite(1)
		soon(t, "the same app", func() { answers(t, app, "/fine", 200, "ok") })
		soon(t, "another app", func() { answers(t, other, "/fine", 200, "ok") })
		soon(t, "an app with a logger", func() {
			var logs bytes.Buffer
			answers(t, build(t, frank.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))), "/fail", 500, internalError)
			if !strings.Contains(logs.String(), "handler_error") {
				t.Errorf("logger: %s", logs.String())
			}
		})
		soon(t, "building and reading an app", func() {
			path, pathErr := build(t).Path("fine", nil)
			routes, routesErr := app.Routes()
			if pathErr != nil || routesErr != nil || path != "/fine" || len(routes) != 2 {
				t.Errorf("path %q, %v; %d routes, %v", path, pathErr, len(routes), routesErr)
			}
		})
		var missing *frank.App
		go missing.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
		stuckInWrite(2)
		soon(t, "a nil app that was already reported", func() { answers(t, missing, "/", 500, unavailable) })
	})
}

func privateRequest(marker string) *http.Request {
	r := httptest.NewRequest("POST", "/in/items/"+marker+"?q="+marker, strings.NewReader("body="+marker))
	r.Header.Set("X-Private", marker)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func TestStderrHoldsNoPrivateText(t *testing.T) {
	const marker = "hunter2"
	failures := map[string]func(c *frank.Ctx) error{
		"error": func(c *frank.Ctx) error { return errors.New(c.Param("id") + c.Request.FormValue("body")) },
		"wrapped error": func(c *frank.Ctx) error {
			return fmt.Errorf("load %s: %w", marker, errors.Join(errors.New(marker), errors.New(c.Request.URL.String())))
		},
		"failure": func(*frank.Ctx) error {
			return fmt.Errorf("%s: %w", marker, &frank.Failure{Status: 502, Code: marker, Public: marker, Cause: errors.New(marker)})
		},
		"changed request": func(c *frank.Ctx) error {
			c.Request.Method, c.Request.Pattern = marker, marker
			return errors.New(marker)
		},
		"started response": func(c *frank.Ctx) error {
			_, err := io.WriteString(c.Response, marker)
			return errors.Join(err, errors.New(marker))
		},
		"error that panics": func(*frank.Ctx) error { return panickingError(marker) },
	}
	override := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			changed := r.Clone(r.Context())
			changed.Method = r.Header.Get("X-Private")
			next.ServeHTTP(w, changed)
		})
	}
	for name, handler := range failures {
		for _, shape := range []string{"plain", "mounted", "inside another"} {
			t.Run(name+" "+shape, func(t *testing.T) {
				pattern := "/items/{id}"
				if shape == "plain" {
					pattern = "/in/items/{id}"
				}
				got := stderrOf(t, "", func() {
					app, _ := frank.New()
					if err := errors.Join(app.Use(override), app.Post(pattern, handler), app.Build()); err != nil {
						t.Fatal(err)
					}
					var served http.Handler = app
					switch shape {
					case "mounted":
						mux := http.NewServeMux()
						mux.Handle("/in/", http.StripPrefix("/in", app))
						served = mux
					case "inside another":
						outer, _ := frank.New()
						if err := errors.Join(outer.Post("/in/{rest...}", func(c *frank.Ctx) error {
							http.StripPrefix("/in", app).ServeHTTP(c.Response, c.Request)
							return nil
						}), outer.Build()); err != nil {
							t.Fatal(err)
						}
						served = outer
					}
					served.ServeHTTP(httptest.NewRecorder(), privateRequest(marker))
				})
				status := "500"
				if name == "failure" {
					status = "502"
				}
				if want := "level=ERROR msg=handler_error method=POST route_pattern=" + pattern + " status=" + status + hintAttribute + "\n"; got != want {
					t.Errorf("got\n%swant\n%s", got, want)
				}
			})
		}
	}
}

type panickingError string

func (e panickingError) Error() string { panic(string(e)) }

type panicsWithItself struct{}

func (e panicsWithItself) Error() string { panic(e) }

type panicsWithStringer struct{}

func (panicsWithStringer) Error() string  { panic(panicsWithStringer{}) }
func (panicsWithStringer) String() string { panic("again") }

type nilError struct{ reason string }

func (e *nilError) Error() string { return e.reason }

type panickingUnwrap struct{}

func (panickingUnwrap) Error() string { return "outer" }
func (panickingUnwrap) Unwrap() error { panic("no cause") }

func TestDevelopmentShowsTheError(t *testing.T) {
	pages, err := view.New(template.Must(template.New("card").Parse("{{.Quote}}")))
	if err != nil {
		t.Fatal(err)
	}
	viewError := pages.Render(httptest.NewRecorder(), 200, "card", struct{ Cents int }{5})
	if viewError == nil {
		t.Fatal("no view error")
	}
	reason := errors.Unwrap(viewError)
	for errors.Unwrap(reason) != nil && strings.Contains(viewError.Error(), reason.Error()) {
		reason = errors.Unwrap(reason)
	}
	attributes := func(err, cause string) string {
		if cause != "" {
			return fmt.Sprintf(" error=%s cause=%s", err, cause)
		}
		return " error=" + err
	}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"plain", errors.New("open orders.db: no such file"), attributes(`"open orders.db: no such file"`, "")},
		{"wrapped with its text", fmt.Errorf("list: %w", errors.New("closed")), attributes(`"list: closed"`, "")},
		{"view", viewError, attributes(strconv.Quote(viewError.Error()), strconv.Quote(reason.Error()))},
		{"joined view", errors.Join(viewError, nil), attributes(strconv.Quote(viewError.Error()), strconv.Quote(reason.Error()))},
		{"line breaks and control characters", errors.New("a\nlevel=ERROR msg=forged\r\x1b[31m\u2028\xff"), attributes(`"a\nlevel=ERROR msg=forged\r\x1b[31m\u2028\xff"`, "")},
		{"panics", panickingError("boom"), attributes(`"%!v(PANIC=Error method: boom)"`, "")},
		{"typed nil", (*nilError)(nil), attributes("<nil>", "")},
		{"panics with itself", panicsWithItself{}, ""},
		{"panics with a value that panics", panicsWithStringer{}, ""},
		{"unwrap panics", &frank.Failure{Status: 500, Code: "x", Public: "x", Cause: panickingUnwrap{}}, attributes("outer", "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := stderrOf(t, "token", func() {
				var logs bytes.Buffer
				for _, options := range [][]frank.Option{nil, {frank.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))}, {frank.WithErrorHandler(func(*frank.Ctx, error) {})}} {
					app := oneRoute(t, func(*frank.Ctx) error { return tc.err }, options...)
					rr := httptest.NewRecorder()
					app.ServeHTTP(rr, httptest.NewRequest("GET", "/", nil))
					if body := rr.Body.String(); rr.Code != 500 || body != internalError && body != `{"code":"x","message":"x"}`+"\n" {
						t.Errorf("response: %d %q", rr.Code, body)
					}
				}
				if got := logs.String(); !strings.HasSuffix(got, "method=GET route_pattern=/{$}"+tc.want+"\n") || strings.Count(got, "\n") != 1 {
					t.Errorf("logger: %s\nwant suffix %s", got, tc.want)
				}
			})
			shown := tc.want
			if shown == "" {
				shown = hintAttribute
			}
			if want := "level=ERROR msg=handler_error method=GET route_pattern=/{$} status=500" + shown + "\n"; got != want {
				t.Errorf("got\n%swant\n%s", got, want)
			}
		})
	}
}

func TestDevelopmentKeepsClientErrorsOutOfStderr(t *testing.T) {
	got := stderrOf(t, "token", func() {
		answers(t, appThatFails(t), "/gone", 404, `{"code":"gone","message":"Gone"}`+"\n")
	})
	if got != "" {
		t.Errorf("stderr: %s", got)
	}
}

const unavailable = "Internal Server Error\n"

func TestServingBeforeBuildSaysWhy(t *testing.T) {
	const never = "level=ERROR msg=app_not_built reason=\"the app is not built; call Build and check its error before serving\"\n"
	twice := func(t *testing.T, app *frank.App) {
		t.Helper()
		answers(t, app, "/private-path", 500, unavailable)
		answers(t, app, "/private-path", 500, unavailable)
	}
	t.Run("never built", func(t *testing.T) {
		got := stderrOf(t, "", func() {
			for _, options := range [][]frank.Option{nil, {frank.WithErrorHandler(func(*frank.Ctx, error) {})}} {
				app, _ := frank.New(options...)
				twice(t, app)
			}
		})
		if want := never + never; got != want {
			t.Errorf("got\n%swant\n%s", got, want)
		}
	})
	t.Run("failed build", func(t *testing.T) {
		got := stderrOf(t, "", func() {
			app, _ := frank.New()
			_ = app.Get("/same", ok)
			_ = app.Get("/same", ok)
			if err := app.Build(); err == nil {
				t.Error("Build succeeded")
			}
			twice(t, app)
		})
		want := regexp.MustCompile(`^level=ERROR msg=app_not_built reason="frank build failed with 1 diagnostic:\\nfrank_test\.go:\d+: duplicate_route: change or remove route \\"GET /same\\", because it is already declared at frank_test\.go:\d+"\n$`)
		if !want.MatchString(got) {
			t.Errorf("got\n%s", got)
		}
	})
	t.Run("nil and zero", func(t *testing.T) {
		got := stderrOf(t, "", func() {
			twice(t, nil)
			twice(t, new(frank.App))
			twice(t, new(frank.App))
		})
		want := "level=ERROR msg=app_not_built reason=\"nil app; create one with frank.New and check its error\"\n" +
			"level=ERROR msg=app_not_built reason=\"zero-value app; create one with frank.New\"\n"
		if got != want {
			t.Errorf("got\n%swant\n%s", got, want)
		}
	})
	t.Run("with a logger", func(t *testing.T) {
		got := stderrOf(t, "", func() {
			var logs bytes.Buffer
			app, _ := frank.New(frank.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			twice(t, app)
			if got := logs.String(); !strings.HasSuffix(got, never) || strings.Count(got, "\n") != 1 {
				t.Errorf("logger: %s", got)
			}
		})
		if got != "" {
			t.Errorf("stderr: %s", got)
		}
	})
	t.Run("in parallel", func(t *testing.T) {
		got := stderrOf(t, "", func() {
			app, _ := frank.New()
			var wg sync.WaitGroup
			for range 50 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
				}()
			}
			wg.Wait()
		})
		if got != never {
			t.Errorf("got\n%s", got)
		}
	})
	t.Run("while Build runs", func(t *testing.T) {
		got := stderrOf(t, "", func() {
			app, _ := frank.New()
			if err := errors.Join(app.Use(func(next http.Handler) http.Handler {
				answers(t, app, "/", 500, unavailable)
				return next
			}), app.Get("/{$}", ok), app.Build()); err != nil {
				t.Fatal(err)
			}
			answers(t, app, "/", 200, "ok")
		})
		if got != "" {
			t.Errorf("stderr: %s", got)
		}
	})
}

func noInterface(action, writer, wanted string) string {
	return "feature not supported: can't " + action + ", because " + writer + " isn't an " + wanted + " and has no Unwrap() http.ResponseWriter; add Unwrap if the type is yours, or leave middleware that uses it off this route"
}

type hidingWriter struct{ http.ResponseWriter }

type nilUnwrapper struct{ http.ResponseWriter }

func (nilUnwrapper) Unwrap() http.ResponseWriter { return nil }

type refusingHijacker struct{ http.ResponseWriter }

func (refusingHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, http.ErrNotSupported
}

func writerMiddleware(wrap func(http.ResponseWriter) http.ResponseWriter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next.ServeHTTP(wrap(w), r) })
	}
}

func hiding(w http.ResponseWriter) http.ResponseWriter { return hidingWriter{w} }

func unwrapping(w http.ResponseWriter) http.ResponseWriter { return onlyUnwraps{w} }

const hijackHTTP2 = "feature not supported: can't hijack an HTTP/2 connection, with or without middleware; the client must use HTTP/1.1"

func TestRefusedFlushAndHijackSayWhatStoppedThem(t *testing.T) {
	plain := func(next http.Handler) http.Handler { return next }
	returnedNil := func(action string) string {
		return "feature not supported: can't " + action + ", because Unwrap on frank_test.nilUnwrapper returned nil; make it return the writer it wraps, or leave middleware that uses that type off this route"
	}
	refused := func(action, method, writer string) string {
		return "feature not supported: can't " + action + ", because " + method + " on " + writer + " refused; check that method and the writer it wraps, or leave middleware that uses that type off this route"
	}
	noFlush := func(writer string) string { return noInterface("flush", writer, "http.Flusher") }
	noHijack := func(writer string) string { return noInterface("hijack", writer, "http.Hijacker") }
	newRequest := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		})
	}
	timeout := func(next http.Handler) http.Handler { return http.TimeoutHandler(next, time.Minute, "") }
	for _, tc := range []struct {
		name          string
		http2         bool
		below, inside func(http.Handler) http.Handler
		flush, hijack string
	}{
		{"HTTP/1.1", false, plain, plain, "", ""},
		{"HTTP/2", true, plain, plain, "", hijackHTTP2},
		{"HTTP/2 behind a new request", true, plain, newRequest, "", hijackHTTP2},
		{"HTTP/2 behind a hiding writer", true, plain, writerMiddleware(hiding), noFlush("frank_test.hidingWriter"), hijackHTTP2},
		{"TimeoutHandler", false, timeout, plain, noFlush("*http.timeoutWriter"), noHijack("*http.timeoutWriter")},
		{"hiding writer in app.Use", false, plain, writerMiddleware(hiding), noFlush("frank_test.hidingWriter"), noHijack("frank_test.hidingWriter")},
		{"hiding writer around the app", false, writerMiddleware(hiding), writerMiddleware(unwrapping), noFlush("frank_test.hidingWriter"), noHijack("frank_test.hidingWriter")},
		{"unwrapping writer", false, writerMiddleware(unwrapping), writerMiddleware(unwrapping), "", ""},
		{"Unwrap returns nil", false, plain, writerMiddleware(func(w http.ResponseWriter) http.ResponseWriter { return nilUnwrapper{w} }), returnedNil("flush"), returnedNil("hijack")},
		{"mounted", false, mounted(t), plain, "", ""},
		{"mounted behind a hiding writer", false, func(next http.Handler) http.Handler { return writerMiddleware(hiding)(mounted(t)(next)) }, plain, noFlush("frank_test.hidingWriter"), noHijack("frank_test.hidingWriter")},
		{"mounted inside a hiding writer", false, mounted(t), writerMiddleware(hiding), noFlush("frank_test.hidingWriter"), noHijack("frank_test.hidingWriter")},
		{"mounted over HTTP/2", true, mounted(t), plain, "", hijackHTTP2},
		{"FlushError refuses", false, plain, writerMiddleware(func(w http.ResponseWriter) http.ResponseWriter { return refusingFlusher{w} }), refused("flush", "FlushError", "frank_test.refusingFlusher"), noHijack("frank_test.refusingFlusher")},
		{"Hijack refuses", false, plain, writerMiddleware(func(w http.ResponseWriter) http.ResponseWriter { return refusingHijacker{w} }), noFlush("frank_test.refusingHijacker"), refused("hijack", "Hijack", "frank_test.refusingHijacker")},
		{"Hijack refuses over HTTP/2", true, plain, writerMiddleware(func(w http.ResponseWriter) http.ResponseWriter { return refusingHijacker{w} }), noFlush("frank_test.refusingHijacker"), hijackHTTP2},
	} {
		for way, call := range map[string]struct {
			flush  func(http.ResponseWriter) error
			hijack func(http.ResponseWriter) (net.Conn, *bufio.ReadWriter, error)
		}{
			"direct": {
				func(w http.ResponseWriter) error { return w.(interface{ FlushError() error }).FlushError() },
				func(w http.ResponseWriter) (net.Conn, *bufio.ReadWriter, error) { return w.(http.Hijacker).Hijack() },
			},
			"controller": {
				func(w http.ResponseWriter) error { return http.NewResponseController(w).Flush() },
				func(w http.ResponseWriter) (net.Conn, *bufio.ReadWriter, error) {
					return http.NewResponseController(w).Hijack()
				},
			},
			"middleware around Frank's writer": {
				func(w http.ResponseWriter) error { return http.NewResponseController(onlyUnwraps{w}).Flush() },
				func(w http.ResponseWriter) (net.Conn, *bufio.ReadWriter, error) {
					return http.NewResponseController(onlyUnwraps{w}).Hijack()
				},
			},
		} {
			t.Run(tc.name+"/"+way, func(t *testing.T) {
				check := func(err error, want string) {
					t.Helper()
					if want == "" {
						if err != nil {
							t.Errorf("got %v, want no error", err)
						}
						return
					}
					if !errors.Is(err, http.ErrNotSupported) || err.Error() != want {
						t.Errorf("got  %v\nwant %s", err, want)
					}
				}
				app, err := frank.New()
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan struct{})
				if err := errors.Join(
					app.Use(tc.inside),
					app.Get("/{$}", func(c *frank.Ctx) error {
						defer close(done)
						check(call.flush(c.Response), tc.flush)
						conn, _, err := call.hijack(c.Response)
						check(err, tc.hijack)
						if conn != nil {
							return conn.Close()
						}
						return nil
					}),
					app.Build(),
				); err != nil {
					t.Fatal(err)
				}
				server := httptest.NewUnstartedServer(tc.below(app))
				if tc.http2 {
					server.EnableHTTP2 = true
					server.StartTLS()
				} else {
					server.Start()
				}
				defer server.Close()
				response, err := server.Client().Get(server.URL)
				<-done
				if err != nil {
					if tc.hijack != "" {
						t.Error(err)
					}
					return
				}
				if tc.http2 != (response.ProtoMajor == 2) {
					t.Errorf("served over %s", response.Proto)
				}
				if err := response.Body.Close(); err != nil {
					t.Error(err)
				}
			})
		}
	}
}

func TestRecorderAndErrorHandlerSayWhyTheyCannotHijack(t *testing.T) {
	const started = "feature not supported: can't flush, because the response started before the error handler ran; for an error handler to answer, the handler must not write, flush or hijack before it returns the error"
	var flushErr, hijackErr error
	inner := oneRoute(t, func(c *frank.Ctx) error {
		flushErr = http.NewResponseController(c.Response).Flush()
		_, _, hijackErr = http.NewResponseController(c.Response).Hijack()
		return nil
	})
	check := func(flush, hijack string) {
		t.Helper()
		if flush == "" && flushErr != nil || flush != "" && (!errors.Is(flushErr, http.ErrNotSupported) || flushErr.Error() != flush) {
			t.Errorf("got  %v\nwant %s", flushErr, flush)
		}
		if !errors.Is(hijackErr, http.ErrNotSupported) || hijackErr.Error() != hijack {
			t.Errorf("got  %v\nwant %s", hijackErr, hijack)
		}
	}
	serve := func(h http.Handler) {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}
	serve(inner)
	check("", "feature not supported: can't hijack, because *httptest.ResponseRecorder has no connection; in a test, use httptest.NewServer; otherwise, leave middleware that uses a recorder off this route")

	serve(oneRoute(t, func(c *frank.Ctx) error {
		if _, err := io.WriteString(c.Response, "part"); err != nil {
			t.Error(err)
		}
		return errPrivate
	}, frank.WithErrorHandler(func(c *frank.Ctx, _ error) { inner.ServeHTTP(c.Response, c.Request) })))
	check(started, strings.Replace(started, "flush", "hijack", 1))
}

func TestRequestDuringAFailingBuildKeepsTheReason(t *testing.T) {
	var logs bytes.Buffer
	app, err := frank.New(frank.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(app.Get("/same", ok), app.Get("/same", ok), app.Use(func(next http.Handler) http.Handler {
		answers(t, app, "/same", 500, unavailable)
		return next
	})); err != nil {
		t.Fatal(err)
	}
	if err := app.Build(); err == nil {
		t.Fatal("Build succeeded")
	}
	if logs.Len() != 0 {
		t.Errorf("logged during Build: %s", logs.String())
	}
	answers(t, app, "/same", 500, unavailable)
	if got := logs.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "duplicate_route") {
		t.Errorf("logged after Build: %s", got)
	}
}

func TestStrayPercentSignSaysWhatToWrite(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/api")
	if err != nil {
		t.Fatal(err)
	}
	prefix := func(prefix string) error {
		_, err := app.Group(prefix)
		return err
	}
	const (
		stray    = " has a percent sign without two hex digits after it; write a percent sign as %25, such as "
		wildcard = " has a malformed wildcard; use a whole segment such as {id}, or {path...} or {$} at the end, and name each one with a different Go identifier"
	)
	for _, tc := range []struct {
		err  error
		want string
	}{
		{app.Get("/100%", ok), `pattern "/100%"` + stray + `"/100%25"`},
		{group.Get("/100%", ok), `pattern "/100%"` + stray + `"/100%25"`},
		{app.Get("/%%20/{id}/%zz/", ok), `pattern "/%%20/{id}/%zz/"` + stray + `"/%25%20/{id}/%25zz/"`},
		{app.Get("/a//100%", ok), `pattern "/a//100%"` + stray + `"/a/100%25"`},
		{app.Get("/100%/../a", ok), `pattern "/100%/../a" must be a clean path, such as "/a"`},
		{app.Get("/{user-id}/100%", ok), `pattern "/{user-id}/100%"` + wildcard},
		{app.Get("/{100%}", ok), `pattern "/{100%}"` + wildcard},
		{app.Get("100%", ok), `pattern "100%" must begin with a slash`},
		{app.Get("/100%?a", ok), `pattern "/100%?a" must be a path without a query or a fragment`},
		{app.Get("/100% ad", ok), `pattern "/100% ad" has white space, U+0020; remove it, or write a space as %20; write a percent sign as %25`},
		{app.Get("100% ad", ok), `pattern "100% ad" must be only a path that begins with a slash, without a method or white space; write a percent sign as %25`},
		{app.Get("GET /100%", ok), `pattern "GET /100%" must not include a method, and pattern "/100%"` + stray + `"/100%25"`},
		{group.Get("GET /100%", ok), `pattern "GET /100%" must not include a method, and pattern "/100%"` + stray + `"/100%25"`},
		{prefix("/100%"), `group prefix "/100%"` + stray + `"/100%25"`},
		{prefix("100%/"), `group prefix "100%/"` + stray + `"/100%25"`},
		{prefix("/100%/../a"), `group prefix "/100%/../a" must be a clean path that begins with a slash and doesn't end with one, such as "/a"`},
		{prefix("/100% ad"), `group prefix "/100% ad" has white space, U+0020; remove it, or write a space as %20; write a percent sign as %25`},
	} {
		var declaration *frank.DiagnosticError
		if !errors.As(tc.err, &declaration) {
			t.Errorf("got %v, want a DiagnosticError", tc.err)
			continue
		}
		if got := declaration.Diagnostic.Message; got != tc.want {
			t.Errorf("got  %s\nwant %s", got, tc.want)
		}
	}
}

func TestEveryEscapeAnswersItsOwnLink(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/100%25")
	if err != nil {
		t.Fatal(err)
	}
	for b := range 256 {
		upper, lower := fmt.Sprintf("/u%%%02X", b), fmt.Sprintf("/l%%%02x", b)
		if err := errors.Join(app.Get(upper, ok, frank.Name(upper)), group.Get(lower, ok, frank.Name(lower))); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	routes, err := app.Routes()
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range routes {
		link, err := app.Path(route.Name, nil)
		if err != nil || link != route.Pattern {
			t.Errorf("Path(%q) = %q, %v", route.Name, link, err)
			continue
		}
		answers(t, app, link, 200, "ok")
	}
}

func follow(text, message string, alternative int) string {
	strays := regexp.MustCompile(`%([0-9A-Fa-f]{2})?`)
	unescaped := func(s string) string {
		if !strings.Contains(message, "write a percent sign as %25") {
			return s
		}
		return strays.ReplaceAllStringFunc(s, func(found string) string {
			if found == "%" {
				return "%25"
			}
			return found
		})
	}
	if _, suggestion, ok := strings.Cut(message, `, such as "`); ok {
		suggested, err := strconv.QuotedPrefix(`"` + suggestion)
		if err != nil {
			return ""
		}
		text, _ = strconv.Unquote(suggested)
		return text
	}
	switch {
	case strings.Contains(message, "must not include a method"):
		return strings.TrimLeft(text[strings.Index(text, " "):], " ")
	case strings.Contains(message, "without a method or white space"):
		return "/" + strings.ReplaceAll(strings.TrimLeft(unescaped(text), " "), " ", "")
	case strings.Contains(message, "has white space"):
		return strings.ReplaceAll(unescaped(text), " ", []string{"", "%20"}[alternative])
	case strings.Contains(message, "must begin with a slash"):
		return "/" + text
	case strings.Contains(message, "without a query"):
		return text[:strings.IndexAny(text, "?#")]
	case strings.Contains(message, "must not have a wildcard"):
		return regexp.MustCompile(`\{[^/]*\}?|\}`).ReplaceAllString(text, "x")
	case strings.Contains(message, "at the root"):
		return "/api"
	case strings.Contains(message, "malformed wildcard"):
		segments := strings.Split(text, "/")
		for i, segment := range segments {
			if strings.ContainsAny(segment, "{}") {
				segments[i] = fmt.Sprintf("{w%d}", i)
			}
		}
		return strings.Join(segments, "/")
	}
	return ""
}

func TestFollowingEachMessageReachesAWorkingPattern(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/api")
	if err != nil {
		t.Fatal(err)
	}
	declares := map[string]func(string) error{
		"pattern":         func(text string) error { return app.Get(text, ok) },
		"grouped pattern": func(text string) error { return group.Get(text, ok) },
		"prefix": func(text string) error {
			_, err := app.Group(text)
			return err
		},
	}
	check := func(text string) {
		for kind, declare := range declares {
			for alternative := range 2 {
				steps := []string{}
				current, suggested := text, false
				for {
					err := declare(current)
					if err == nil {
						break
					}
					steps = append(steps, err.Error())
					if suggested || len(steps) > 6 {
						t.Errorf("%s %q isn't fixed by its messages:\n%s", kind, text, strings.Join(steps, "\n"))
						break
					}
					suggested = strings.Contains(err.Error(), `, such as "`)
					current = follow(current, err.Error(), alternative)
				}
			}
		}
	}
	parts := []string{"/", "%", "%2", "%25", "a", " ", "?", "{a}", "{b%}", "..", "GET "}
	texts := []string{""}
	for range 3 {
		var longer []string
		for _, text := range texts {
			for _, part := range parts {
				longer = append(longer, text+part)
			}
		}
		for _, text := range longer {
			if strings.Contains(text, "%") && !t.Failed() {
				check(text)
			}
		}
		texts = longer
	}
}

func TestNilArgumentsSayWhatToPass(t *testing.T) {
	message := func(options ...frank.Option) string {
		t.Helper()
		_, err := frank.New(options...)
		return stateError(t, err, frank.StateInvalid)
	}
	if got, want := message(nil), "app option must not be nil; pass one such as frank.WithLogger(logger), or leave it out"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got, want := message(frank.WithLogger(nil)), "logger must not be nil; pass one such as slog.Default(), or leave out WithLogger"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	const advice = " returned as an error; return a plain nil instead"
	for _, err := range []error{(*frank.StateError)(nil), (*frank.DiagnosticError)(nil), (*frank.BuildError)(nil)} {
		if got, want := err.Error(), fmt.Sprintf("nil %T", err)+advice; got != want {
			t.Errorf("%T: %s", err, got)
		}
	}
}

func TestSuggestedCleanPatternIsAccepted(t *testing.T) {
	const wildcard = " has a malformed wildcard; use a whole segment such as {id}, or {path...} or {$} at the end, and name each one with a different Go identifier"
	for pattern, want := range map[string]string{
		"/{1}//": `pattern "/{1}//"` + wildcard,
		"/{a}//": `pattern "/{a}//" must be a clean path, such as "/{a}/"`,
	} {
		app, err := frank.New()
		if err != nil {
			t.Fatal(err)
		}
		var declaration *frank.DiagnosticError
		if err := app.Get(pattern, ok); !errors.As(err, &declaration) || declaration.Diagnostic.Message != want {
			t.Errorf("got  %v\nwant %s", err, want)
		}
	}
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/api")
	if err != nil {
		t.Fatal(err)
	}
	var declaration *frank.DiagnosticError
	const want = `pattern "//x" in group "/api" must be a clean path, such as "/x"`
	if err := group.Get("//x", ok); !errors.As(err, &declaration) || declaration.Diagnostic.Message != want {
		t.Errorf("got  %v\nwant %s", err, want)
	}
}

func TestServingAfterBuildPanickedSaysNotBuilt(t *testing.T) {
	var logs bytes.Buffer
	app, err := frank.New(frank.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Get("/", ok, frank.RouteMiddleware(func(http.Handler) http.Handler { panic("broken") })); err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Build didn't panic")
			}
		}()
		_ = app.Build()
	}()
	answers(t, app, "/", 500, unavailable)
	if want := "reason=\"the app is not built; call Build and check its error before serving\"\n"; !strings.HasSuffix(logs.String(), want) {
		t.Errorf("got  %swant %s", logs.String(), want)
	}
}

func TestWhichFailuresAreKnown(t *testing.T) {
	for _, tc := range []struct {
		status       int
		code, public string
		known        bool
	}{
		{400, "c", "p", true}, {599, "c", "p", true},
		{399, "c", "p", false}, {600, "c", "p", false}, {302, "c", "p", false}, {0, "c", "p", false},
		{404, "", "p", false}, {404, "c", "", false},
	} {
		t.Run(fmt.Sprintf("%d %q %q", tc.status, tc.code, tc.public), func(t *testing.T) {
			var logs bytes.Buffer
			app := oneRoute(t, func(*frank.Ctx) error {
				return &frank.Failure{Status: tc.status, Code: tc.code, Public: tc.public, Cause: errPrivate}
			}, frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
			status, class, body := 500, "unknown", unknownBody
			if tc.known {
				status, class, body = tc.status, "known", "{\"code\":\"c\",\"message\":\"p\"}\n"
			}
			recorder := httptest.NewRecorder()
			app.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
			if recorder.Code != status || recorder.Body.String() != body {
				t.Errorf("got %d %q, want %d %q", recorder.Code, recorder.Body, status, body)
			}
			if got := events(t, &logs); len(got) != 1 || got[0]["class"] != class || got[0]["status"] != float64(status) {
				t.Errorf("events = %v, want one %s with status %d", got, class, status)
			}
		})
	}
}

func TestHandlerPanicsPassThrough(t *testing.T) {
	for _, value := range []any{http.ErrAbortHandler, errPrivate, "boom"} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			var logs bytes.Buffer
			app := oneRoute(t, func(*frank.Ctx) error { panic(value) },
				frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
				frank.WithErrorHandler(func(*frank.Ctx, error) { t.Error("the error handler ran") }))
			recorder := httptest.NewRecorder()
			func() {
				defer func() {
					if got := recover(); got != value {
						t.Errorf("recovered %v, want %v", got, value)
					}
				}()
				app.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
			}()
			if logs.Len() != 0 || recorder.Body.Len() != 0 || len(recorder.Header()) != 0 {
				t.Errorf("logs %q, headers %v, body %q; want none", &logs, recorder.Header(), recorder.Body)
			}
		})
	}
}

type failingHijacker struct{ http.ResponseWriter }

func (failingHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) { return nil, nil, errPrivate }

func TestFailedHijackDoesNotStartResponse(t *testing.T) {
	hijack := func(c *frank.Ctx) error {
		_, _, err := http.NewResponseController(c.Response).Hijack()
		if !errors.Is(err, errPrivate) {
			t.Errorf("Hijack = %v, want the writer's error", err)
		}
		return err
	}
	for name, tc := range map[string]struct {
		app    *frank.App
		status int
		body   string
	}{
		"default":       {oneRoute(t, hijack), http.StatusInternalServerError, unknownBody},
		"error handler": {oneRoute(t, hijack, frank.WithErrorHandler(sorryHandler)), http.StatusServiceUnavailable, sorryPage},
	} {
		recorder := httptest.NewRecorder()
		tc.app.ServeHTTP(failingHijacker{recorder}, httptest.NewRequest(http.MethodGet, "/", nil))
		if recorder.Code != tc.status || recorder.Body.String() != tc.body {
			t.Errorf("%s: got %d %q, want %d %q", name, recorder.Code, recorder.Body, tc.status, tc.body)
		}
	}
}

func TestResponseReachesTheServer(t *testing.T) {
	app := oneRoute(t, func(c *frank.Ctx) error {
		control := http.NewResponseController(c.Response)
		if err := errors.Join(control.SetReadDeadline(time.Time{}), control.SetWriteDeadline(time.Time{})); err != nil {
			t.Errorf("deadlines: %v", err)
		}
		c.Response.WriteHeader(http.StatusCreated)
		_, err := io.WriteString(c.Response, c.Request.Pattern)
		return err
	})
	want := "HTTP/1.1 201 Created\r\nDate: X\r\nContent-Length: 8\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\n\r\nGET /{$}"
	if got := rawResponse(t, app, http.MethodGet, "/"); got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
	app = oneRoute(t, func(c *frank.Ctx) error {
		if n, err := io.WriteString(c.Response, "lost"); n != 0 || !errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("Write = %d, %v; want the writer's own result", n, err)
		}
		return nil
	})
	app.ServeHTTP(&failedResponse{header: http.Header{}}, httptest.NewRequest(http.MethodGet, "/", nil))
}

func TestFailuresStayOutOfGosSharedLogger(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	oneRoute(t, func(*frank.Ctx) error { return errPrivate }).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if logs.Len() != 0 {
		t.Errorf("logged %q through the log package", &logs)
	}
}

func TestAppOptionErrors(t *testing.T) {
	refuse := func(*frank.App) error { return errPrivate }
	for name, option := range map[string]frank.Option{"nil option": nil, "nil logger": frank.WithLogger(nil), "failing option": refuse} {
		app, err := frank.New(option)
		if app != nil || (code(err) != "invalid_state" && !errors.Is(err, errPrivate)) {
			t.Errorf("%s: New = %v, %v; want an error", name, app, err)
		}
	}
}

func TestEmptyWriteStartsResponse(t *testing.T) {
	app := oneRoute(t, func(c *frank.Ctx) error {
		_, err := c.Response.Write(nil)
		return errors.Join(err, errPrivate)
	}, frank.WithErrorHandler(sorryHandler))
	const want = "HTTP/1.1 200 OK\r\nDate: X\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
	if got := rawResponse(t, app, http.MethodGet, "/"); got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}
