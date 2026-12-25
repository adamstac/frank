package vite

import (
	"bytes"
	"html/template"
	"net/http"
	"net/http/httptest"
	"testing"
)

func mustProduction(t *testing.T, outputDir string) *Assets {
	t.Helper()
	assets, err := NewProduction(fixtures, outputDir)
	if err != nil {
		t.Fatal(err)
	}
	return assets
}

func TestExclamationMarksStayAsViteWritesThem(t *testing.T) {
	const source = "src/a!b.ts"
	development, err := NewDevelopment("http://127.0.0.1:5173", WithBase("/x!y/"))
	if err != nil {
		t.Fatal(err)
	}
	production := mustProduction(t, "testdata/bang/dist")
	page := template.Must(template.New("").Parse(`{{range .Styles}}<link href="{{.}}">{{end}}{{range .Scripts}}<script src="{{.}}"></script>{{end}}`))
	for _, tc := range []struct {
		name   string
		assets *Assets
		want   string
	}{
		{"development", development, `<script src="http://127.0.0.1:5173/x!y/@vite/client"></script><script src="http://127.0.0.1:5173/x!y/src/a!b.ts"></script>`},
		{"production", production, `<link href="/assets/a!b-A.css"><script src="/assets/a!b-A.js"></script>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry, err := tc.assets.Entry(source)
			if err != nil {
				t.Fatal(err)
			}
			var html bytes.Buffer
			if err := page.Execute(&html, entry); err != nil {
				t.Fatal(err)
			}
			if html.String() != tc.want {
				t.Errorf("html = %s, want %s", &html, tc.want)
			}
		})
	}
	for _, path := range []string{"/assets/a!b-A.js", "/assets/a%21b-A.js"} {
		response := httptest.NewRecorder()
		assetApp(t, production).ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Errorf("%s: status %d", path, response.Code)
		}
	}
}
