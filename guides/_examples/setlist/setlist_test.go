package setlist

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"frankgo.dev/frank/vite"
)

func TestPage(t *testing.T) {
	assets, err := vite.NewDevelopment("http://127.0.0.1:5173")
	if err != nil {
		t.Fatal(err)
	}
	app, err := New(assets)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/":           `<script id="songs" type="application/json">[{"title":"The Best Is Yet to Come","year":1964}`,
		"/api/encore": `{"title":"My Way","year":1969}`,
	} {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s returned %d %s", path, rec.Code, rec.Body)
		}
	}
}
