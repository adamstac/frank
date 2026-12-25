# Forms and middleware

Build a guestbook with one form. You’ll check what people send, refuse posts from other sites, add security headers, and show your own 404 and error pages.

This guide’s files are in [`_examples/guestbook`](_examples/guestbook).

## Start a project

Use Go 1.25 or newer. The check for posts from other sites arrived in that release. Run these commands in an empty directory.

```sh Terminal
go mod init example.com/guestbook
go get frankgo.dev/frank@v0.4.0
```

This page shows seven files. Save each one under the path shown above it. The app runs once all seven are in place.

## Draw the form

This file holds three templates: the form with its messages, the 404 page, and the error page.


```html page.html
{{define "form"}}<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Guestbook</title>
</head>
<body>
  <h1>Guestbook</h1>
  <form method="post" action="/">
    <p>
      <label for="name">Name</label><br>
      <input id="name" name="name" autocomplete="name" value="{{.Entry.Name}}"
        {{- if .NameError}} aria-invalid="true" aria-describedby="name-error"{{end}}>
    </p>
    {{with .NameError}}<p id="name-error">{{.}}</p>{{end}}
    <p>
      <label for="text">Message</label><br>
      <input id="text" name="text" value="{{.Entry.Text}}"
        {{- if .TextError}} aria-invalid="true" aria-describedby="text-error"{{end}}>
    </p>
    {{with .TextError}}<p id="text-error">{{.}}</p>{{end}}
    <button>Sign the guestbook</button>
  </form>
  <h2>Messages</h2>
  <ul>
    {{range .Messages}}<li><strong>{{.Name}}</strong>: {{.Text}}</li>
    {{else}}<li>No messages yet.</li>
    {{end}}
  </ul>
</body>
</html>{{end}}

{{define "not-found"}}<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Page not found</title>
</head>
<body>
  <h1>Page not found</h1>
  <p><a href="/">Go to the guestbook</a></p>
</body>
</html>{{end}}

{{define "error"}}<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>That didn’t work</title>
</head>
<body>
  <h1>That didn’t work</h1>
  <p>{{.}}</p>
  <p><a href="/">Go to the guestbook</a></p>
</body>
</html>{{end}}
```


Each input has a label. When a field has a problem, the page shows a message below it. `aria-invalid` marks the field, and `aria-describedby` points to the message so a screen reader reads them together.

The inputs leave out `required`. That attribute only asks the browser to check, and anyone can send a request without your page. The check in your handler is the one that counts. Without `required`, you can send an empty form and watch that check work. You can add it later to save people a trip.

`html/template` escapes every value, so a message that contains HTML shows up as text.

## Handle the post

Start with a place to keep messages. The app only needs the two methods in `Store`. This one keeps messages in memory and loses them when the program stops. Swap in a database by writing the same two methods.


```go store.go
package guestbook

import (
	"context"
	"slices"
	"sync"
)

// Message is one entry in the guestbook.
type Message struct {
	Name, Text string
}

// Store keeps the guestbook's messages.
type Store interface {
	Add(ctx context.Context, message Message) error
	List(ctx context.Context) ([]Message, error)
}

// MemoryStore keeps messages until the program stops. Its zero value is ready
// to use.
type MemoryStore struct {
	mu       sync.Mutex
	messages []Message
}

// Add saves a message after the earlier ones.
func (s *MemoryStore) Add(_ context.Context, message Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, message)
	return nil
}

// List returns a copy of the messages, oldest first.
func (s *MemoryStore) List(context.Context) ([]Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.messages), nil
}
```


Web servers handle requests at the same time. The mutex keeps two of them from changing the list at once, and `List` returns a copy so nobody reads the list while it changes.

Now build the app. `New` takes the store and the logger as arguments. A test can pass its own, and nothing is hidden in a global variable.


```go guestbook.go
// Package guestbook is a small web app built around one form.
package guestbook

import (
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"frankgo.dev/frank"
	"frankgo.dev/frank/view"
)

const (
	maxFormBytes = 64 << 10
	maxNameRunes = 50
	maxTextRunes = 200
)

//go:embed page.html
var files embed.FS

type guestbook struct {
	app    *frank.App
	logger *slog.Logger
	pages  *view.Renderer
	store  Store
}

type formPage struct {
	Entry                Message
	NameError, TextError string
	Messages             []Message
}

// New builds the app. It needs a place to keep messages and a logger.
func New(store Store, logger *slog.Logger) (*frank.App, error) {
	if store == nil || logger == nil {
		return nil, errors.New("create guestbook: a store and a logger are required")
	}
	templates, err := template.ParseFS(files, "page.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	pages, err := view.New(templates)
	if err != nil {
		return nil, fmt.Errorf("prepare views: %w", err)
	}
	g := &guestbook{logger: logger, pages: pages, store: store}
	app, err := frank.New(frank.WithLogger(logger), frank.WithErrorHandler(g.fail))
	if err != nil {
		return nil, fmt.Errorf("create app: %w", err)
	}
	g.app = app
	if err := errors.Join(
		app.Use(http.NewCrossOriginProtection().Handler),
		app.Get("/{$}", g.home, frank.Name("home")),
		app.Post("/{$}", g.sign, frank.Name("sign")),
		app.Get("/{path...}", g.notFound, frank.Name("not-found")),
	); err != nil {
		return nil, fmt.Errorf("declare routes: %w", err)
	}
	if err := app.Build(); err != nil {
		return nil, fmt.Errorf("build routes: %w", err)
	}
	return app, nil
}

func (g *guestbook) home(c *frank.Ctx) error {
	return g.showForm(c, http.StatusOK, formPage{})
}

func (g *guestbook) sign(c *frank.Ctx) error {
	c.Request.Body = http.MaxBytesReader(c.Response, c.Request.Body, maxFormBytes)
	if err := c.Request.ParseForm(); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return &frank.Failure{
				Status: http.StatusRequestEntityTooLarge,
				Code:   "form_too_large",
				Public: "That message is too long to send.",
				Cause:  err,
			}
		}
		return &frank.Failure{
			Status: http.StatusBadRequest,
			Code:   "unreadable_form",
			Public: "The form could not be read.",
			Cause:  err,
		}
	}
	entry := Message{
		Name: strings.TrimSpace(c.Request.PostForm.Get("name")),
		Text: strings.TrimSpace(c.Request.PostForm.Get("text")),
	}
	page := formPage{
		Entry:     entry,
		NameError: checkField("name", entry.Name, maxNameRunes),
		TextError: checkField("message", entry.Text, maxTextRunes),
	}
	if page.NameError != "" || page.TextError != "" {
		return g.showForm(c, http.StatusUnprocessableEntity, page)
	}
	if err := g.store.Add(c.Request.Context(), entry); err != nil {
		return fmt.Errorf("save message: %w", err)
	}
	home, err := g.app.Path("home", nil)
	if err != nil {
		return fmt.Errorf("build home link: %w", err)
	}
	http.Redirect(c.Response, c.Request, home, http.StatusSeeOther)
	return nil
}

func (g *guestbook) notFound(c *frank.Ctx) error {
	return g.pages.Render(c.Response, http.StatusNotFound, "not-found", nil)
}

func (g *guestbook) showForm(c *frank.Ctx, status int, page formPage) error {
	messages, err := g.store.List(c.Request.Context())
	if err != nil {
		return fmt.Errorf("list messages: %w", err)
	}
	page.Messages = messages
	return g.pages.Render(c.Response, status, "form", page)
}

func checkField(label, value string, limit int) string {
	if value == "" {
		return fmt.Sprintf("Enter your %s.", label)
	}
	if utf8.RuneCountInString(value) > limit {
		return fmt.Sprintf("Keep your %s to %d characters or fewer.", label, limit)
	}
	return ""
}
```


Follow a post through `sign`:

- **Limit the size.** `http.MaxBytesReader` stops reading after 64 KB, so nobody can fill your memory with one request.
- **Check the fields.** A bad value gets the same page again with status 422. The page keeps what the person typed and says what to fix.
- **Save, then redirect.** A good post gets a 303. That status tells the browser to load the next page with a GET, so a reload doesn’t send the form twice. `app.Path` builds the link from the route’s name.

The form posts to `/`, the same path that shows it. After a mistake, the address bar still says `/`, and opening that address again shows the form. Had the form posted to its own path, such as `/sign`, opening that address would show the 404 page.

An unreadable form returns a `frank.Failure` with status 400, and one that’s too large returns 413. `Public` is what the visitor reads. `Cause` stays private. For any other problem, the handler returns an ordinary error. You’ll [turn them all into a page](#log-errors-and-show-a-page) below.

Always set `Status`, `Code`, and `Public` on a `frank.Failure`. `Status` must be from 400 to 599. If any of them is missing or out of range, Frank treats the error as unknown: its log line and its own JSON say 500.

## Refuse posts from other sites

Another site can put a form on its page that posts to yours. The visitor’s browser may send your site’s cookies along with it, so the post looks like something they meant to do. This line in `New` refuses it:

`app.Use(http.NewCrossOriginProtection().Handler)`

`app.Use` adds middleware, which is code that runs before your handler. This one comes from Go’s standard library. It reads the `Sec-Fetch-Site` header that current browsers send. If that’s missing, it compares the `Origin` header with your host. A post from another origin gets a 403 and never reaches `sign`. That includes posts from your own subdomains. The 403 is plain text, and `SetDenyHandler` on the same value lets you show your own page. These refusals aren’t logged, because the middleware answers before any handler runs.

Know what it lets through:

- **GET, HEAD, and OPTIONS always pass.** Never save, change, or delete anything in a GET handler.
- **Requests with neither header pass.** Tools such as curl don’t send them. This protects people using a browser. It doesn’t check who is calling.
- **It doesn’t know your site’s real name.** It compares `Origin` with the request’s `Host`, so a request passes when both name the same unknown host. In an attack called DNS rebinding, another site points its own name at your server or your computer, and its posts then pass. If your app has to resist that, also refuse any `Host` that isn’t on your own list.

## Add headers to every response

These headers tell the browser to be strict with your pages.


```go headers.go
package guestbook

import "net/http"

// SecureHeaders adds browser security headers to every response from next.
func SecureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy",
			"default-src 'none'; form-action 'self'; "+
				"base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}
```


- **Content-Security-Policy** starts by blocking everything, including scripts, styles, and images. Forms can only post to your own site, and no other site can show your page in a frame. When you add a stylesheet, allow it with `style-src 'self'`.
- **X-Content-Type-Options** stops the browser from guessing a file’s type.
- **Referrer-Policy** keeps your page addresses from other sites. Avoid `no-referrer` here. It can make a browser send `Origin: null` with your own form, and the check above may then refuse it.

This middleware goes on differently. `app.Use` wraps each route you declare, so it doesn’t run when no route matches and Frank answers with its own 404 or 405. That’s fine for the check on posts, because only a route can change anything. Headers belong on every response, so the server wraps the finished app instead: `guestbook.SecureHeaders(app)`.

## Show your own 404

The route `GET /{path...}` matches any path that no other route does. Its handler, `notFound`, renders your page with status 404. It’s a route like any other, so `app.Use` middleware runs on it.

It has two limits:

- **It only answers GET and HEAD.** A POST to an unknown path still gets Frank’s plain 405, without your `app.Use` middleware. The headers from `SecureHeaders` are still there.
- **It hides some 405s.** If a path only accepts POST, a GET to it would normally get a 405. With this route in place, it gets your 404 page.

## Log errors and show a page

When a handler returns an error, two people need to hear about it. You need the cause, and the visitor needs a page that makes sense. `New` passes this method to `frank.WithErrorHandler`, and Frank calls it once for each error a handler returns.


```go errors.go
package guestbook

import (
	"errors"
	"net/http"

	"frankgo.dev/frank"
	"frankgo.dev/frank/view"
)

func (g *guestbook) fail(c *frank.Ctx, err error) {
	g.logError(c, "request failed", err)
	status, message := http.StatusInternalServerError, "Something went wrong. Please try again."
	var failure *frank.Failure
	if errors.As(err, &failure) && failure != nil {
		status, message = failure.Status, failure.Public
	}
	if err := g.pages.Render(c.Response, status, "error", message); err != nil {
		g.logError(c, "error page failed", err)
	}
}

func (g *guestbook) logError(c *frank.Ctx, event string, err error) {
	logger := g.logger.With("route", c.Request.Pattern, "error", err)
	var viewErr *view.Error
	if errors.As(err, &viewErr) && viewErr != nil {
		logger = logger.With("reason", viewErr.Unwrap())
	}
	logger.ErrorContext(c.Request.Context(), event)
}
```


The visitor sees `Public` from a `frank.Failure`, or the plain message for anything else. `fail` uses `Status` and `Public` without checking them. If `Public` is empty, the page has no message. If `Status` is 0, the page can’t be sent, so the visitor gets Frank’s JSON with status 500. The check for `nil` is there because `errors.As` also succeeds with a nil `*frank.Failure`. `fail` doesn’t use the store, because the store may be what failed. The cause only goes to your log. Keep passwords and other private data out of your error text, because this logs it.

`New` also passes your logger to Frank with `frank.WithLogger`. Without it, and because this app has an error handler, Frank writes no log lines for these errors. With it, Frank writes one `handler_error` line per error, with the method, route, and status. Outside `frank dev`, that line leaves out the cause, so `fail` logs it. That’s why one failure writes two lines.

What `fail` does with the response decides what the visitor gets:

- **It writes a page.** The visitor gets that page.
- **It writes nothing.** Frank sends a short JSON error. That’s the fallback when the error page itself is broken.
- **The response had already started.** It’s too late to change it, so `fail` can only log.

`Render` finishes a page before it sends any of it. If a template fails, the visitor never gets half a page, and the error page can take its place. The text of a `Render` error doesn’t say what was wrong with the template, so `logError` adds the reason. The reason can hold data your visitors sent, so keep the log private.

If you write a page yourself and fail partway, visitors get that part as if it were the whole page. Build the page first, or panic with `http.ErrAbortHandler` to cut the connection.

Two limits to know:

- **It only covers errors that handlers return.** It doesn’t run for a panic, an error inside middleware, or Frank’s built-in 404s, 405s, and redirects.
- **Middleware must not send anything before it calls the next handler.** Setting headers is fine. If it has already sent part of a response, your error page is added to the end of that. Both pieces of middleware here follow this rule.

## Set server timeouts

An `http.Server` has no time limits until you set them. A few slow or stuck clients could then hold connections open until your server runs out.


```go cmd/serve/main.go
package main

import (
	"log/slog"
	"net/http"
	"os"
	"time"

	"example.com/guestbook"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	app, err := guestbook.New(&guestbook.MemoryStore{}, logger)
	if err != nil {
		logger.Error("guestbook could not start", "error", err)
		os.Exit(1)
	}
	server := &http.Server{
		Addr:              "127.0.0.1:8080",
		Handler:           guestbook.SecureHeaders(app),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       time.Minute,
	}
	err = server.ListenAndServe()
	logger.Error("guestbook stopped", "error", err)
	os.Exit(1)
}
```


- **ReadHeaderTimeout** drops a client that sends its headers too slowly.
- **ReadTimeout** covers the whole request, including the form. It stops a body that trickles in.
- **WriteTimeout** starts once the headers are read and covers the rest, through the end of the response. It stops a client that won’t finish reading. It doesn’t stop your handler, so give slow work its own limit.
- **IdleTimeout** closes a connection that’s waiting for another request.

Raise the limits if you accept large uploads or send large files. Control-C stops this server at once, and `server.Shutdown` is how you let current requests finish first.

## Run and test it

These tests send requests through `SecureHeaders(app)`, the same handler the server uses. Each response is checked for the security headers too.


```go guestbook_test.go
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
```


```sh Terminal
go test ./...
go run ./cmd/serve
```

Open [the guestbook](http://127.0.0.1:8080/). Send the empty form first, then sign it. Reload the page and your message is there once.

From another terminal, send the requests a browser wouldn’t.

```sh Second terminal
curl -i -d 'name=Ada&text=Hello' http://127.0.0.1:8080/
curl -i -d 'name=Ada' http://127.0.0.1:8080/
curl -i -d 'name=Ada&text=Hello' -H 'Sec-Fetch-Site: cross-site' http://127.0.0.1:8080/
curl -i http://127.0.0.1:8080/missing
curl -i -X DELETE http://127.0.0.1:8080/
curl -i -d 'name=%zz' http://127.0.0.1:8080/
```

In order, you’ll see:

1. **303** with `Location: /`. The message is saved.
2. **422** with the form, the name still filled in, and “Enter your message.”
3. **403**. Nothing is saved.
4. **404** with your own page.
5. **405** from Frank, with the security headers.
6. **400** with your error page, because `%zz` isn’t valid in a form. The first terminal shows both log lines.

## Before you put it online

The checks above cover one request at a time. This guestbook also keeps every message in memory and shows all of them on one page, so anyone can make both grow by posting again and again. Before strangers can reach it:

- **Keep the messages in a database.** They’re gone when this program stops.
- **Show a page of them at a time,** and set a most you’ll keep.
- **Limit how often one visitor can post.** Your proxy or host may do this for you.
