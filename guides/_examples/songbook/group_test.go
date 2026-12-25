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
