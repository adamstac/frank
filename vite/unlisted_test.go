package vite

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"testing"

	"frankgo.dev/frank"
)

func assetApp(t *testing.T, assets *Assets, middleware ...frank.Middleware) *frank.App {
	t.Helper()
	app, err := frank.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Use(middleware...); err != nil {
		t.Fatal(err)
	}
	if err := app.Get(AssetPattern, assets.Handler()); err != nil {
		t.Fatal(err)
	}
	if err := app.Build(); err != nil {
		t.Fatal(err)
	}
	return app
}

func servedFiles(t *testing.T, outputDir string) (served, refused []string) {
	t.Helper()
	assets, err := NewProduction(fixtures, outputDir)
	if err != nil {
		t.Fatal(err)
	}
	app := assetApp(t, assets)
	root := path.Join(outputDir, "assets")
	err = fs.WalkDir(fixtures, root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name = strings.TrimPrefix(name, root+"/")
		response := httptest.NewRecorder()
		app.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/assets/"+escapePath(name), nil))
		if response.Code == http.StatusOK {
			served = append(served, name)
		} else {
			refused = append(refused, name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return served, refused
}

func TestRealWorkerBuildsAreServed(t *testing.T) {
	for _, tc := range []struct {
		dir    string
		served []string
	}{
		{"testdata/vite7/workers", []string{"main-BmSn9yuu.js", "my worker (1)-CgJNiWF2.js", "nested-C_4_ecT-.js", "picture-DI8b0nTG.svg", "worker-Bdzg6A0f.js"}},
		{"testdata/vite8/workers", []string{"main-Bbnd7-wd.js", "my worker (1)-BnH1sVp5.js", "nested-Ii2Y7NXn.js", "picture-DI8b0nTG.svg", "worker-ByM4pajX.js"}},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			served, refused := servedFiles(t, tc.dir)
			if !slices.Equal(served, tc.served) {
				t.Errorf("served %q, want %q", served, tc.served)
			}
			if len(refused) != 4 || slices.ContainsFunc(refused, func(name string) bool { return !strings.HasSuffix(name, ".map") }) {
				t.Errorf("refused %q, want the four source maps", refused)
			}
		})
	}
}

func TestUnlistedFilesNeedTheirFullNameInAnAllowedScript(t *testing.T) {
	_, refused := servedFiles(t, "testdata/names/dist")

	want := []string{
		"after.js",
		"app.js",
		"app.js.map",
		"bad.js",
		"bare.js",
		"css-only.js",
		"equals.js",
		"stale.js",
		"start.js",
	}
	if !slices.Equal(refused, want) {
		t.Errorf("refused %q, want %q", refused, want)
	}
}

func TestOnlyListedFilesAreCachedForAYear(t *testing.T) {
	for _, tc := range []struct{ name, dir, file, cache string }{
		{"listed", "testdata/vite7/workers", "main-BmSn9yuu.js", cacheAYear},
		{"listed worker", "testdata/vite8/workers", "worker-ByM4pajX.js", cacheAYear},
		{"named, with a hash", "testdata/vite7/workers", "worker-Bdzg6A0f.js", "no-cache"},
		{"named, without a hash", "testdata/names/dist", "my-app.js", "no-cache"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets, err := NewProduction(fixtures, tc.dir)
			if err != nil {
				t.Fatal(err)
			}
			response := serve(t, assets, http.MethodGet, tc.file)
			if got := response.Header().Get("Cache-Control"); response.Code != http.StatusOK || got != tc.cache {
				t.Errorf("status %d, Cache-Control %q, want 200 and %q", response.Code, got, tc.cache)
			}
		})
	}
}
