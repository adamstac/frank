package setlist

import (
	"fmt"
	"net/http"

	"frankgo.dev/frank"
	"frankgo.dev/frank/view"
	"frankgo.dev/frank/vite"
)

func addAdmin(app *frank.App, pages *view.Renderer, assets *vite.Assets) error {
	entry, err := assets.Entry("src/admin.ts")
	if err != nil {
		return fmt.Errorf("find the admin front end: %w", err)
	}
	return app.Get("/admin", func(c *frank.Ctx) error {
		return pages.Render(c.Response, http.StatusOK, "page.html", page{Entry: entry})
	})
}
