package frank_test

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"time"

	"frankgo.dev/frank"
	"frankgo.dev/frank/inspection"
	"frankgo.dev/frank/view"
	"frankgo.dev/frank/vite"
)

type Media interface {
	Allowed(r *http.Request, id string) bool

	Open(ctx context.Context, id string) (io.ReadSeekCloser, time.Time, error)
}

type Services struct {
	Assets *vite.Assets
	Media  Media
}

func NewApp(services Services) (*frank.App, error) {
	if services.Assets == nil || services.Media == nil {
		return nil, errors.New("assets and media are required")
	}
	app, err := frank.New()
	if err != nil {
		return nil, fmt.Errorf("construct application: %w", err)
	}

	if err := app.Get(vite.AssetPattern, services.Assets.Handler(), frank.Name("assets")); err != nil {
		return nil, fmt.Errorf("declare asset route: %w", err)
	}

	if err := app.Get("/media/{id}", serveMedia(services.Media), frank.Name("media")); err != nil {
		return nil, fmt.Errorf("declare media route: %w", err)
	}
	if err := app.Build(); err != nil {
		return nil, fmt.Errorf("build application: %w", err)
	}
	return app, nil
}

func serveMedia(media Media) frank.Handler {
	return func(c *frank.Ctx) (err error) {
		id := c.Param("id")
		if !media.Allowed(c.Request, id) {
			return &frank.Failure{Status: http.StatusForbidden, Code: "forbidden", Public: "Forbidden"}
		}
		item, modified, err := media.Open(c.Request.Context(), id)
		if errors.Is(err, fs.ErrNotExist) {
			return &frank.Failure{Status: http.StatusNotFound, Code: "not_found", Public: "Not Found", Cause: err}
		}
		if err != nil {
			return fmt.Errorf("open media %q: %w", id, err)
		}
		defer func() {
			if closeErr := item.Close(); closeErr != nil {
				err = errors.Join(err, fmt.Errorf("close media %q: %w", id, closeErr))
			}
		}()
		c.Response.Header().Set("Cache-Control", "private, no-cache")
		http.ServeContent(c.Response, c.Request, "", modified, item)
		return nil
	}
}

type inertMedia struct{}

func (inertMedia) Allowed(*http.Request, string) bool { return false }

func (inertMedia) Open(context.Context, string) (io.ReadSeekCloser, time.Time, error) {
	return nil, time.Time{}, errors.New("inspection opens no media")
}

type memoryMedia map[string]string

func (memoryMedia) Allowed(r *http.Request, _ string) bool {
	return r.Header.Get("Authorization") == "Bearer reader"
}

func (m memoryMedia) Open(_ context.Context, id string) (io.ReadSeekCloser, time.Time, error) {
	content, ok := m[id]
	if !ok {
		return nil, time.Time{}, fs.ErrNotExist
	}
	return nopCloser{strings.NewReader(content)}, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), nil
}

type nopCloser struct{ io.ReadSeeker }

func (nopCloser) Close() error { return nil }

func Example_sharedConstructor() {
	assets, err := vite.NewDevelopment("http://127.0.0.1:5173")
	if err != nil {
		fmt.Println(err)
		return
	}

	inspected, err := NewApp(Services{Assets: assets, Media: inertMedia{}})
	if err != nil {
		fmt.Println(err)
		return
	}
	envelope, err := inspection.FromApp(context.Background(), inspected, ".")
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, route := range envelope.Routes {
		fmt.Println(route.Method, route.Pattern, route.Name)
	}

	served, err := NewApp(Services{Assets: assets, Media: memoryMedia{"talk": "Hello, Frank"}})
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, request := range []struct{ method, authorization, byteRange string }{
		{http.MethodGet, "Bearer reader", "bytes=0-4"},
		{http.MethodHead, "Bearer reader", ""},
		{http.MethodGet, "", ""},
	} {
		recorder := httptest.NewRecorder()
		r := httptest.NewRequest(request.method, "/media/talk", nil)
		r.Header.Set("Authorization", request.authorization)
		r.Header.Set("Range", request.byteRange)
		served.ServeHTTP(recorder, r)
		fmt.Printf("%s %d length=%s body=%q\n", request.method, recorder.Code, recorder.Header().Get("Content-Length"), recorder.Body.String())
	}

	// Output:
	// GET /assets/{path...} assets
	// GET /media/{id} media
	// GET 206 length=5 body="Hello"
	// HEAD 200 length=12 body=""
	// GET 403 length= body="{\"code\":\"forbidden\",\"message\":\"Forbidden\"}\n"
}

func ExampleNew() {
	app, err := frank.New()
	if err != nil {
		fmt.Println(err)
		return
	}
	home := func(c *frank.Ctx) error {
		link, err := app.Path("song.show", map[string]string{"id": "blue moon"})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(c.Response, "<a href=%q>Blue Moon</a>", link)
		return err
	}
	show := func(c *frank.Ctx) error {
		_, err := fmt.Fprintf(c.Response, "Song: %s", c.Param("id"))
		return err
	}
	if err := errors.Join(
		app.Get("/{$}", home, frank.Name("home")),
		app.Get("/songs/{id}", show, frank.Name("song.show")),
		app.Build(),
	); err != nil {
		fmt.Println(err)
		return
	}

	for _, path := range []string{"/", "/songs/blue%20moon"} {
		response := httptest.NewRecorder()
		app.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		fmt.Println(response.Code, response.Body)
	}

	// Output:
	// 200 <a href="/songs/blue%20moon">Blue Moon</a>
	// 200 Song: blue moon
}

func ExampleWithErrorHandler() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))
	page := template.Must(template.New("error").Parse("<h1>{{.}}</h1>\n"))
	app, err := frank.New(frank.WithErrorHandler(func(c *frank.Ctx, err error) {
		failed := logger.With("error", err)
		var viewErr *view.Error
		if errors.As(err, &viewErr) && viewErr != nil {
			failed = failed.With("reason", viewErr.Unwrap())
		}
		failed.ErrorContext(c.Request.Context(), "request failed")
		status, message := http.StatusInternalServerError, "Something went wrong"
		var failure *frank.Failure
		if errors.As(err, &failure) && failure.Status >= 400 && failure.Status <= 599 {
			status, message = failure.Status, failure.Public
		}
		c.Response.Header().Set("Content-Type", "text/html; charset=utf-8")
		c.Response.WriteHeader(status)
		if err := page.Execute(c.Response, message); err != nil {
			logger.ErrorContext(c.Request.Context(), "error page not sent", "error", err)
		}
	}))
	if err != nil {
		fmt.Println(err)
		return
	}
	pages, err := view.New(template.Must(template.New("song").Parse("<h1>{{.Title}}</h1>")))
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := errors.Join(
		app.Get("/songs", func(*frank.Ctx) error { return errors.New("open songs.db: disk full") }),
		app.Get("/songs/{id}", func(*frank.Ctx) error {
			return &frank.Failure{Status: http.StatusNotFound, Code: "no_song", Public: "No such song"}
		}),
		app.Get("/songs/new", func(c *frank.Ctx) error {
			return pages.Render(c.Response, http.StatusOK, "song", "Blue Moon")
		}),
		app.Build(),
	); err != nil {
		fmt.Println(err)
		return
	}
	for _, path := range []string{"/songs", "/songs/7", "/songs/new"} {
		recorder := httptest.NewRecorder()
		app.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		fmt.Print(recorder.Code, " ", recorder.Body)
	}

	// Output:
	// level=ERROR msg="request failed" error="open songs.db: disk full"
	// 500 <h1>Something went wrong</h1>
	// level=ERROR msg="request failed" error="No such song"
	// 404 <h1>No such song</h1>
	// level=ERROR msg="request failed" error="execute_failed: template \"song\" failed at song:1:6 in \"song\"; unwrap this error for the reason" reason="execute template: template: song:1:6: executing \"song\" at <.Title>: can't evaluate field Title in type string"
	// 500 <h1>Something went wrong</h1>
}

func ExampleApp_Build() {
	app, err := frank.New()
	if err != nil {
		fmt.Println(err)
		return
	}
	page := func(*frank.Ctx) error { return nil }
	if err := errors.Join(
		app.Get("/songs/{id}/edit", page, frank.Name("song")),
		app.Get("/songs/new/{step}", page, frank.Name("song")),
	); err != nil {
		fmt.Println(err)
		return
	}

	err = app.Build()
	lineNumbers := regexp.MustCompile(`\.go:\d+`)
	fmt.Println(lineNumbers.ReplaceAllString(err.Error(), ".go:LINE"))

	// Output:
	// frank build failed with 2 diagnostics:
	// example_test.go:LINE: duplicate_name: change or remove route name "song", because it is already used at example_test.go:LINE
	// example_test.go:LINE: route_conflict: route "GET /songs/new/{step}" conflicts with route "GET /songs/{id}/edit" at example_test.go:LINE; both match some paths and neither is more specific; change one of the patterns so that no path matches both
}
