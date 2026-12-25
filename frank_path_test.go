package frank_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"sync"
	"testing"

	"frankgo.dev/frank"
)

func wantPath(t *testing.T, app *frank.App, name string, values map[string]string, path, errorCode string) {
	t.Helper()
	got, err := app.Path(name, values)
	if got != path || code(err) != errorCode {
		t.Errorf("Path(%q, %v) = %q, %v; want %q, code %q", name, values, got, err, path, errorCode)
	}
}

func TestPathAcrossBuild(t *testing.T) {
	wantPath(t, nil, "home", nil, "", "invalid_state")
	wantPath(t, &frank.App{}, "home", nil, "", "invalid_state")

	broken, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(broken.Get("/a", ok, frank.Name("same")), broken.Get("/b", ok, frank.Name("same"))); err != nil {
		t.Fatal(err)
	}
	if broken.Build() == nil {
		t.Fatal("duplicate names were built")
	}
	wantPath(t, broken, "same", nil, "", "graph_unbuilt")

	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/songs", frank.NamePrefix("song."))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(
		app.Get("/", ok, frank.Name("home")),
		app.Get("/unnamed", ok),
		group.Get("/{id}/files/{path...}", ok, frank.Name("file")),
	); err != nil {
		t.Fatal(err)
	}
	wantPath(t, app, "home", nil, "", "graph_unbuilt")
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	wantPath(t, app, "home", nil, "/", "")
	wantPath(t, app, "song.file", map[string]string{"id": "a b", "path": "x/y z"}, "/songs/a%20b/files/x/y%20z", "")
	wantPath(t, app, "song.file", map[string]string{"id": "7"}, "", "reverse_value_mismatch")
	wantPath(t, app, "file", nil, "", "unknown_route_name")
	wantPath(t, app, "", nil, "", "unknown_route_name")
}

func TestPathIgnoresMounting(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	handler := func(c *frank.Ctx) error {
		path, err := app.Path("song", map[string]string{"id": c.Param("id")})
		if err != nil {
			return err
		}
		_, err = io.WriteString(c.Response, path)
		return err
	}
	if err := errors.Join(app.Get("/songs/{id}", handler, frank.Name("song")), app.Build()); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/songs/", app)
	mux.Handle("/app/", http.StripPrefix("/app", app))
	for _, target := range []string{"/songs/7", "/app/songs/7"} {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target, nil))
		if response.Code != 200 || response.Body.String() != "/songs/7" {
			t.Errorf("%s = %d %q", target, response.Code, response.Body)
		}
	}
}

func TestRoutesStillReturnsACopy(t *testing.T) {
	app := oneRoute(t, ok)
	routes, err := app.Routes()
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(routes)
	routes[0] = frank.Route{Name: "changed", Pattern: "/changed"}
	if again, err := app.Routes(); err != nil || !slices.Equal(again, want) {
		t.Errorf("routes=%v error=%v", again, err)
	}
	wantPath(t, app, "changed", nil, "", "unknown_route_name")
}

func TestPathDuringBuild(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 50 {
		if err := app.Get(fmt.Sprintf("/route/%d", i), ok, frank.Name(fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	var started, group sync.WaitGroup
	for range 8 {
		started.Add(1)
		group.Go(func() {
			_, err := app.Path("49", nil)
			started.Done()
			for err != nil {
				if code(err) != "graph_unbuilt" {
					t.Errorf("error=%v", err)
					return
				}
				runtime.Gosched()
				_, err = app.Path("49", nil)
			}
			wantPath(t, app, "49", nil, "/route/49", "")
		})
	}
	started.Wait()
	if err := app.Build(); err != nil {
		t.Error(err)
	}
	group.Wait()
}

func TestPathDoesNotCopyRoutes(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 500 {
		if err := app.Get(fmt.Sprintf("/route/%d", i), ok, frank.Name(fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	const calls = 200
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range calls {
		if _, err := app.Path("7", nil); err != nil {
			t.Fatal(err)
		}
	}
	runtime.ReadMemStats(&after)

	if perCall := (after.TotalAlloc - before.TotalAlloc) / calls; perCall > 4096 {
		t.Errorf("each call allocated %d bytes", perCall)
	}
}
