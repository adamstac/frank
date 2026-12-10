package frank_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"frankgo.dev/frank"
	"frankgo.dev/frank/inspection"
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
