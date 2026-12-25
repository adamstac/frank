package inspection_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExampleAppServesPlainText(t *testing.T) {
	app, err := newApp()
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	app.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/songs/%3Cscript%3E", nil))
	if got := response.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" || response.Body.String() != "<script>\n" {
		t.Errorf("Content-Type=%q body=%q", got, response.Body.String())
	}
}
