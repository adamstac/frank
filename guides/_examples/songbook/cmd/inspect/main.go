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
