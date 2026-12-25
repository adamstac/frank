package guestbook

import (
	"errors"
	"net/http"

	"frankgo.dev/frank"
	"frankgo.dev/frank/view"
)

func (g *guestbook) fail(c *frank.Ctx, err error) {
	g.logError(c, "request failed", err)
	status, message := http.StatusInternalServerError, "Something went wrong. Please try again."
	var failure *frank.Failure
	if errors.As(err, &failure) && failure != nil {
		status, message = failure.Status, failure.Public
	}
	if err := g.pages.Render(c.Response, status, "error", message); err != nil {
		g.logError(c, "error page failed", err)
	}
}

func (g *guestbook) logError(c *frank.Ctx, event string, err error) {
	logger := g.logger.With("route", c.Request.Pattern, "error", err)
	var viewErr *view.Error
	if errors.As(err, &viewErr) && viewErr != nil {
		logger = logger.With("reason", viewErr.Unwrap())
	}
	logger.ErrorContext(c.Request.Context(), event)
}
