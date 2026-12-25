package main

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"time"

	"example.com/setlist"
	"frankgo.dev/frank/devlistener"
	"frankgo.dev/frank/vite"
)

func main() {
	if err := run(); err != nil {
		slog.Error("development server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	listener, adopted, err := devlistener.Adopt()
	if err != nil {
		return fmt.Errorf("adopt listener: %w", err)
	}
	if !adopted {
		return fmt.Errorf("start this command through frank dev")
	}
	address, err := url.Parse(os.Getenv("FRANK_DEV_VITE_URL"))
	if err != nil {
		return fmt.Errorf("read the Vite address: %w", err)
	}
	origin := address.Scheme + "://" + address.Host
	assets, err := vite.NewDevelopment(origin, vite.WithBase(address.Path+"/"))
	if err != nil {
		return fmt.Errorf("prepare the front end: %w", err)
	}
	app, err := setlist.New(assets)
	if err != nil {
		return fmt.Errorf("build setlist: %w", err)
	}
	ready := os.Getenv("FRANK_DEV_READY_TOKEN")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_frank/dev/ready", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "no-store")
		if _, err := io.WriteString(w, ready); err != nil {
			slog.Error("readiness response failed", "error", err)
		}
	})
	mux.Handle("/", app)
	server := http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	return server.Serve(listener)
}
