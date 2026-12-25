package songbook

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"frankgo.dev/frank"
)

func Example_duplicateRouteName() {
	app, err := frank.New()
	if err != nil {
		fmt.Println(err)
		return
	}
	song := func(c *frank.Ctx) error { return nil }
	if err := errors.Join(
		app.Get("/songs/{title}", song, frank.Name("song")),
		app.Get("/songs/{title}/print", song, frank.Name("song")),
	); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(app.Build())
	// Output:
	// frank build failed with 1 diagnostic:
	// example_test.go:23: duplicate_name: change or remove route name "song", because it is already used at example_test.go:22
}

func TestSong(t *testing.T) {
	app, err := New()
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/songs/My%20Way", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<h1>My Way</h1>") {
		t.Fatalf("got %d %q", rec.Code, rec.Body)
	}
}
