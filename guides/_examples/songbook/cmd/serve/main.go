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
