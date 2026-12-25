# Routes and links

Give a handler a name, then build its links from that name. A path can change without forcing a rewrite of every caller.

The Songbook’s files are in [`_examples/songbook`](_examples/songbook).

## Register a route

In [the Songbook](start.md#read-the-working-files), the function below registers a GET handler. The name belongs to the route. The title comes from each request.


```go registerSong.go
func registerSong(app *frank.App, pages *view.Renderer) error {
	return app.Get("/songs/{title}", func(c *frank.Ctx) error {
		title := c.Param("title")
		return pages.Render(c.Response, http.StatusOK, "song", title)
	}, frank.Name("song"))
}
```


## Build a link

Use the parameter name exactly as it appears in the route. Pass an unescaped value and check the error. Frank escapes the path segment once.

```go songbook.go
link, err := app.Path("song", map[string]string{"title": "My Way"})
if err != nil {
	return fmt.Errorf("build song link: %w", err)
}
```

The result is `/songs/My%20Way`. Inside the handler, `c.Param("title")` returns `My Way`. Change the route to `/tracks/{title}` and that same call now returns `/tracks/My%20Way`.

## Group related routes

Try this test alongside the Songbook. The group supplies a path prefix and a name prefix independently. The trailing dot belongs to the name prefix.

Add group middleware before the group’s routes. `group.Use` covers only routes declared after it.


```go group_test.go
package songbook

import (
	"testing"

	"frankgo.dev/frank"
)

func TestGroupedLink(t *testing.T) {
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	group, err := app.Group("/library", frank.NamePrefix("library."))
	if err != nil {
		t.Fatal(err)
	}
	if err := group.Get("/songs/{title}", func(c *frank.Ctx) error {
		return nil
	}, frank.Name("song")); err != nil {
		t.Fatal(err)
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	link, err := app.Path("library.song", map[string]string{"title": "My Way"})
	if err != nil || link != "/library/songs/My%20Way" {
		t.Fatalf("link = %q, err = %v", link, err)
	}
}
```


## Catch mistakes at build time

Check every registration error. Then call `app.Build()` before serving. It validates the graph and freezes the routes. In the example below, two routes compete for the same name. The test checks the diagnostic code and source location.


```go example_test.go
package songbook

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"frankgo.dev/frank"
)

func Example_duplicateRouteName() {
	app, err := frank.New()
	if err != nil {
		fmt.Println(err)
		return
	}
	song := func(c *frank.Ctx) error { return nil }
	if err := errors.Join(
		app.Get("/songs/{title}", song, frank.Name("song")),
		app.Get("/songs/{title}/print", song, frank.Name("song")),
	); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(app.Build())
	// Output:
	// frank build failed with 1 diagnostic:
	// example_test.go:23: duplicate_name: change or remove route name "song", because it is already used at example_test.go:22
}

func TestSong(t *testing.T) {
	app, err := New()
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/songs/My%20Way", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<h1>My Way</h1>") {
		t.Fatalf("got %d %q", rec.Code, rec.Body)
	}
}
```


The error text lists each problem with its file and line, up to 10 problems. It shows only the base file name, such as `example_test.go:23`. For the full path and the full list, use `errors.As` to get the `*frank.BuildError` and read its `Diagnostics`.

Use [route inspection](inspection.md) to check what the application actually registered.
