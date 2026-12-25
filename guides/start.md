# Build a Songbook

Take a small Go app from an empty directory to a tested web server. You’ll have a named route, an HTML page, and a stylesheet in one binary.

The Songbook’s files are in [`_examples/songbook`](_examples/songbook).

## Start a project

Use Go 1.25 or newer. Run these commands in an empty directory. The second dependency puts the CLI in your project so everyone runs the same version.

```sh Terminal
go mod init example.com/songbook
go get frankgo.dev/frank@v0.4.0
go get -tool frankgo.dev/frank/cmd/frank@v0.4.0
go tool frank version
```

## Read the working files

Save these six files under the paths shown. Start with `songbook.go` and follow the call to `registerSong`. The server and the inspection command both use the same constructor.

If a handler returns an error, `New` logs it with the route and the reason. When a page fails, the error’s own text doesn’t say what was wrong, so `errors.Unwrap` gets the reason. It can hold data your visitors sent, so keep the log private. If the log says `reason=<nil>`, the error’s own text is all there is. `errors.Unwrap` opens one layer. If you wrap an error from `Render` in your own, use [the guestbook’s `logError`](forms.md#log-errors-and-show-a-page), which finds the reason inside.

The logging function writes nothing to the response, so Frank sends its short JSON error. To show a page instead, see [Log errors and show a page](forms.md#log-errors-and-show-a-page).


```go songbook.go
package songbook

import (
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"

	"frankgo.dev/frank"
	"frankgo.dev/frank/view"
)

//go:embed page.html static/site.css
var files embed.FS

func New() (*frank.App, error) {
	app, err := frank.New(frank.WithErrorHandler(func(c *frank.Ctx, err error) {
		slog.ErrorContext(c.Request.Context(), "request failed", "route", c.Request.Pattern, "error", err, "reason", errors.Unwrap(err))
	}))
	if err != nil {
		return nil, fmt.Errorf("create app: %w", err)
	}
	templates, err := template.ParseFS(files, "page.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	pages, err := view.New(templates)
	if err != nil {
		return nil, fmt.Errorf("prepare views: %w", err)
	}
	home := func(c *frank.Ctx) error {
		link, err := app.Path("song", map[string]string{"title": "My Way"})
		if err != nil {
			return fmt.Errorf("build song link: %w", err)
		}
		return pages.Render(c.Response, http.StatusOK, "home", link)
	}
	style := func(c *frank.Ctx) error {
		http.ServeFileFS(c.Response, c.Request, files, "static/site.css")
		return nil
	}
	if err := errors.Join(
		app.Get("/{$}", home, frank.Name("home")),
		registerSong(app, pages),
		app.Get("/site.css", style, frank.Name("style")),
	); err != nil {
		return nil, fmt.Errorf("declare routes: %w", err)
	}
	if err := app.Build(); err != nil {
		return nil, fmt.Errorf("build routes: %w", err)
	}
	return app, nil
}

func registerSong(app *frank.App, pages *view.Renderer) error {
	return app.Get("/songs/{title}", func(c *frank.Ctx) error {
		title := c.Param("title")
		return pages.Render(c.Response, http.StatusOK, "song", title)
	}, frank.Name("song"))
}
```

```html page.html
{{define "home"}}<!doctype html>
<html lang="en">
<title>Songbook</title>
<link rel="stylesheet" href="/site.css">
<h1>Songbook</h1>
<a href="{{.}}">My Way</a>
</html>{{end}}

{{define "song"}}<!doctype html>
<html lang="en">
<title>{{.}}</title>
<link rel="stylesheet" href="/site.css">
<h1>{{.}}</h1>
<a href="/">Songbook</a>
</html>{{end}}
```

```css static/site.css
body {
  font-family: system-ui, sans-serif;
}
```

```go cmd/serve/main.go
package main

import (
	"log/slog"
	"net/http"
	"os"

	"example.com/songbook"
)

func main() {
	app, err := songbook.New()
	if err == nil {
		err = http.ListenAndServe("127.0.0.1:8080", app)
	}
	slog.Error("songbook stopped", "error", err)
	os.Exit(1)
}
```

```go cmd/inspect/main.go
package main

import (
	"context"
	"fmt"
	"os"

	"example.com/songbook"
	"frankgo.dev/frank/inspection"
)

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	app, err := songbook.New()
	if err != nil {
		return err
	}
	graph, err := inspection.FromApp(ctx, app, ".")
	if err != nil {
		return fmt.Errorf("inspect songbook: %w", err)
	}
	if err := inspection.Encode(ctx, os.Stdout, graph); err != nil {
		return fmt.Errorf("write route map: %w", err)
	}
	return nil
}
```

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


## Run it

```sh Terminal
go test ./...
go run ./cmd/serve
```

Open [the local songbook](http://127.0.0.1:8080/) and choose **My Way**. Your browser requests `/songs/My%20Way`. The page renders the decoded title. Stop the server with Control-C.

> Already have an app? [Run the one-file mux test](https://frankgo.dev/#agent) to try Frank beside an existing handler.

> Already have a front end? [Bring React, Vue, Svelte or TypeScript](frontend.md) and ship it in the same binary.

## Hand it to an agent

The Markdown copy of this guide has the entire example, including every file. Give your agent this task in a fresh directory.

```text prompt.md
Read https://frankgo.dev/docs.md and https://frankgo.dev/docs/inspection.md.
Try the six Songbook files in a temporary Go module. Leave my project
unchanged. Run the tests and compare the routes with the published JSON.
Trace one request from app.Path to the rendered heading. Show the result,
what failed, and what you would reuse in my project.
```

Every guide has a Markdown copy with its files included. Send your agent the ones it needs.

- [Routes and links](routes.md) covers names, groups and link building.
- [Views and assets](views.md) covers templates, CSS and embedding.
- [Forms and middleware](forms.md) covers checking input, refusing posts from other sites with `http.NewCrossOriginProtection`, security headers and error pages.
- [Front end](frontend.md) and [Frameworks](frameworks.md) cover TypeScript, React, Vue and Svelte.
- [Local development](development.md) covers `frank dev`.
- [Inspect the routes](inspection.md) covers the route list as a table or JSON.
