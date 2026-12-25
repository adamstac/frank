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
