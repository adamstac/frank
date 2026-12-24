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
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

func ExampleWithErrorHandler() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))
	page := template.Must(template.New("error").Parse("<h1>{{.}}</h1>\n"))
	app, err := frank.New(frank.WithErrorHandler(func(c *frank.Ctx, err error) {
		logger.ErrorContext(c.Request.Context(), "request failed", "error", err)
		status, message := http.StatusInternalServerError, "Something went wrong"
		var failure *frank.Failure
		if errors.As(err, &failure) && failure.Status >= 400 && failure.Status <= 599 {
			status, message = failure.Status, failure.Public
		}
		c.Response.Header().Set("Content-Type", "text/html; charset=utf-8")
		c.Response.WriteHeader(status)
		if err := page.Execute(c.Response, message); err != nil {
			logger.ErrorContext(c.Request.Context(), "error page not sent", "error", err)
		}
	}))
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := errors.Join(
		app.Get("/songs", func(*frank.Ctx) error { return errors.New("open songs.db: disk full") }),
		app.Get("/songs/{id}", func(*frank.Ctx) error {
			return &frank.Failure{Status: http.StatusNotFound, Code: "no_song", Public: "No such song"}
		}),
		app.Build(),
	); err != nil {
		fmt.Println(err)
		return
	}
	for _, path := range []string{"/songs", "/songs/7"} {
		recorder := httptest.NewRecorder()
		app.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		fmt.Print(recorder.Code, " ", recorder.Body)
	}

	// Output:
	// level=ERROR msg="request failed" error="open songs.db: disk full"
	// 500 <h1>Something went wrong</h1>
	// level=ERROR msg="request failed" error="No such song"
	// 404 <h1>No such song</h1>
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
			if got, want := rawResponse(t, tc.wrap(oneRoute(t, tc.handler)), http.MethodGet, "/"), tc.prefix+emptyOK; got != want {
				t.Errorf("got %q\nwant %q", got, want)
			}
		})
	}
	t.Run("body headers", func(t *testing.T) {
		app := oneRoute(t, func(c *frank.Ctx) error {
			c.Response.Header().Set("Content-Encoding", "gzip")
			return errPrivate
		})
		want := strings.Replace(unknownHead, "Content-Type", "Content-Encoding: gzip\r\nContent-Type", 1) + unknownBody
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

			if got != http.ErrNotSupported {
				t.Errorf("Flush = %v, want http.ErrNotSupported itself", got)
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
	if app != nil || !errors.As(err, &state) || state.Code != string(frank.StateInvalid) || state.Message != "error handler must not be nil" {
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
		at(2) + `: duplicate_name: route name "song" is already used at ` + at(1) + "\n" +
		at(2) + `: route_conflict: route "GET /{y}" conflicts with another pattern` + "\n" +
		at(3) + `: duplicate_route: route "GET /{x}" is already declared at ` + at(1) + "\n" +
		at(4) + `: nil_handler: handler for route "POST /{x}" must not be nil`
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
				want += fmt.Sprintf("\nfrank_test.go:%d: invalid_pattern: pattern \"bad\\n%d\" must be a path-only ServeMux pattern", build.Diagnostics[0].Source.Line, i)
			}
			if got := err.Error(); got != want+tc.tail {
				t.Fatalf("got:\n%s\nwant:\n%s", got, want+tc.tail)
			}
		})
	}
	if got := (&frank.BuildError{}).Error(); got != "frank build failed" {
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
		{app.Get("/x", nil), `nil_handler: handler for route "GET /x" must not be nil`},
		{group.Get("/x", nil), `nil_handler: handler for route "GET /api/x" must not be nil`},
		{app.Handle("BAD METHOD", "/x", ok), `invalid_method: method "BAD METHOD" for pattern "/x" must be an RFC 9110 token`},
		{app.Get("bad", ok), `invalid_pattern: pattern "bad" must be a path-only ServeMux pattern`},
		{group.Get("/{", ok), `invalid_pattern: pattern "/api/{" must be a path-only ServeMux pattern`},
		{group.Get("items", ok), `invalid_pattern: pattern "items" in group "/api" must begin with a slash`},
		{app.Get("/x", ok, frank.RouteMiddleware(nil)), `nil_middleware: middleware for route "GET /x" must not be nil`},
		{app.Get("/x", ok, nil), `invalid_state: option for route "GET /x" must not be nil`},
		{app.Use(nil), `nil_middleware: app middleware must not be nil`},
		{group.Use(nil), `nil_middleware: middleware for group "/api" must not be nil`},
		{groupError("/api/"), `invalid_group_prefix: group prefix "/api/" must be a static path without trailing slash`},
		{groupError("/new", frank.GroupMiddleware(nil)), `nil_middleware: middleware for group "/new" must not be nil`},
		{groupError("/new", nil), `invalid_state: option for group "/new" must not be nil`},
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
