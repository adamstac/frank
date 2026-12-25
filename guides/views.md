# Views and assets

Keep a page, its CSS, and the handler that serves them together. Embedding both files lets you ship the app as one executable.

The Songbook’s files are in [`_examples/songbook`](_examples/songbook).

## Read the templates

The home template receives a link from `app.Path`. The song template receives the decoded title. Go’s `html/template` escapes that value for its HTML context.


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


## Render before writing

The [Songbook constructor](start.md#read-the-working-files) parses the embedded templates once and passes them to `view.New`. Each handler chooses the template, data, and HTTP status for a request.


```go registerSong.go
func registerSong(app *frank.App, pages *view.Renderer) error {
	return app.Get("/songs/{title}", func(c *frank.Ctx) error {
		title := c.Param("title")
		return pages.Render(c.Response, http.StatusOK, "song", title)
	}, frank.Name("song"))
}
```


Frank buffers template execution. If a template fails halfway through, it returns an error before sending partial HTML. Return that error from the handler. Avoid writing the response yourself first. The error’s own text doesn’t say what was wrong, so [log the reason too](start.md#read-the-working-files).

## Serve the stylesheet

`//go:embed page.html static/site.css` makes the two files available in `files`. The handler uses a fixed file from that filesystem. Visitors request `/site.css`, even though the embedded file lives in the static directory.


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


## Check the binary

In the [completed project](start.md), build the server and run it. From another terminal, request the page and stylesheet. Both should return 200.

```sh Terminal
go build -o songbook ./cmd/serve && ./songbook
```

```sh Second terminal
curl -i http://127.0.0.1:8080/songs/My%20Way
curl -i http://127.0.0.1:8080/site.css
```

Rebuild after changing embedded files. See [development](development.md) for the local server and [the front end guide](frontend.md) for optional Vite setup. To take input from visitors, [build a form](forms.md).
