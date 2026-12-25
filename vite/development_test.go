package vite_test

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"frankgo.dev/frank/vite"
)

func requireError(t *testing.T, err error, code vite.Code) {
	t.Helper()
	var failure *vite.Error
	if !errors.As(err, &failure) || failure.Code != code {
		t.Fatalf("error = %v, want a *vite.Error with code %s", err, code)
	}
	if want := string(code) + ": " + failure.Message; err.Error() != want {
		t.Fatalf("text = %q, want %q", err.Error(), want)
	}
}

func developmentAssets(t *testing.T, options ...vite.DevelopmentOption) *vite.Assets {
	t.Helper()
	assets, err := vite.NewDevelopment("http://localhost:5173/", options...)
	if err != nil {
		t.Fatal(err)
	}
	return assets
}

func TestDevelopmentOriginMustBePlain(t *testing.T) {
	for name, origin := range map[string]string{
		"user":            "http://someone@localhost:5173",
		"password":        "http://someone:hunter2@localhost:5173",
		"query":           "http://localhost:5173?token=hunter2",
		"empty query":     "http://localhost:5173/?",
		"fragment":        "http://localhost:5173#hunter2",
		"path":            "http://localhost:5173/app/",
		"double slash":    "http://localhost:5173//",
		"no slashes":      "http:localhost:5173",
		"other scheme":    "ws://localhost:5173",
		"port only":       "http://:5173",
		"unreadable port": "http://localhost:port",
	} {
		t.Run(name, func(t *testing.T) {
			assets, err := vite.NewDevelopment(origin)
			requireError(t, err, "invalid_origin")
			if assets != nil {
				t.Error("assets returned with an error")
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("text %q contains a private value", err)
			}
		})
	}
}

func TestDevelopmentRefusesNilOption(t *testing.T) {
	assets, err := vite.NewDevelopment("http://localhost:5173", vite.WithBase("/app/"), nil)
	requireError(t, err, "invalid_state")
	if assets != nil {
		t.Error("assets returned with an error")
	}
}

func TestDevelopmentEntryPutsTheClientFirst(t *testing.T) {
	tests := []struct {
		name    string
		options []vite.DevelopmentOption
		prefix  string
	}{
		{"no base", nil, "http://localhost:5173/"},
		{"base", []vite.DevelopmentOption{vite.WithBase("/my app/")}, "http://localhost:5173/my%20app/"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			entry, err := developmentAssets(t, test.options...).Entry("web/50% off.ts")
			if err != nil {
				t.Fatal(err)
			}
			want := vite.Entry{
				Scripts: []string{test.prefix + "@vite/client", test.prefix + "web/50%25%20off.ts"},
				Styles:  []string{},
			}
			if !reflect.DeepEqual(entry, want) {
				t.Errorf("entry = %#v, want %#v", entry, want)
			}
		})
	}
}

func TestDevelopmentServesNoAssets(t *testing.T) {
	app, logs := assetApp(t, developmentAssets(t))
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		t.Run(method, func(t *testing.T) {
			requireMiss(t, request(app, method, "/assets/app.js", nil))
		})
	}
	if logs.Len() != 0 {
		t.Errorf("misses were logged: %s", logs)
	}
}
