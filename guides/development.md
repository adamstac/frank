# Local development

Run your Go server from the project root. If the frontend needs Vite, Frank can start it alongside the server.

The Songbook’s files are in [`_examples/songbook`](_examples/songbook).

## Configure the server

Start with [the Songbook files](start.md#read-the-working-files). Stop any running copy of the sample server. For ordinary development, `go run ./cmd/serve` is enough.

`frank dev` needs macOS or Linux. The CLI opens the listener first. Give it a separate development command that adopts the listener and answers the readiness check. Put this file at `cmd/dev/main.go` and keep the original server for normal use.


```go cmd/dev/main.go
package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"example.com/songbook"
	"frankgo.dev/frank/devlistener"
)

func main() {
	if err := run(); err != nil {
		slog.Error("development server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	app, err := songbook.New()
	if err != nil {
		return fmt.Errorf("build songbook: %w", err)
	}
	listener, adopted, err := devlistener.Adopt()
	if err != nil {
		return fmt.Errorf("adopt listener: %w", err)
	}
	if !adopted {
		return fmt.Errorf("start this command through frank dev")
	}
	ready := os.Getenv("FRANK_DEV_READY_TOKEN")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_frank/dev/ready", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "no-store")
		if _, err := w.Write([]byte(ready)); err != nil {
			slog.Error("readiness response failed", "error", err)
		}
	})
	mux.Handle("/", app)
	server := http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	return server.Serve(listener)
}
```


Save this configuration beside `go.mod`.

```toml frank.toml
[dev]
server_package = "./cmd/dev"
server_origin = "http://127.0.0.1:8080"
```

## Start and stop

```sh Terminal
go tool frank dev --project-root .
```

Wait for `frank: ready:` and open [the server](http://127.0.0.1:8080/). Control-C stops the processes Frank started. If it never becomes ready, try `go build ./cmd/dev` and check that the configured port is free.

## Add Vite when needed

`frank dev` can run Vite next to your server, so changes to TypeScript, React, Vue or Svelte appear as you save. [Run it with hot reload](frontend.md#run-it-with-hot-reload) shows the setup. The Songbook uses embedded CSS and doesn’t need it.

## Check the toolchain

```sh Terminal
go tool frank version
go tool frank dev --help
go test ./...
```

Use the project tool when comparing a teammate’s result. The version should match the Frank library in `go.mod`.
