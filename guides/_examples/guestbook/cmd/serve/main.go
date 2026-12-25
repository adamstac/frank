package main

import (
	"log/slog"
	"net/http"
	"os"
	"time"

	"example.com/guestbook"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	app, err := guestbook.New(&guestbook.MemoryStore{}, logger)
	if err != nil {
		logger.Error("guestbook could not start", "error", err)
		os.Exit(1)
	}
	server := &http.Server{
		Addr:              "127.0.0.1:8080",
		Handler:           guestbook.SecureHeaders(app),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       time.Minute,
	}
	err = server.ListenAndServe()
	logger.Error("guestbook stopped", "error", err)
	os.Exit(1)
}
