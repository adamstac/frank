package setlist

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"

	"frankgo.dev/frank"
	"frankgo.dev/frank/view"
	"frankgo.dev/frank/vite"
)

//go:embed page.html
var files embed.FS

type Song struct {
	Title string `json:"title"`
	Year  int    `json:"year"`
}

type page struct {
	Entry vite.Entry
	Songs []Song
}

func New(assets *vite.Assets) (*frank.App, error) {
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
	entry, err := assets.Entry("src/main.ts")
	if err != nil {
		return nil, fmt.Errorf("find the front end: %w", err)
	}
	home := page{
		Entry: entry,
		Songs: []Song{{"The Best Is Yet to Come", 1964}, {"Summer Wind", 1966}},
	}
	if err := errors.Join(
		app.Get("/{$}", func(c *frank.Ctx) error {
			return pages.Render(c.Response, http.StatusOK, "page.html", home)
		}),
		app.Get("/api/encore", encore),
		app.Get(vite.AssetPattern, assets.Handler()),
	); err != nil {
		return nil, fmt.Errorf("declare routes: %w", err)
	}
	if err := app.Build(); err != nil {
		return nil, fmt.Errorf("build routes: %w", err)
	}
	return app, nil
}

func encore(c *frank.Ctx) error {
	c.Response.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(c.Response).Encode(Song{"My Way", 1969})
}
