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
