# Inspect the routes

Ask the running code which handlers it registers. Use a table for a quick review and JSON for a repeatable check.

The Songbook’s files are in [`_examples/songbook`](_examples/songbook).

## Share the constructor

This adapter calls the same `songbook.New()` as the server. It writes the graph to standard output without opening a listener. Run these files inside the [Songbook module](start.md).


```go cmd/inspect/main.go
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
```

```go cmd/serve/main.go
package main

import (
	"log/slog"
	"net/http"
	"os"

	"example.com/songbook"
)

func main() {
	app, err := songbook.New()
	if err == nil {
		err = http.ListenAndServe("127.0.0.1:8080", app)
	}
	slog.Error("songbook stopped", "error", err)
	os.Exit(1)
}
```


## Print a table

```sh Terminal
go tool frank routes
```

`routes` and `inspect` build and run `cmd/inspect`, which is the project's own code, with your environment.

Look for three GET routes. The handler named `song` should point to `songbook.go:58`. The table is useful for spotting a moved path before you change a link.

## Check the JSON

```sh Terminal
go tool frank inspect
```


```json songbook.json
{
  "schema": "frank.inspect/v1",
  "framework": "v0.1.0-alpha.2",
  "routes": [
    {
      "method": "GET",
      "pattern": "/site.css",
      "name": "style",
      "source": {
        "file": "songbook.go",
        "line": 47
      },
      "order": 2
    },
    {
      "method": "GET",
      "pattern": "/songs/{title}",
      "name": "song",
      "source": {
        "file": "songbook.go",
        "line": 58
      },
      "order": 1
    },
    {
      "method": "GET",
      "pattern": "/{$}",
      "name": "home",
      "source": {
        "file": "songbook.go",
        "line": 45
      },
      "order": 0
    }
  ],
  "diagnostics": []
}
```


Check `schema` before reading fields. The `framework` value belongs to the frozen inspection format. Use `go tool frank version` for the installed version.

The standalone `frank version` reads only the CLI's own build information, but `go tool frank` builds and runs whichever tool named `frank` the project's `go.mod` lists.

`routes` and `inspect` need the CLI and the project to use the same Frank version. They compare what the two builds recorded, so a match doesn't prove that a local replacement of Frank is unchanged.

## Where OpenAPI fits

The graph identifies methods, paths, names, and source locations. A response schema, the meaning of an ID, and authentication requirements need an explicit contract. See the [live API reference](https://frankgo.dev/docs/reference) for a separate JSON endpoint documented from OpenAPI.
