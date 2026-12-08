package frank_test

import (
	"bufio"
	"bytes"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"frankgo.dev/frank"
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
