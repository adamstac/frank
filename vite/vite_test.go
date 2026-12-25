package vite

import (
	"embed"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"frankgo.dev/frank"
)

//go:embed all:testdata
var fixtures embed.FS

func TestDevelopmentEntryAndHandler(t *testing.T) {
	for _, origin := range []string{"http://127.0.0.1:5173", "http://127.0.0.1:5173/"} {
		assets, err := NewDevelopment(origin)
		if err != nil {
			t.Fatal(err)
		}
		entry, err := assets.Entry("frontend/my entry.ts")
		if err != nil {
			t.Fatal(err)
		}
		want := Entry{Scripts: []string{"http://127.0.0.1:5173/@vite/client", "http://127.0.0.1:5173/frontend/my%20entry.ts"}, Styles: []string{}}
		if !reflect.DeepEqual(entry, want) {
			t.Fatalf("entry=%#v", entry)
		}
		response := serve(t, assets, http.MethodGet, "anything.js")
		if response.Code != http.StatusNotFound || response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("development response=%d headers=%v", response.Code, response.Header())
		}
	}
}

func TestDevelopmentRejectsUnsafeOriginsAndSources(t *testing.T) {
	for _, origin := range []string{"", "//localhost:5173", "ftp://localhost", "http://", "http://:5173", "https://:443/", "http://user:pass@localhost", "http://localhost/base", "http://localhost/?query", "http://localhost/#fragment", "javascript:alert(1)"} {
		if _, err := NewDevelopment(origin); viteCode(err) != CodeInvalidOrigin {
			t.Errorf("origin %q error=%v", origin, err)
		}
	}
	assets, err := NewDevelopment("https://vite.example.test")
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"", ".", "/main.ts", "../main.ts", "a/../main.ts", "a\\main.ts", "main.ts?x", "main.ts#x", "a//b"} {
		if _, err := assets.Entry(source); viteCode(err) != CodeInvalidSource {
			t.Errorf("source %q error=%v", source, err)
		}
	}
}

func TestDevelopmentTrustedBaseValidationAndEscaping(t *testing.T) {
	for _, base := range []string{"", "relative/", "/missing", "//double/", "/a//b/", "/a/./b/", "/a/../b/", "/a\\b/", "/a?b/", "/a#b/", "/a\x00b/", string([]byte{'/', 0xff, '/'})} {
		if _, err := NewDevelopment("http://127.0.0.1:5173", WithBase(base)); viteCode(err) != CodeInvalidState {
			t.Errorf("base %q error=%v", base, err)
		}
	}
	for _, base := range []string{"/", "/_frank/dev/launch/"} {
		assets, err := NewDevelopment("http://127.0.0.1:5173", WithBase(base))
		if err != nil {
			t.Fatal(err)
		}
		entry, err := assets.Entry("frontend/my entry%25.ts")
		if err != nil {
			t.Fatal(err)
		}
		prefix := "http://127.0.0.1:5173" + strings.TrimSuffix(base, "/") + "/"
		want := Entry{Scripts: []string{prefix + "@vite/client", prefix + "frontend/my%20entry%2525.ts"}, Styles: []string{}}
		if !reflect.DeepEqual(entry, want) {
			t.Fatalf("base=%q entry=%#v want=%#v", base, entry, want)
		}
	}
	assets, err := NewDevelopment("http://127.0.0.1:5173", WithBase("/base with space/%2e/"))
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := assets.Entry("main.ts")
	if entry.Scripts[0] != "http://127.0.0.1:5173/base%20with%20space/%252e/@vite/client" {
		t.Fatalf("base escaping=%q", entry.Scripts[0])
	}
}

func TestManifestRejectsInvalidUTF8(t *testing.T) {
	if _, err := decodeManifest("dist/.vite/manifest.json", []byte("{\"entry\":{\"file\":\"assets/main-\xff.js\"}}")); viteCode(err) != CodeInvalidManifest {
		t.Fatalf("error=%v", err)
	}
}

func TestProductionEntryResolutionAndCopies(t *testing.T) {
	assets := validAssets(t)
	entry, err := assets.Entry("frontend/main.ts")
	if err != nil {
		t.Fatal(err)
	}
	want := Entry{Scripts: []string{"/assets/main-A.js"}, Styles: []string{"/assets/common-A.css", "/assets/shared-A.css", "/assets/entry-A.css"}}
	if !reflect.DeepEqual(entry, want) {
		t.Fatalf("entry=%#v", entry)
	}
	entry.Scripts[0] = "mutated"
	repeated, err := assets.Entry("frontend/main.ts")
	if err != nil || repeated.Scripts[0] != want.Scripts[0] {
		t.Fatalf("defensive entry=%#v error=%v", repeated, err)
	}
	if _, err := assets.Entry("_shared.js"); viteCode(err) != CodeUnknownEntry {
		t.Fatalf("non-entry error=%v", err)
	}
	if _, err := assets.Entry("missing.ts"); viteCode(err) != CodeUnknownEntry {
		t.Fatalf("missing error=%v", err)
	}
}

func TestProductionURLsAreServedAtRootAssetPath(t *testing.T) {
	assets := validAssets(t)
	entry, err := assets.Entry("frontend/main.ts")
	if err != nil {
		t.Fatal(err)
	}
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Get(AssetPattern, assets.Handler()); err != nil {
		t.Fatal(err)
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	urls := append(append([]string(nil), entry.Scripts...), entry.Styles...)
	if len(urls) == 0 {
		t.Fatal("entry has no URLs")
	}
	for _, assetURL := range urls {
		if !strings.HasPrefix(assetURL, "/assets/") || strings.Contains(assetURL, "://") {
			t.Errorf("production URL %q is not a root /assets/ path", assetURL)
		}
		response := httptest.NewRecorder()
		app.ServeHTTP(response, httptest.NewRequest(http.MethodGet, assetURL, nil))
		if response.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", assetURL, response.Code)
		}
		response = httptest.NewRecorder()
		app.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/app"+assetURL, nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("GET /app%s = %d, want 404 because production assets are not mounted under a prefix", assetURL, response.Code)
		}
	}
}

func TestProductionConstructionFailures(t *testing.T) {
	tests := []struct {
		dir  string
		code Code
	}{
		{"", CodeInvalidState},
		{".", CodeInvalidState},
		{"../dist", CodeInvalidState},
		{"testdata/no-manifest/dist", CodeInvalidManifest},
		{"testdata/malformed/dist", CodeInvalidManifest},
		{"testdata/trailing/dist", CodeInvalidManifest},
		{"testdata/missing/dist", CodeMissingOutput},
		{"testdata/bad-reference/dist", CodeInvalidManifest},
		{"testdata/bad-path/dist", CodeInvalidManifest},
	}
	for _, test := range tests {
		t.Run(test.dir, func(t *testing.T) {
			if _, err := NewProduction(fixtures, test.dir); viteCode(err) != test.code {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestProductionHandlerAllowlistHeadersAndHead(t *testing.T) {
	assets := validAssets(t)
	response := serve(t, assets, http.MethodGet, "main-A.js")
	if response.Code != http.StatusOK || response.Body.String() != "import \"./shared-A.js\";\n" || response.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" || response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Header().Get("Content-Type") == "" {
		t.Fatalf("asset=%d headers=%v body=%q", response.Code, response.Header(), response.Body.String())
	}
	response = serve(t, assets, http.MethodHead, "main-A.js")
	if response.Code != http.StatusOK || response.Body.Len() != 0 {
		t.Fatalf("head=%d body=%q", response.Code, response.Body.String())
	}
	for _, name := range []string{"unlisted.txt", "../main-A.js", "", ".vite/manifest.json"} {
		response = serve(t, assets, http.MethodGet, name)
		if response.Code != http.StatusNotFound || response.Header().Get("Cache-Control") != "no-store" || response.Body.Len() != 0 {
			t.Errorf("name=%q response=%d headers=%v body=%q", name, response.Code, response.Header(), response.Body.String())
		}
	}
	for _, name := range []string{"shared-A.js", "cycle-A.js", "lazy-A.js", "entry-A.css", "shared-A.css", "common-A.css", "logo-A.svg", "lazy-A.txt", "other-A.js"} {
		if response := serve(t, assets, http.MethodGet, name); response.Code != http.StatusOK {
			t.Errorf("allowlisted %q status=%d", name, response.Code)
		}
	}
}

func TestHandlersAreSafeAndConcurrent(t *testing.T) {
	var zero Assets
	if err := zero.Handler()(nil); viteCode(err) != CodeInvalidState {
		t.Fatalf("zero handler error=%v", err)
	}
	assets := validAssets(t)
	writer := &shortWriter{}
	request := httptest.NewRequest(http.MethodGet, "/assets/main-A.js", nil)
	request.SetPathValue("path", "main-A.js")
	if err := assets.Handler()(&frank.Ctx{Response: writer, Request: request}); viteCode(err) != CodeWriteFailed || writer.status != http.StatusOK {
		t.Fatalf("write error=%v status=%d", err, writer.status)
	}
	var group sync.WaitGroup
	for i := 0; i < 50; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			if response := serve(t, assets, http.MethodGet, "main-A.js"); response.Code != http.StatusOK {
				t.Errorf("status=%d", response.Code)
			}
		}()
	}
	group.Wait()
}

func validAssets(t *testing.T) *Assets {
	t.Helper()
	assets, err := NewProduction(fixtures, "testdata/valid/dist")
	if err != nil {
		t.Fatal(err)
	}
	return assets
}

func serve(t *testing.T, assets *Assets, method, pathValue string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	request := httptest.NewRequest(method, "/assets/"+pathValue, nil)
	request.SetPathValue("path", pathValue)
	if err := assets.Handler()(&frank.Ctx{Response: response, Request: request}); err != nil {
		t.Fatal(err)
	}
	return response
}

func viteCode(err error) Code {
	var typed *Error
	if errors.As(err, &typed) {
		return typed.Code
	}
	return ""
}

type shortWriter struct {
	header http.Header
	status int
}

func (w *shortWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}
func (w *shortWriter) WriteHeader(status int)    { w.status = status }
func (w *shortWriter) Write([]byte) (int, error) { return 1, io.ErrShortWrite }
