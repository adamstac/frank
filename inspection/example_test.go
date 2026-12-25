package inspection_test

import (
	"context"
	"fmt"

	"frankgo.dev/frank"
	"frankgo.dev/frank/inspection"
)

func newApp() (*frank.App, error) {
	app, err := frank.New()
	if err != nil {
		return nil, err
	}
	show := func(c *frank.Ctx) error {
		c.Response.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, err := fmt.Fprintln(c.Response, c.Param("id"))
		return err
	}
	if err := app.Get("/songs/{id}", show, frank.Name("song.show")); err != nil {
		return nil, err
	}
	if err := app.Post("/songs", show, frank.Name("song.create")); err != nil {
		return nil, err
	}
	if err := app.Build(); err != nil {
		return nil, err
	}
	return app, nil
}

func ExampleFromApp() {
	app, err := newApp()
	if err != nil {
		fmt.Println(err)
		return
	}
	graph, err := inspection.FromApp(context.Background(), app, ".")
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, route := range graph.Routes {
		fmt.Println(route.Method, route.Pattern, route.Name)
	}

	// Output:
	// POST /songs song.create
	// GET /songs/{id} song.show
}
