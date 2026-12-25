package guestbook

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func newSite(t *testing.T) (http.Handler, *MemoryStore) {
	t.Helper()
	store := &MemoryStore{}
	app, err := New(store, slog.New(slog.NewTextHandler(t.Output(), nil)))
	if err != nil {
		t.Fatal(err)
	}
	return SecureHeaders(app), store
}

func formRequest(name, text string) *http.Request {
	form := url.Values{"name": {name}, "text": {text}}
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func send(t *testing.T, site http.Handler, r *http.Request, status int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	site.ServeHTTP(w, r)
	if w.Code != status {
		t.Errorf("%s %s returned %d, want %d", r.Method, r.URL, w.Code, status)
	}
	for _, name := range []string{"Content-Security-Policy", "X-Content-Type-Options", "Referrer-Policy"} {
		if w.Header().Get(name) == "" {
			t.Errorf("%s %s has no %s header", r.Method, r.URL, name)
		}
	}
	return w
}

func checkSaved(t *testing.T, store *MemoryStore, want int) {
	t.Helper()
	messages, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != want {
		t.Errorf("store has %d messages, want %d", len(messages), want)
	}
}

func TestSign(t *testing.T) {
	site, store := newSite(t)
	w := send(t, site, formRequest("Ada", "<b>Hello</b>"), http.StatusSeeOther)
	if got := w.Header().Get("Location"); got != "/" {
		t.Errorf("redirected to %q, want /", got)
	}
	checkSaved(t, store, 1)
	w = send(t, site, httptest.NewRequest(http.MethodGet, "/", nil), http.StatusOK)
	if want := "<strong>Ada</strong>: &lt;b&gt;Hello&lt;/b&gt;"; !strings.Contains(w.Body.String(), want) {
		t.Errorf("page does not contain %q:\n%s", want, w.Body)
	}
}

func TestSignRejectsInvalidInput(t *testing.T) {
	long := strings.Repeat("é", maxTextRunes+1)
	for _, tc := range []struct {
		name, visitor, text string
		problem, kept       string
	}{
		{"no name", " ", "Hello", "Enter your name.", `value="Hello"`},
		{"no message", "Ada", " ", "Enter your message.", `value="Ada"`},
		{"long message", "Ada", long, "Keep your message to 200 characters or fewer.", `value="` + long + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site, store := newSite(t)
			w := send(t, site, formRequest(tc.visitor, tc.text), http.StatusUnprocessableEntity)
			for _, want := range []string{tc.problem, tc.kept} {
				if !strings.Contains(w.Body.String(), want) {
					t.Errorf("page does not contain %q:\n%s", want, w.Body)
				}
			}
			checkSaved(t, store, 0)
		})
	}
}

func TestSignRefusesOtherSites(t *testing.T) {
	for header, value := range map[string]string{
		"Sec-Fetch-Site": "cross-site",
		"Origin":         "https://other.example",
	} {
		t.Run(header, func(t *testing.T) {
			site, store := newSite(t)
			r := formRequest("Ada", "Hello")
			r.Header.Set(header, value)
			send(t, site, r, http.StatusForbidden)
			checkSaved(t, store, 0)
		})
	}
}

func TestUnknownPath(t *testing.T) {
	site, _ := newSite(t)
	w := send(t, site, httptest.NewRequest(http.MethodGet, "/missing", nil), http.StatusNotFound)
	if !strings.Contains(w.Body.String(), "<h1>Page not found</h1>") {
		t.Errorf("not the custom page:\n%s", w.Body)
	}
}

func TestWrongMethod(t *testing.T) {
	site, _ := newSite(t)
	send(t, site, httptest.NewRequest(http.MethodDelete, "/", nil), http.StatusMethodNotAllowed)
}

type brokenStore struct{}

func (brokenStore) Add(context.Context, Message) error {
	return errors.New("disk is full")
}

func (brokenStore) List(context.Context) ([]Message, error) {
	return nil, errors.New("disk is full")
}

func TestBrokenStore(t *testing.T) {
	var logs strings.Builder
	app, err := New(brokenStore{}, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	w := send(t, SecureHeaders(app), httptest.NewRequest(http.MethodGet, "/", nil), http.StatusInternalServerError)
	if want := "<p>Something went wrong. Please try again.</p>"; !strings.Contains(w.Body.String(), want) {
		t.Errorf("page does not contain %q:\n%s", want, w.Body)
	}
	if strings.Contains(w.Body.String(), "disk is full") {
		t.Errorf("page shows the cause:\n%s", w.Body)
	}
	if !strings.Contains(logs.String(), "disk is full") {
		t.Errorf("log does not have the cause:\n%s", &logs)
	}
}
