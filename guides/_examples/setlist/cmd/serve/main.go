package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"example.com/setlist"
	"example.com/setlist/frontend"
	"frankgo.dev/frank/vite"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	assets, err := vite.NewProduction(frontend.Files, "dist")
	if err != nil {
		return fmt.Errorf("read the front end build: %w", err)
	}
	app, err := setlist.New(assets)
	if err != nil {
		return fmt.Errorf("build setlist: %w", err)
	}
	server := &http.Server{
		Addr:              "127.0.0.1:8080",
		Handler:           setlist.SecureHeaders(app),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       time.Minute,
	}
	return server.ListenAndServe()
}
