// Package guestbook is a small web app built around one form.
package guestbook

import (
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"frankgo.dev/frank"
	"frankgo.dev/frank/view"
)

const (
	maxFormBytes = 64 << 10
	maxNameRunes = 50
	maxTextRunes = 200
)

//go:embed page.html
var files embed.FS

type guestbook struct {
	app    *frank.App
	logger *slog.Logger
	pages  *view.Renderer
	store  Store
}

type formPage struct {
	Entry                Message
	NameError, TextError string
	Messages             []Message
}

// New builds the app. It needs a place to keep messages and a logger.
func New(store Store, logger *slog.Logger) (*frank.App, error) {
	if store == nil || logger == nil {
		return nil, errors.New("create guestbook: a store and a logger are required")
	}
	templates, err := template.ParseFS(files, "page.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	pages, err := view.New(templates)
	if err != nil {
		return nil, fmt.Errorf("prepare views: %w", err)
	}
	g := &guestbook{logger: logger, pages: pages, store: store}
	app, err := frank.New(frank.WithLogger(logger), frank.WithErrorHandler(g.fail))
	if err != nil {
		return nil, fmt.Errorf("create app: %w", err)
	}
	g.app = app
	if err := errors.Join(
		app.Use(http.NewCrossOriginProtection().Handler),
		app.Get("/{$}", g.home, frank.Name("home")),
		app.Post("/{$}", g.sign, frank.Name("sign")),
		app.Get("/{path...}", g.notFound, frank.Name("not-found")),
	); err != nil {
		return nil, fmt.Errorf("declare routes: %w", err)
	}
	if err := app.Build(); err != nil {
		return nil, fmt.Errorf("build routes: %w", err)
	}
	return app, nil
}

func (g *guestbook) home(c *frank.Ctx) error {
	return g.showForm(c, http.StatusOK, formPage{})
}

func (g *guestbook) sign(c *frank.Ctx) error {
	c.Request.Body = http.MaxBytesReader(c.Response, c.Request.Body, maxFormBytes)
	if err := c.Request.ParseForm(); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return &frank.Failure{
				Status: http.StatusRequestEntityTooLarge,
				Code:   "form_too_large",
				Public: "That message is too long to send.",
				Cause:  err,
			}
		}
		return &frank.Failure{
			Status: http.StatusBadRequest,
			Code:   "unreadable_form",
			Public: "The form could not be read.",
			Cause:  err,
		}
	}
	entry := Message{
		Name: strings.TrimSpace(c.Request.PostForm.Get("name")),
		Text: strings.TrimSpace(c.Request.PostForm.Get("text")),
	}
	page := formPage{
		Entry:     entry,
		NameError: checkField("name", entry.Name, maxNameRunes),
		TextError: checkField("message", entry.Text, maxTextRunes),
	}
	if page.NameError != "" || page.TextError != "" {
		return g.showForm(c, http.StatusUnprocessableEntity, page)
	}
	if err := g.store.Add(c.Request.Context(), entry); err != nil {
		return fmt.Errorf("save message: %w", err)
	}
	home, err := g.app.Path("home", nil)
	if err != nil {
		return fmt.Errorf("build home link: %w", err)
	}
	http.Redirect(c.Response, c.Request, home, http.StatusSeeOther)
	return nil
}

func (g *guestbook) notFound(c *frank.Ctx) error {
	return g.pages.Render(c.Response, http.StatusNotFound, "not-found", nil)
}

func (g *guestbook) showForm(c *frank.Ctx, status int, page formPage) error {
	messages, err := g.store.List(c.Request.Context())
	if err != nil {
		return fmt.Errorf("list messages: %w", err)
	}
	page.Messages = messages
	return g.pages.Render(c.Response, status, "form", page)
}

func checkField(label, value string, limit int) string {
	if value == "" {
		return fmt.Sprintf("Enter your %s.", label)
	}
	if utf8.RuneCountInString(value) > limit {
		return fmt.Sprintf("Keep your %s to %d characters or fewer.", label, limit)
	}
	return ""
}
