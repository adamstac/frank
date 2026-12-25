package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"time"

	"frankgo.dev/frank"
	"frankgo.dev/frank/view"
)

//go:embed page.html static
var files embed.FS

type song struct {
	Title string `json:"title"`
	Year  int    `json:"year"`
}

func newApp() (*frank.App, error) {
	templates, err := template.ParseFS(files, "page.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	pages, err := view.New(templates)
	if err != nil {
		return nil, fmt.Errorf("prepare views: %w", err)
	}
	app, err := frank.New(frank.WithErrorHandler(func(c *frank.Ctx, err error) {
		slog.ErrorContext(c.Request.Context(), "request failed", "route", c.Request.Pattern, "error", err, "reason", errors.Unwrap(err))
	}))
	if err != nil {
		return nil, fmt.Errorf("create app: %w", err)
	}
	songs := []song{{"The Best Is Yet to Come", 1964}, {"Summer Wind", 1966}}
	encore := song{"My Way", 1969}
	if err := errors.Join(
		app.Get("/{$}", func(c *frank.Ctx) error {
			return pages.Render(c.Response, http.StatusOK, "page", songs)
		}),
		app.Get("/api/encore", func(c *frank.Ctx) error {
			c.Response.Header().Set("Content-Type", "application/json")
			return json.NewEncoder(c.Response).Encode(encore)
		}),
		app.Get("/encore", func(c *frank.Ctx) error {
			return pages.Render(c.Response, http.StatusOK, "song", encore)
		}),
		app.Get("/static/{file}", func(c *frank.Ctx) error {
			http.ServeFileFS(c.Response, c.Request, files, "static/"+c.Param("file"))
			return nil
		}),
	); err != nil {
		return nil, fmt.Errorf("declare routes: %w", err)
	}
	if err := app.Build(); err != nil {
		return nil, fmt.Errorf("build routes: %w", err)
	}
	return app, nil
}

func main() {
	app, err := newApp()
	if err != nil {
		slog.Error("server could not start", "error", err)
		os.Exit(1)
	}
	server := &http.Server{
		Addr:              "127.0.0.1:8080",
		Handler:           app,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       time.Minute,
	}
	slog.Error("server stopped", "error", server.ListenAndServe())
	os.Exit(1)
}
