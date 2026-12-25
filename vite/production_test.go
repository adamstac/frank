package vite_test

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"frankgo.dev/frank"
	"frankgo.dev/frank/vite"
)

//go:embed all:testdata
var builds embed.FS

func productionAssets(t *testing.T) *vite.Assets {
	t.Helper()
	assets, err := vite.NewProduction(builds, "testdata/escaped")
	if err != nil {
		t.Fatal(err)
	}
	return assets
}

func assetApp(t *testing.T, assets *vite.Assets) (*frank.App, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	app, err := frank.New(frank.WithLogger(slog.New(slog.NewTextHandler(logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Get("/assets/{path...}", assets.Handler()); err != nil {
		t.Fatal(err)
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	return app, logs
}

func request(app http.Handler, method, target string, header http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	for name, values := range header {
		r.Header[name] = values
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	return w
}

func requireMiss(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	sent := w.Result()
	if sent.StatusCode != http.StatusNotFound || w.Body.Len() != 0 {
		t.Errorf("response = %d %q, want an empty 404", sent.StatusCode, w.Body.String())
	}
	if sent.Header.Get("Cache-Control") != "no-store" || sent.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers = %v", sent.Header)
	}
}

func TestAssetPatternIsStable(t *testing.T) {
	if vite.AssetPattern != "/assets/{path...}" {
		t.Errorf("AssetPattern = %q", vite.AssetPattern)
	}
}

func TestProductionEntryListsOnlyWhatThePageNeeds(t *testing.T) {
	tests := []struct {
		source string
		want   vite.Entry
	}{
		{"app.ts", vite.Entry{
			Scripts: []string{"/assets/app%20100%25.js"},
			Styles:  []string{"/assets/icons.css", "/assets/menu.css", "/assets/table.css", "/assets/sub%20dir/a+b&%2541.css"},
		}},
		{"plain.ts", vite.Entry{Scripts: []string{"/assets/plain.js"}, Styles: []string{}}},
	}
	for _, test := range tests {
		t.Run(test.source, func(t *testing.T) {
			got, err := productionAssets(t).Entry(test.source)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("entry = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestProductionEntryIsSafeToShare(t *testing.T) {
	want, err := productionAssets(t).Entry("app.ts")
	if err != nil {
		t.Fatal(err)
	}

	assets := productionAssets(t)
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			entry, err := assets.Entry("app.ts")
			if err != nil || !reflect.DeepEqual(entry, want) {
				t.Errorf("entry = %#v, %v, want %#v", entry, err, want)
				return
			}
			entry.Scripts[0], entry.Styles[0] = "changed", "changed"
		})
	}
	group.Wait()
}

func TestEntryRefusals(t *testing.T) {
	production, development := productionAssets(t), developmentAssets(t)
	type refusal struct {
		name   string
		assets *vite.Assets
		source string
		code   vite.Code
	}
	tests := []refusal{
		{"nil assets", nil, "app.ts", "invalid_state"},
		{"zero assets", &vite.Assets{}, "app.ts", "invalid_state"},
		{"absent", production, "absent.ts", "unknown_entry"},
		{"other case", production, "App.ts", "unknown_entry"},
		{"static chunk", production, "_menu.js", "unknown_entry"},
		{"dynamic chunk", production, "chart.ts", "unknown_entry"},
	}
	for _, source := range []string{"", ".", "/app.ts", "../app.ts", "web/../app.ts", "web//app.ts", `web\app.ts`, "app.ts?v=1", "app.ts#top", "app\x00.ts", "app\xff.ts"} {
		tests = append(tests,
			refusal{"production " + source, production, source, "invalid_source"},
			refusal{"development " + source, development, source, "invalid_source"})
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			entry, err := test.assets.Entry(test.source)
			requireError(t, err, test.code)
			if !reflect.DeepEqual(entry, vite.Entry{}) {
				t.Errorf("entry = %#v, want none", entry)
			}
		})
	}
}

func TestProductionRefusesBrokenBuilds(t *testing.T) {
	tests := []struct {
		dir   string
		code  vite.Code
		cause error
	}{
		{"", "invalid_state", nil},
		{".", "invalid_state", nil},
		{"/testdata/escaped", "invalid_state", nil},
		{"testdata/escaped/", "invalid_state", nil},
		{"testdata/../testdata/escaped", "invalid_state", nil},
		{"testdata/absent", "invalid_manifest", fs.ErrNotExist},
		{"testdata/escaped/assets", "invalid_manifest", fs.ErrNotExist},
		{"testdata/refused/empty", "invalid_manifest", nil},
		{"testdata/refused/wrong-type", "invalid_manifest", nil},
		{"testdata/refused/second-document", "invalid_manifest", nil},
		{"testdata/refused/no-file", "invalid_manifest", nil},
		{"testdata/bad-reference/dist", "invalid_manifest", nil},
		{"testdata/refused/unknown-dynamic-import", "invalid_manifest", nil},
		{"testdata/refused/script-outside-assets", "invalid_manifest", nil},
		{"testdata/refused/style-outside-assets", "invalid_manifest", nil},
		{"testdata/refused/asset-outside-assets", "invalid_manifest", nil},
		{"testdata/refused/unsafe-name", "invalid_manifest", nil},
		{"testdata/missing/dist", "missing_output", fs.ErrNotExist},
		{"testdata/refused/missing-style", "missing_output", fs.ErrNotExist},
		{"testdata/refused/missing-asset", "missing_output", fs.ErrNotExist},
		{"testdata/refused/folder", "missing_output", nil},
	}
	for _, test := range tests {
		t.Run(test.dir, func(t *testing.T) {
			assets, err := vite.NewProduction(builds, test.dir)
			requireError(t, err, test.code)
			if test.cause != nil && !errors.Is(err, test.cause) {
				t.Errorf("cause %v is not reachable", test.cause)
			}
			if assets != nil {
				t.Error("assets returned with an error")
			}
		})
	}
	t.Run("decoding cause", func(t *testing.T) {
		_, err := vite.NewProduction(builds, "testdata/refused/wrong-type")
		var cause *json.UnmarshalTypeError
		if !errors.As(err, &cause) {
			t.Errorf("error = %v, want a reachable *json.UnmarshalTypeError", err)
		}
	})
}

func TestAppServesTheURLsFromEntry(t *testing.T) {
	assets := productionAssets(t)
	app, _ := assetApp(t, assets)
	entry, err := assets.Entry("app.ts")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct{ url, file, contentType string }{
		{entry.Scripts[0], "app 100%.js", "javascript"},
		{entry.Styles[3], "sub dir/a+b&%41.css", "text/css"},
		{"/assets/chart.css", "chart.css", "text/css"},
		{"/assets/noextension", "noextension", "application/octet-stream"},
		{"/assets/data.frankunknown", "data.frankunknown", "application/octet-stream"},
	}
	for _, test := range tests {
		t.Run(test.file, func(t *testing.T) {
			want, err := builds.ReadFile("testdata/escaped/assets/" + test.file)
			if err != nil {
				t.Fatal(err)
			}
			get := request(app, http.MethodGet, test.url, nil)
			sent := get.Result()
			if sent.StatusCode != http.StatusOK || !bytes.Equal(get.Body.Bytes(), want) {
				t.Errorf("GET %s = %d %q, want 200 %q", test.url, sent.StatusCode, get.Body.String(), want)
			}
			if got := sent.Header.Get("Content-Type"); !strings.Contains(got, test.contentType) {
				t.Errorf("Content-Type = %q, want %s", got, test.contentType)
			}
			if sent.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" || sent.Header.Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("headers = %v", sent.Header)
			}
			head := request(app, http.MethodHead, test.url, nil)
			if head.Code != http.StatusOK || head.Body.Len() != 0 || !reflect.DeepEqual(head.Result().Header, sent.Header) {
				t.Errorf("HEAD = %d %v %q, want the headers of GET and no body", head.Code, head.Result().Header, head.Body.String())
			}
		})
	}
}

func TestAppMissesAreQuietAndNotCached(t *testing.T) {
	app, logs := assetApp(t, productionAssets(t))
	for _, target := range []string{"/assets/", "/assets/absent.js", "/assets/sub%20dir", "/assets/plain%252Ejs", "/assets/plain.js%00"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(method+" "+target, func(t *testing.T) {
				requireMiss(t, request(app, method, target, nil))
			})
		}
	}
	if logs.Len() != 0 {
		t.Errorf("misses were logged: %s", logs)
	}
}

func TestUninitializedAssetsGiveAnOpaqueError(t *testing.T) {
	for name, assets := range map[string]*vite.Assets{"nil": nil, "zero": {}} {
		t.Run(name, func(t *testing.T) {
			writer := &countingWriter{header: http.Header{}}
			requireError(t, serve(assets, writer), "invalid_state")
			if writer.calls != 0 {
				t.Errorf("writer was called %d times", writer.calls)
			}
			app, logs := assetApp(t, assets)
			response := request(app, http.MethodGet, "/assets/app.js", nil)
			if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "invalid_state") {
				t.Errorf("response = %d %q, want an opaque 500", response.Code, response.Body.String())
			}
			if logs.Len() == 0 {
				t.Error("the failure was not logged")
			}
		})
	}
}

type countingWriter struct {
	header   http.Header
	calls    int
	writeErr error
}

func (w *countingWriter) Header() http.Header {
	w.calls++
	return w.header
}

func (w *countingWriter) WriteHeader(int) { w.calls++ }

func (w *countingWriter) Write([]byte) (int, error) {
	w.calls++
	return 0, w.writeErr
}

func serve(assets *vite.Assets, w http.ResponseWriter) error {
	r := httptest.NewRequest(http.MethodGet, "/assets/plain.js", nil)
	r.SetPathValue("path", "plain.js")
	return assets.Handler()(&frank.Ctx{Response: w, Request: r})
}

func TestWriteFailureKeepsItsCausePrivate(t *testing.T) {
	closed := errors.New("private connection cause")
	err := serve(productionAssets(t), &countingWriter{header: http.Header{}, writeErr: closed})
	requireError(t, err, "write_failed")
	if !errors.Is(err, closed) || strings.Contains(err.Error(), closed.Error()) {
		t.Errorf("error = %v, want the cause reachable but not in the text", err)
	}
}

func TestNilErrorIsSafe(t *testing.T) {
	var failure *vite.Error
	if text := failure.Error(); !strings.Contains(text, "vite.Error") {
		t.Errorf("text = %q, want the type's name", text)
	}
	if cause := failure.Unwrap(); cause != nil {
		t.Errorf("cause = %v", cause)
	}
}
