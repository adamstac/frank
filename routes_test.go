package frank_test

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"frankgo.dev/frank"
)

func newApp(t *testing.T, options ...frank.Option) *frank.App {
	t.Helper()
	app, err := frank.New(options...)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func newGroup(t *testing.T, app *frank.App, prefix string, options ...frank.GroupOption) *frank.Group {
	t.Helper()
	group, err := app.Group(prefix, options...)
	if err != nil {
		t.Fatal(err)
	}
	return group
}

func do(app http.Handler, method, path string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	app.ServeHTTP(recorder, httptest.NewRequest(method, path, nil))
	return recorder
}

func hasCode(err error, want string) bool { return code(err) == want && (err == nil) == (want == "") }

func buildCodes(err error) []string {
	var codes []string
	var build *frank.BuildError
	if errors.As(err, &build) {
		for _, d := range build.Diagnostics {
			codes = append(codes, d.Code)
		}
	}
	return codes
}

func pass(next http.Handler) http.Handler { return next }

func line() int {
	_, _, n, _ := runtime.Caller(1)
	return n
}

var routeCalls = []struct {
	name, route string
	declare     func(*frank.App, *frank.Group, frank.Handler) (int, error)
}{
	{"App.Get", "GET /x", func(a *frank.App, _ *frank.Group, h frank.Handler) (int, error) { return line(), a.Get("/x", h) }},
	{"App.Post", "POST /x", func(a *frank.App, _ *frank.Group, h frank.Handler) (int, error) { return line(), a.Post("/x", h) }},
	{"App.Put", "PUT /x", func(a *frank.App, _ *frank.Group, h frank.Handler) (int, error) { return line(), a.Put("/x", h) }},
	{"App.Patch", "PATCH /x", func(a *frank.App, _ *frank.Group, h frank.Handler) (int, error) { return line(), a.Patch("/x", h) }},
	{"App.Delete", "DELETE /x", func(a *frank.App, _ *frank.Group, h frank.Handler) (int, error) { return line(), a.Delete("/x", h) }},
	{"App.Handle", "get /x", func(a *frank.App, _ *frank.Group, h frank.Handler) (int, error) {
		return line(), a.Handle("get", "/x", h)
	}},
	{"Group.Get", "GET /g/x", func(_ *frank.App, g *frank.Group, h frank.Handler) (int, error) { return line(), g.Get("/x", h) }},
	{"Group.Post", "POST /g/x", func(_ *frank.App, g *frank.Group, h frank.Handler) (int, error) { return line(), g.Post("/x", h) }},
	{"Group.Put", "PUT /g/x", func(_ *frank.App, g *frank.Group, h frank.Handler) (int, error) { return line(), g.Put("/x", h) }},
	{"Group.Patch", "PATCH /g/x", func(_ *frank.App, g *frank.Group, h frank.Handler) (int, error) { return line(), g.Patch("/x", h) }},
	{"Group.Delete", "DELETE /g/x", func(_ *frank.App, g *frank.Group, h frank.Handler) (int, error) { return line(), g.Delete("/x", h) }},
	{"Group.Handle", "get /g/x", func(_ *frank.App, g *frank.Group, h frank.Handler) (int, error) {
		return line(), g.Handle("get", "/x", h)
	}},
}

func TestRouteCalls(t *testing.T) {
	app := newApp(t)
	group := newGroup(t, app, "/g")
	lines := map[string]int{}
	for _, call := range routeCalls {
		n, err := call.declare(app, group, func(c *frank.Ctx) error {
			_, err := io.WriteString(c.Response, call.name)
			return err
		})
		if err != nil {
			t.Fatalf("%s: %v", call.name, err)
		}
		lines[call.route] = n
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	for _, call := range routeCalls {
		method, path, _ := strings.Cut(call.route, " ")
		if got := do(app, method, path).Body.String(); got != call.name {
			t.Errorf("%s ran %q, want %q", call.route, got, call.name)
		}
	}
	routes, err := app.Routes()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, route := range routes {
		key := route.Method + " " + route.Pattern
		got = append(got, key)
		if filepath.Base(route.Source.File) != "routes_test.go" || route.Source.Line != lines[key] {
			t.Errorf("%s has source %v, want line %d", key, route.Source, lines[key])
		}
	}
	if want := []string{
		"DELETE /g/x", "GET /g/x", "PATCH /g/x", "POST /g/x", "PUT /g/x", "get /g/x",
		"DELETE /x", "GET /x", "PATCH /x", "POST /x", "PUT /x", "get /x",
	}; !slices.Equal(got, want) {
		t.Errorf("Routes = %v, want %v", got, want)
	}
	slices.SortFunc(routes, func(a, b frank.Route) int { return a.Order - b.Order })
	for i, route := range routes {
		if got, want := route.Method+" "+route.Pattern, routeCalls[i].route; got != want {
			t.Errorf("declaration %d = %s, want %s", i, got, want)
		}
	}
}

func TestRefusedDeclarations(t *testing.T) {
	type refusal struct {
		name, code string
		declare    func(*frank.App, *frank.Group) (int, error)
	}
	refusals := []refusal{
		{"App.Use", "nil_middleware", func(a *frank.App, _ *frank.Group) (int, error) { return line(), a.Use(pass, nil) }},
		{"Group.Use", "nil_middleware", func(_ *frank.App, g *frank.Group) (int, error) { return line(), g.Use(pass, nil) }},
		{"RouteMiddleware", "nil_middleware", func(_ *frank.App, g *frank.Group) (int, error) {
			return line(), g.Get("/x", ok, frank.RouteMiddleware(pass, nil))
		}},
		{"nil route option", "invalid_state", func(_ *frank.App, g *frank.Group) (int, error) { return line(), g.Get("/x", ok, nil) }},
	}
	for _, call := range routeCalls {
		refusals = append(refusals, refusal{call.name, "nil_handler", func(a *frank.App, g *frank.Group) (int, error) { return call.declare(a, g, nil) }})
	}
	for _, group := range []struct {
		name, code, prefix string
		option             frank.GroupOption
	}{
		{"group prefix", "invalid_group_prefix", "x", frank.NamePrefix("x.")},
		{"GroupMiddleware", "nil_middleware", "/x", frank.GroupMiddleware(pass, nil)},
		{"nil group option", "invalid_state", "/x", nil},
	} {
		refusals = append(refusals, refusal{group.name, group.code, func(a *frank.App, _ *frank.Group) (int, error) {
			_, err := a.Group(group.prefix, group.option)
			return line() - 1, err
		}})
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			app := newApp(t)
			n, err := tc.declare(app, newGroup(t, app, "/g"))
			var refused *frank.DiagnosticError
			if !errors.As(err, &refused) || refused.Diagnostic.Code != tc.code {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
			if source := refused.Diagnostic.Source; filepath.Base(source.File) != "routes_test.go" || source.Line != n {
				t.Errorf("source = %v, want line %d", source, n)
			}
			if err := app.Get("/fine", ok); err != nil {
				t.Fatal(err)
			}
			if got := buildCodes(app.Build()); !slices.Equal(got, []string{tc.code}) {
				t.Errorf("Build reported %v, want %s", got, tc.code)
			}
		})
	}
}

func TestCallsInTheWrongState(t *testing.T) {
	type call struct {
		name, unbuilt, built string
		run                  func(*frank.App, *frank.Group) error
	}
	calls := []call{
		{"App.Use", "", "graph_frozen", func(a *frank.App, _ *frank.Group) error { return a.Use(pass) }},
		{"App.Group", "", "graph_frozen", func(a *frank.App, _ *frank.Group) error { _, err := a.Group("/new"); return err }},
		{"Group.Use", "", "graph_frozen", func(_ *frank.App, g *frank.Group) error { return g.Use(pass) }},
		{"App.Build", "", "", func(a *frank.App, _ *frank.Group) error { return a.Build() }},
		{"App.Routes", "graph_unbuilt", "", func(a *frank.App, _ *frank.Group) error { _, err := a.Routes(); return err }},
		{"App.Path", "graph_unbuilt", "", func(a *frank.App, _ *frank.Group) error { _, err := a.Path("home", nil); return err }},
	}
	for _, route := range routeCalls {
		calls = append(calls, call{route.name, "", "graph_frozen", func(a *frank.App, g *frank.Group) error {
			_, err := route.declare(a, g, ok)
			return err
		}})
	}
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			app := newApp(t)
			group := newGroup(t, app, "/g")
			if err := app.Get("/", ok, frank.Name("home")); err != nil {
				t.Fatal(err)
			}
			unbuilt := newApp(t)
			for _, state := range []struct {
				name, want string
				app        *frank.App
				group      *frank.Group
			}{
				{"nil", "invalid_state", nil, nil},
				{"zero value", "invalid_state", new(frank.App), new(frank.Group)},
				{"unbuilt", tc.unbuilt, unbuilt, newGroup(t, unbuilt, "/g")},
			} {
				if err := tc.run(state.app, state.group); !hasCode(err, state.want) {
					t.Errorf("%s: %v, want %q", state.name, err, state.want)
				}
			}
			if err := app.Build(); err != nil {
				t.Fatal(err)
			}
			if err := tc.run(app, group); !hasCode(err, tc.built) {
				t.Errorf("built: %v, want %q", err, tc.built)
			}
			if routes, err := app.Routes(); err != nil || len(routes) != 1 || len(app.Diagnostics()) != 0 {
				t.Errorf("the graph changed: %v, %v, %v", routes, err, app.Diagnostics())
			}
		})
	}
}

func building(t *testing.T, app *frank.App, inGoroutine bool, call func()) error {
	t.Helper()
	during := frank.RouteMiddleware(func(next http.Handler) http.Handler {
		if inGoroutine {
			var group sync.WaitGroup
			group.Go(call)
			group.Wait()
		} else {
			call()
		}
		return next
	})
	if err := errors.Join(app.Get("/one", ok, during, frank.Name("one")), app.Get("/two", ok, during)); err != nil {
		t.Fatal(err)
	}
	return inTime(t, app.Build)
}

func inTime(t *testing.T, run func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run() }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting after 5 seconds")
		return nil
	}
}

func where(inGoroutine bool) string {
	if inGoroutine {
		return "in a goroutine"
	}
	return "direct"
}

func TestDeclarationsWhileBuildRuns(t *testing.T) {
	type call struct {
		name, declared string
		declare        func(*frank.App, *frank.Group) (int, error)
	}
	calls := []call{
		{"App.Use", "app middleware", func(a *frank.App, _ *frank.Group) (int, error) { return line(), a.Use(pass) }},
		{"App.Group", `group "/new"`, func(a *frank.App, _ *frank.Group) (int, error) {
			group, err := a.Group("/new")
			if group != nil {
				err = errors.New("got a group")
			}
			return line() - 4, err
		}},
		{"Group.Use", `middleware for group "/g"`, func(_ *frank.App, g *frank.Group) (int, error) { return line(), g.Use(pass) }},
		{"WithLogger", "options", func(a *frank.App, _ *frank.Group) (int, error) { return line(), frank.WithLogger(slog.Default())(a) }},
		{"WithErrorHandler", "options", func(a *frank.App, _ *frank.Group) (int, error) {
			return line(), frank.WithErrorHandler(func(*frank.Ctx, error) {})(a)
		}},
	}
	for _, route := range routeCalls {
		calls = append(calls, call{route.name, "route " + strconv.Quote(route.route), func(a *frank.App, g *frank.Group) (int, error) {
			return route.declare(a, g, ok)
		}})
	}
	for _, tc := range calls {
		for _, inGoroutine := range []bool{false, true} {
			t.Run(tc.name+" "+where(inGoroutine), func(t *testing.T) {
				t.Parallel()
				app := newApp(t)
				group := newGroup(t, app, "/g")
				var want []frank.Diagnostic
				err := building(t, app, inGoroutine, func() {
					n, err := tc.declare(app, group)
					var refused *frank.DiagnosticError
					if !errors.As(err, &refused) {
						t.Errorf("got %v, want a DiagnosticError", err)
						return
					}
					got := refused.Diagnostic
					message := "cannot add " + tc.declared + " while Build is running; do that before calling Build, not inside middleware"
					if got.Code != "invalid_state" || got.Message != message {
						t.Errorf("got  %v\nwant %s", err, message)
					}
					if filepath.Base(got.Source.File) != "routes_test.go" || got.Source.Line != n {
						t.Errorf("source = %v, want line %d", got.Source, n)
					}
					want = []frank.Diagnostic{got}
					if during := app.Diagnostics(); !slices.Equal(during, want) {
						t.Errorf("Diagnostics during Build = %v, want %v", during, want)
					}
				})
				check := func(err error) {
					t.Helper()
					var failed *frank.BuildError
					if !errors.As(err, &failed) || !slices.Equal(failed.Diagnostics, want) || !slices.Equal(app.Diagnostics(), want) {
						t.Errorf("Build = %v, Diagnostics = %v, want %v", err, app.Diagnostics(), want)
					}
				}
				check(err)
				check(app.Build())

				if err := app.Get("/three", ok); err != nil {
					t.Fatal(err)
				}
				check(app.Build())
			})
		}
	}
}

func TestReadsWhileBuildRuns(t *testing.T) {
	const running = "graph_unbuilt: Build is already running; call it once, not inside middleware, and check the error of that call"
	for name, read := range map[string]func(*testing.T, *frank.App){
		"Build": func(t *testing.T, app *frank.App) {
			if err := app.Build(); err == nil || err.Error() != running {
				t.Errorf("got  %v\nwant %s", err, running)
			}
		},
		"Diagnostics": func(t *testing.T, app *frank.App) {
			if got := app.Diagnostics(); len(got) != 0 {
				t.Errorf("Diagnostics = %v", got)
			}
		},
		"Routes": func(t *testing.T, app *frank.App) {
			if _, err := app.Routes(); !hasCode(err, "graph_unbuilt") {
				t.Errorf("Routes: %v", err)
			}
		},
		"Path": func(t *testing.T, app *frank.App) {
			if _, err := app.Path("one", nil); !hasCode(err, "graph_unbuilt") {
				t.Errorf("Path: %v", err)
			}
		},
		"ServeHTTP": func(t *testing.T, app *frank.App) {
			if got := do(app, http.MethodGet, "/one").Code; got != http.StatusInternalServerError {
				t.Errorf("status = %d", got)
			}
		},
	} {
		for _, inGoroutine := range []bool{false, true} {
			t.Run(name+" "+where(inGoroutine), func(t *testing.T) {
				t.Parallel()
				app := newApp(t)
				if err := building(t, app, inGoroutine, func() { read(t, app) }); err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{"/one", "/two"} {
					if got := do(app, http.MethodGet, path).Body.String(); got != "ok" {
						t.Errorf("%s = %q", path, got)
					}
				}
			})
		}
	}
}

func TestDiagnosticsWhileBuildRunsHoldWhatIsRecorded(t *testing.T) {
	app := newApp(t)
	if err := app.Get("bad", ok); err == nil {
		t.Fatal("bad pattern accepted")
	}
	var during []frank.Diagnostic
	err := building(t, app, false, func() {
		for _, path := range []string{"/x", "/y"} {
			if err := app.Get(path, ok); err == nil {
				t.Errorf("%s accepted", path)
			}
		}
		if err := app.Get("/x", ok); err == nil {
			t.Error("/x accepted on another line")
		}
		during = app.Diagnostics()
	})
	codes := []string{"invalid_pattern", "invalid_state", "invalid_state", "invalid_state"}
	if got := buildCodes(err); !slices.Equal(got, codes) {
		t.Errorf("Build reported %v, want %v", got, codes)
	}
	if after := app.Diagnostics(); !slices.Equal(during, after) {
		t.Errorf("during Build %v, after it %v", during, after)
	}
}

func TestBuildThatNeverFinishedCanRunAgain(t *testing.T) {
	for name, stop := range map[string]func(){"panic": func() { panic("broken") }, "Goexit": runtime.Goexit} {
		t.Run(name, func(t *testing.T) {
			app := newApp(t)
			broken := true
			if err := errors.Join(app.Get("/one", ok), app.Use(func(next http.Handler) http.Handler {
				if broken {
					stop()
				}
				return next
			})); err != nil {
				t.Fatal(err)
			}
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				defer func() { _ = recover() }()
				_ = app.Build()
				t.Error("Build returned")
			}()
			<-stopped
			broken = false
			if err := inTime(t, func() error { return errors.Join(app.Get("/two", ok), app.Build()) }); err != nil {
				t.Fatal(err)
			}
			if got := do(app, http.MethodGet, "/two").Body.String(); got != "ok" {
				t.Errorf("/two = %q", got)
			}
		})
	}
}

func TestServingInEveryState(t *testing.T) {
	unbuilt, failed, empty := newApp(t), newApp(t), newApp(t)
	for _, app := range []*frank.App{unbuilt, failed} {
		if err := app.Get("/x", ok); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(failed.Get("bad", ok), failed.Build()); err == nil {
		t.Fatal("bad pattern accepted")
	}
	if err := empty.Build(); err != nil {
		t.Fatal(err)
	}
	opaque := do(unbuilt, http.MethodGet, "/x").Body.String()
	for name, app := range map[string]*frank.App{"nil": nil, "zero value": {}, "unbuilt": unbuilt, "failed": failed} {
		if got := do(app, http.MethodGet, "/x"); got.Code != http.StatusInternalServerError || got.Body.String() != opaque {
			t.Errorf("%s = %d %q, want 500 %q", name, got.Code, got.Body, opaque)
		}
	}
	if got := do(empty, http.MethodGet, "/x").Code; got != http.StatusNotFound {
		t.Errorf("empty = %d, want 404", got)
	}
}

func TestMethodGrammar(t *testing.T) {
	const token = "!#$%&'*+-.^_`|~0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	app := newApp(t)
	for _, method := range []string{"", "\u0080", "\u00e9"} {
		if err := app.Handle(method, "/x", ok); !hasCode(err, "invalid_method") {
			t.Errorf("method %q: %v, want invalid_method", method, err)
		}
	}
	for b := range 256 {
		method, want := string([]byte{'A', byte(b)}), "invalid_method"
		if strings.IndexByte(token, byte(b)) >= 0 {
			want = ""
		}
		if err := app.Handle(method, "/x", ok); !hasCode(err, want) {
			t.Errorf("method %q: %v, want %q", method, err, want)
		}
	}
}

func TestPatternAndPrefixRules(t *testing.T) {
	app := newApp(t)
	group := newGroup(t, app, "/g")
	for _, tc := range []struct {
		text            string
		pattern, prefix bool
	}{
		{"/x", true, true}, {"/x/y", true, true}, {"/~x", true, true},
		{"/", true, false}, {"/x/", true, false}, {"/{$}", true, false}, {"/{a}", true, false}, {"/{a}/{b...}", true, false},
		{"", false, false}, {"x", false, false}, {"example.com/x", false, false}, {"GET /x", false, false},
		{"/x y", false, false}, {"/x\ty", false, false}, {"/x\r", false, false}, {"/x\n", false, false},
		{"/x?q", false, false}, {"/x#f", false, false}, {"//x", false, false}, {"/x/../y", false, false},
		{"/{", false, false}, {"/{}", false, false}, {"/{x}y", false, false}, {"/{x}/{x}", false, false}, {"/{x...}/y", false, false},
		{"/%", false, false}, {"/100%", false, false}, {"/%2", false, false}, {"/%/x", false, false}, {"/%2/0", false, false},
		{"/%zz", false, false}, {"/%0g", false, false}, {"/%g0", false, false}, {"/%%20", false, false}, {"/x%{a}", false, false},
		{"/%2F", true, true}, {"/%2f", true, true}, {"/%25", true, true}, {"/%00", true, true}, {"/%ff", true, true}, {"/%2520/x", true, true},
	} {
		wantPattern, wantPrefix := "invalid_pattern", "invalid_group_prefix"
		if tc.pattern {
			wantPattern = ""
		}
		if tc.prefix {
			wantPrefix = ""
		}
		if err := app.Get(tc.text, ok); !hasCode(err, wantPattern) {
			t.Errorf("pattern %q: %v, want %q", tc.text, err, wantPattern)
		}
		if err := group.Get(tc.text, ok); !hasCode(err, wantPattern) {
			t.Errorf("grouped pattern %q: %v, want %q", tc.text, err, wantPattern)
		}
		if _, err := app.Group(tc.text); !hasCode(err, wantPrefix) {
			t.Errorf("prefix %q: %v, want %q", tc.text, err, wantPrefix)
		}
	}
}

func TestBuildChecksLaterDeclarations(t *testing.T) {
	app := newApp(t)
	group := newGroup(t, app, "/g", frank.NamePrefix("g."))
	if err := errors.Join(app.Get("/a/{x}", ok, frank.Name("g.a")), app.Get("/b", ok)); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, step := range []struct {
		code    string
		declare func() error
	}{
		{"nil_handler", func() error { return app.Get("/nil", nil) }},
		{"route_conflict", func() error { return app.Get("/{y}/b", ok) }},
		{"duplicate_name", func() error { return group.Get("/a", ok, frank.Name("a")) }},
		{"duplicate_route", func() error { return app.Get("/b", ok) }},
		{"nil_middleware", func() error { return group.Use(nil) }},
	} {
		if err := step.declare(); err != nil && code(err) != step.code {
			t.Fatalf("%s: %v", step.code, err)
		}
		want = append(want, step.code)
		for range 2 {
			if got := buildCodes(app.Build()); !slices.Equal(got, want) {
				t.Fatalf("Build reported %v, want %v", got, want)
			}
		}
	}
}

func TestReturnedSlicesAreCopies(t *testing.T) {
	app := newApp(t)
	if err := app.Get("bad", ok); err == nil {
		t.Fatal("bad pattern accepted")
	}
	clear(app.Diagnostics())
	if got := app.Diagnostics(); len(got) != 1 || got[0].Code != "invalid_pattern" {
		t.Errorf("Diagnostics before Build = %v", got)
	}
	if err := errors.Join(app.Get("/x", ok), app.Get("/x", ok)); err != nil {
		t.Fatal(err)
	}
	want := []string{"invalid_pattern", "duplicate_route"}
	for range 2 {
		var build *frank.BuildError
		if err := app.Build(); !errors.As(err, &build) || !slices.Equal(buildCodes(err), want) {
			t.Fatalf("Build = %v, want %v", err, want)
		}
		clear(build.Diagnostics)
		returned := app.Diagnostics()
		if got := buildCodes(&frank.BuildError{Diagnostics: returned}); !slices.Equal(got, want) {
			t.Fatalf("Diagnostics after Build = %v, want %v", got, want)
		}
		clear(returned)
	}
}

func mark(name string) frank.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("X-Ran", name)
			next.ServeHTTP(w, r)
		})
	}
}

func ran(app *frank.App, method, path string) string {
	return strings.Join(do(app, method, path).Header().Values("X-Ran"), " ")
}

func TestMiddlewareRunsOnlyWhereDeclared(t *testing.T) {
	stop := func(http.Handler) http.Handler { return http.NotFoundHandler() }
	app := newApp(t)
	one, two := newGroup(t, app, "/one"), newGroup(t, app, "/two", frank.GroupMiddleware(mark("two")))

	for _, n := range []string{"1", "2", "3"} {
		if err := errors.Join(app.Use(mark("app"+n)), one.Use(mark("one"+n))); err != nil {
			t.Fatal(err)
		}
	}
	shared := frank.RouteMiddleware(mark("shared"))
	if err := errors.Join(
		app.Get("/a", ok, frank.RouteMiddleware(mark("a"))),
		app.Get("/b", ok, frank.RouteMiddleware(mark("b"), mark("b2")), shared),
		app.Get("/c", ok),
		app.Get("/stop", ok, frank.RouteMiddleware(mark("before"), stop, mark("after"))),
		one.Get("/a", ok, frank.RouteMiddleware(mark("one-a"))),
		one.Get("/b", ok, frank.RouteMiddleware(mark("one-b"))),
		two.Get("/a", ok, shared, frank.RouteMiddleware(mark("two-a"))),
		two.Get("/b", ok),
		app.Build(),
	); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/a": " a", "/b": " b b2 shared", "/c": "", "/stop": " before",
		"/one/a": " one1 one2 one3 one-a", "/one/b": " one1 one2 one3 one-b",
		"/two/a": " two shared two-a", "/two/b": " two",
	} {
		if got := ran(app, http.MethodGet, path); got != "app1 app2 app3"+want {
			t.Errorf("%s ran %q, want app1 app2 app3%s", path, got, want)
		}
	}
	for _, unmatched := range []struct{ method, path string }{{"GET", "/missing"}, {"POST", "/a"}} {
		if got := ran(app, unmatched.method, unmatched.path); got != "" {
			t.Errorf("%s %s ran %q, want nothing", unmatched.method, unmatched.path, got)
		}
	}
}

func TestMiddlewareSlicesAreCopied(t *testing.T) {
	lists := map[string][]frank.Middleware{}
	list := func(name string) []frank.Middleware {
		lists[name] = append(make([]frank.Middleware, 0, 4), mark(name))
		return lists[name]
	}
	overwrite := func() {
		for _, middleware := range lists {
			middleware[0] = mark("intruder")
		}
	}
	app := newApp(t)
	groupOption, routeOption := frank.GroupMiddleware(list("option")...), frank.RouteMiddleware(list("route")...)
	overwrite()
	group := newGroup(t, app, "/g", groupOption)
	if err := errors.Join(app.Use(list("app")...), group.Use(list("group")...)); err != nil {
		t.Fatal(err)
	}
	overwrite()
	if err := errors.Join(group.Get("/x", ok, routeOption), app.Build()); err != nil {
		t.Fatal(err)
	}
	overwrite()
	if got, want := ran(app, http.MethodGet, "/g/x"), "app option group route"; got != want {
		t.Errorf("ran %q, want %q", got, want)
	}
}

func TestGroupNamesAndPaths(t *testing.T) {
	app := newApp(t)
	songs, admin := newGroup(t, app, "/songs", frank.NamePrefix("song.")), newGroup(t, app, "/admin")
	if err := errors.Join(
		app.Get("/{$}", ok, frank.Name("list")),
		songs.Get("/", ok, frank.Name("list")),
		songs.Post("/", ok),
		songs.Delete("/", ok),
		admin.Get("/songs", ok, frank.Name("songs")),
		app.Build(),
	); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"list": "/", "song.list": "/songs/", "songs": "/admin/songs"} {
		link, err := app.Path(name, nil)
		if link != want || err != nil {
			t.Errorf("Path(%q) = %q, %v; want %q", name, link, err, want)
		}
		if got := do(app, http.MethodGet, want).Code; got != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", want, got)
		}
	}
	routes, err := app.Routes()
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range routes {
		if route.Method != http.MethodGet && route.Name != "" {
			t.Errorf("unnamed route %s %s has the name %q", route.Method, route.Pattern, route.Name)
		}
	}
}

func TestPathRefusals(t *testing.T) {
	app := newApp(t)
	if err := errors.Join(
		app.Get("/unnamed", ok),
		app.Get("/a%20b/{id}/{$}", ok, frank.Name("one")),
		app.Get("/two/{a}/{b}", ok, frank.Name("two")),
		app.Get("/rest/{rest...}", ok, frank.Name("rest")),
		app.Build(),
	); err != nil {
		t.Fatal(err)
	}
	if got, err := app.Path("one", map[string]string{"id": "7"}); got != "/a%20b/7/" || err != nil {
		t.Errorf("literal text: %q, %v", got, err)
	}
	const mismatch, unknown = "reverse_value_mismatch", "unknown_route_name"
	for _, tc := range []struct {
		name, route, code string
		values            map[string]string
	}{
		{"unnamed route", "", unknown, nil},
		{"unknown route", "none", unknown, nil},
		{"missing", "two", mismatch, map[string]string{"a": "1"}},
		{"extra", "one", mismatch, map[string]string{"id": "1", "x": "2"}},
		{"wrong key", "one", mismatch, map[string]string{"ID": "1"}},
		{"end marker", "one", mismatch, map[string]string{"id": "7", "$": ""}},
		{"empty", "one", mismatch, map[string]string{"id": ""}},
		{"invalid UTF-8", "one", mismatch, map[string]string{"id": "\xff"}},
		{"missing catch-all", "rest", mismatch, nil},
		{"invalid UTF-8 catch-all", "rest", mismatch, map[string]string{"rest": "a/\xff"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := app.Path(tc.route, tc.values); got != "" || !hasCode(err, tc.code) {
				t.Errorf("Path = %q, %v; want %s", got, err, tc.code)
			}
		})
	}
}

func TestRouterAnswersAreNotErrors(t *testing.T) {
	var logs bytes.Buffer
	app := newApp(t,
		frank.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
		frank.WithErrorHandler(func(*frank.Ctx, error) { t.Error("the error handler ran") }))
	if err := errors.Join(app.Get("/x/{$}", ok), app.Get("/dir/", ok), app.Build()); err != nil {
		t.Fatal(err)
	}
	if got := do(app, http.MethodGet, "/missing").Code; got != http.StatusNotFound {
		t.Errorf("GET /missing = %d, want 404", got)
	}
	if got := do(app, http.MethodPost, "/x/").Code; got != http.StatusMethodNotAllowed {
		t.Errorf("POST /x/ = %d, want 405", got)
	}
	if got := do(app, http.MethodGet, "/dir").Header().Get("Location"); got != "/dir/" {
		t.Errorf("GET /dir leads to %q, want /dir/", got)
	}
	if logs.Len() != 0 {
		t.Errorf("logged %q", &logs)
	}
}
