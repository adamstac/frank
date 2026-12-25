# Front end

Keep the front end you love. Write it in TypeScript, React, Vue, Svelte or plain JavaScript, watch your changes appear as you save, and ship it with your Go server as one file.

This guide’s files are in [`_examples/setlist`](_examples/setlist). Run the commands under [Start a project](#start-a-project) before you copy them. Leave `_optional` out until you [add another page](#add-another-page).

## Is npm open or closed?

Open. Install packages with npm, import them as you always do, and build with [Vite](https://vite.dev). Go puts the result inside your program. The computer that runs it needs no Node, no npm and no `node_modules`.

Three parts share the work:

- **Vite** compiles TypeScript and components, bundles npm packages, and sends your changes to the browser while you work.
- **Frank** starts Vite next to your Go server, tells your page which files to load, and serves the built files.
- **You** add a short Vite config, a page template, and two small Go programs: one for development and one to ship. You can copy all of them from this page.

The edge is JavaScript that has to run on a server. Frank doesn’t run Node. Go sends the page, and your components draw inside it once the browser loads them. Anything people must see without JavaScript belongs in the Go template.

So Next.js, Nuxt, SvelteKit and Astro aren’t a fit here. They bring their own server or build, and we haven’t run them with Frank. The libraries most of them are built on do work: [pick yours](frameworks.md).

You don’t need npm at all, either. [Plain JavaScript and htmx](frameworks.md#no-build-step) work with no build step.

## What “supported” means

Frank has no code for any one framework. When this guide says something works, we built the app on this page with it. We checked hot reload in development, then the finished program, in Chromium, WebKit and Firefox.

We last did that on December 25, 2026, on macOS with Frank v0.3.3, Vite 8.4.6 and Node 24.14.0. [Frameworks](frameworks.md) lists every version. Other tools that build with Vite may work too. We just haven’t tried them.

## Start a project

You’ll build a setlist page in TypeScript. Using React, Vue, Svelte, Solid or Preact? Read this page first. [Frameworks](frameworks.md) then shows what changes: the front-end files, and for some templates the entry name in `setlist.go`. React also changes `page.html`, adds a field in `setlist.go`, and adds `refresh.go`.

Use Go 1.25 or newer and Node 24. Run these commands in an empty directory.

```sh Terminal
go mod init example.com/setlist
go get frankgo.dev/frank@v0.4.0
go get -tool frankgo.dev/frank/cmd/frank@v0.4.0
npm create -y vite@latest frontend -- --template vanilla-ts --no-interactive
cd frontend
npm install
rm -r src public index.html
cd ..
```

`npm create` makes Vite’s own TypeScript starter, and `-y` lets it download without asking first. The last lines remove its demo, because Go sends the page here.

## Write the front end

Save these four files under the paths shown.

```ts frontend/vite.config.ts
import { defineConfig } from "vite";

export default defineConfig({
  input: "src/main.ts",
  server: { origin: "http://127.0.0.1:5173" },
  build: { manifest: true },
});
```

- **input** is the file your page loads. Without it, Vite looks for an `index.html`.
- **server.origin** lets images and fonts load in development, when Vite and Go have different addresses.
- **build.manifest** writes the list of built files that Frank reads.

```ts frontend/src/songs.ts
export type Song = { title: string; year: number };

export function setlist(): Song[] {
  return JSON.parse(document.querySelector("#songs")!.textContent!);
}

export async function encore(): Promise<Song> {
  const response = await fetch("/api/encore");
  if (!response.ok) throw new Error(`No encore: ${response.status}`);
  return response.json();
}
```

```ts frontend/src/main.ts
import { encore, setlist, type Song } from "./songs";
import "./style.css";

const app = document.querySelector("#app")!;
const heading = document.createElement("h1");
const list = document.createElement("ol");
const button = document.createElement("button");

function add(song: Song) {
  const item = document.createElement("li");
  item.textContent = `${song.title}, ${song.year}`;
  list.append(item);
}

heading.textContent = "Tonight’s setlist";
button.textContent = "Encore";
button.addEventListener("click", async () => add(await encore()));
setlist().forEach(add);
app.append(heading, list, button);
```

```css frontend/src/style.css
body {
  max-width: 36rem;
  margin: 3rem auto;
  padding: 0 1rem;
  font-family: system-ui, sans-serif;
}

button {
  padding: 0.5rem 1rem;
}
```

## Send the page from Go

Save the app and its page next to `go.mod`.


```go setlist.go
package setlist

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"

	"frankgo.dev/frank"
	"frankgo.dev/frank/view"
	"frankgo.dev/frank/vite"
)

//go:embed page.html
var files embed.FS

type Song struct {
	Title string `json:"title"`
	Year  int    `json:"year"`
}

type page struct {
	Entry vite.Entry
	Songs []Song
}

func New(assets *vite.Assets) (*frank.App, error) {
	app, err := frank.New(frank.WithErrorHandler(func(c *frank.Ctx, err error) {
		slog.ErrorContext(c.Request.Context(), "request failed", "route", c.Request.Pattern, "error", err, "reason", errors.Unwrap(err))
	}))
	if err != nil {
		return nil, fmt.Errorf("create app: %w", err)
	}
	templates, err := template.ParseFS(files, "page.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	pages, err := view.New(templates)
	if err != nil {
		return nil, fmt.Errorf("prepare views: %w", err)
	}
	entry, err := assets.Entry("src/main.ts")
	if err != nil {
		return nil, fmt.Errorf("find the front end: %w", err)
	}
	home := page{
		Entry: entry,
		Songs: []Song{{"The Best Is Yet to Come", 1964}, {"Summer Wind", 1966}},
	}
	if err := errors.Join(
		app.Get("/{$}", func(c *frank.Ctx) error {
			return pages.Render(c.Response, http.StatusOK, "page.html", home)
		}),
		app.Get("/api/encore", encore),
		app.Get(vite.AssetPattern, assets.Handler()),
	); err != nil {
		return nil, fmt.Errorf("declare routes: %w", err)
	}
	if err := app.Build(); err != nil {
		return nil, fmt.Errorf("build routes: %w", err)
	}
	return app, nil
}

func encore(c *frank.Ctx) error {
	c.Response.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(c.Response).Encode(Song{"My Way", 1969})
}
```

```html page.html
<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Tonight’s setlist</title>
  {{range .Entry.Styles}}<link rel="stylesheet" href="{{.}}">
  {{end}}<script id="songs" type="application/json">{{.Songs}}</script>
  {{range .Entry.Scripts}}<script type="module" src="{{.}}"></script>
  {{end}}</head>
<body>
  <div id="app"></div>
</body>
</html>
```


`assets.Entry("src/main.ts")` answers one question: which scripts and styles does this page need? In development they come from Vite. In the finished program they’re the built files. The template prints whichever it gets, so your handlers never change. If a handler returns an error, `New` logs it with the reason, which can hold data your visitors sent. The [vite package](https://pkg.go.dev/frankgo.dev/frank@v0.4.0/vite) documents every function.

## Run it with hot reload

`frank dev` starts Go and Vite together. It needs macOS or Linux, and a small Go program that takes over the address Frank opened and finds out where Vite is.


```go cmd/dev/main.go
package main

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"time"

	"example.com/setlist"
	"frankgo.dev/frank/devlistener"
	"frankgo.dev/frank/vite"
)

func main() {
	if err := run(); err != nil {
		slog.Error("development server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	listener, adopted, err := devlistener.Adopt()
	if err != nil {
		return fmt.Errorf("adopt listener: %w", err)
	}
	if !adopted {
		return fmt.Errorf("start this command through frank dev")
	}
	address, err := url.Parse(os.Getenv("FRANK_DEV_VITE_URL"))
	if err != nil {
		return fmt.Errorf("read the Vite address: %w", err)
	}
	origin := address.Scheme + "://" + address.Host
	assets, err := vite.NewDevelopment(origin, vite.WithBase(address.Path+"/"))
	if err != nil {
		return fmt.Errorf("prepare the front end: %w", err)
	}
	app, err := setlist.New(assets)
	if err != nil {
		return fmt.Errorf("build setlist: %w", err)
	}
	ready := os.Getenv("FRANK_DEV_READY_TOKEN")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_frank/dev/ready", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "no-store")
		if _, err := io.WriteString(w, ready); err != nil {
			slog.Error("readiness response failed", "error", err)
		}
	})
	mux.Handle("/", app)
	server := http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	return server.Serve(listener)
}
```


```toml frank.toml
[dev]
server_package = "./cmd/dev"
server_origin = "http://127.0.0.1:8080"

[dev.vite]
directory = "frontend"
origin = "http://127.0.0.1:5173"
```

```sh Terminal
go tool frank dev --project-root .
```

Wait for `frank: ready:` and open [the setlist](http://127.0.0.1:8080/). That’s your Go server, and it’s the address to use. Leave Vite’s own address alone.

While it runs, a page on any other port of your computer can read the files in `frontend` through Vite. Vite also follows links there that lead outside your project. Don’t keep private files, or links to them, in that folder.

Change a color in `style.css` and save. The page updates without a reload. Saving `main.ts` reloads the page. With a framework, saving a component updates it in place.

`frank dev` builds your Go code once, when it starts. After you change a `.go` file or `page.html`, press Control-C and run it again.

## Ship one binary

Three more files turn this into a program you can copy to a server. The first goes inside `frontend` and embeds what Vite builds.


```go frontend/embed.go
package frontend

import "embed"

//go:embed all:dist
var Files embed.FS
```

```go headers.go
package setlist

import "net/http"

func SecureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy",
			"default-src 'none'; script-src 'self'; style-src 'self'; "+
				"img-src 'self' data:; font-src 'self' data:; connect-src 'self'; "+
				"form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}
```

```go cmd/serve/main.go
package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"example.com/setlist"
	"example.com/setlist/frontend"
	"frankgo.dev/frank/vite"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	assets, err := vite.NewProduction(frontend.Files, "dist")
	if err != nil {
		return fmt.Errorf("read the front end build: %w", err)
	}
	app, err := setlist.New(assets)
	if err != nil {
		return fmt.Errorf("build setlist: %w", err)
	}
	server := &http.Server{
		Addr:              "127.0.0.1:8080",
		Handler:           setlist.SecureHeaders(app),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       time.Minute,
	}
	return server.ListenAndServe()
}
```


The `all:` in `embed.go` matters. Vite writes its list of files in a folder named `.vite`, and Go skips names that start with a dot unless you ask for them.

Build the front end first, then Go.

```sh Terminal
npm run build --prefix frontend &&
go build -o setlist ./cmd/serve &&
./setlist
```

The `&&` stops at the first step that fails, so a failed build doesn’t ship the old front end.

Open [the setlist](http://127.0.0.1:8080/) again. This time one file is serving everything. Copy `setlist` to an empty folder and run it there: the page, the script and the styles are all inside.

The program runs on the kind of computer it was built for. For a common Linux server, build it with `GOOS=linux GOARCH=amd64 go build -o setlist ./cmd/serve`. The program listens on `127.0.0.1:8080`, so only that computer can reach it until you change the address in `cmd/serve/main.go` or put a proxy in front.

When the front end changes, run both builds again. Go embeds whatever is in `dist` at that moment, so an old build ships without a warning. The starter’s `.gitignore` keeps `dist` and `node_modules` out of Git, so on a fresh copy `cmd/serve` won’t compile until you’ve run `npm ci` and `npm run build` in `frontend`. `frank dev` needs only `npm ci`.

## Before you put it online

Browsers and shared caches keep these files for up to a year, so a mistake here can last.

- **nginx:** add `proxy_http_version 1.1;` and `proxy_set_header Connection "";`. Before version 1.29.7, nginx talks to your app in HTTP/1.0, where a download that stops partway looks complete. A browser can then keep half a script.
- **Cookies:** have middleware that sets them skip `/assets/`. A shared cache could store one visitor’s cookie with a file and send it to someone else.
- **Compression with a timeout:** put the timeout on the outside, as in `http.TimeoutHandler(compress(app), timeout, "")`. The other way around, a request for part of a file can get a compressed piece instead.

## Pass data from Go

The page carries its data in this line:

```html page.html
<script id="songs" type="application/json">{{.Songs}}</script>
```

`html/template` sees that the script holds JSON. It encodes the Go value and escapes it for that spot, so a title that contains `</script>` stays text. The browser never runs this block. Your code reads it with `JSON.parse`, as `setlist` does in `songs.ts`.

Three things to know:

- **Everyone can read it.** It’s in the page source. Send only the fields the page needs.
- **A nil slice becomes `null`.** Start with `[]Song{}` if your component expects a list.
- **A value that can’t become JSON still gets a 200.** This happens when a number is `NaN` or a `MarshalJSON` method returns an error. Go puts the error’s text in the page, where everyone can read it, and `JSON.parse` fails. If your data could do that, call `json.Marshal` in the handler, return its error, and pass the result to the page as a `json.RawMessage`.

A `data-` attribute works too, but there Go prints the value its own way. Turn it into JSON with `json.Marshal` first and pass the string.

## Call your Go routes

`fetch("/api/encore")` goes to your Go server in development and in the finished program. The page came from Go, so its paths belong to Go. There’s no proxy to set up and no second address to keep in the code.

The `Song` types in Go and TypeScript are separate. If you rename a field in one, rename it in the other. For routes that change something, use POST and [refuse posts from other sites](forms.md#refuse-posts-from-other-sites).

## Check types and tests

Vite removes types without checking them, so hot reload shows a page even when TypeScript would object. `npm run build` runs `tsc` first in this starter, and a type error stops the build. While you work, check in your editor, or run `npx tsc --noEmit` in `frontend`. That command is for this starter. With a framework it can miss errors, so use the one in [your framework’s section](frameworks.md).

The Go test needs no Node and no build.


```go setlist_test.go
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
```


```sh Terminal
go test .
```

`go test ./...` also compiles `cmd/serve`, so run it after `npm run build`.

## Add another page

Give each page its own entry. Create `frontend/src/admin.ts` with a line such as `document.querySelector("#app")!.textContent = "Admin";`, then list both files in `vite.config.ts`:

```ts frontend/vite.config.ts
  input: ["src/main.ts", "src/admin.ts"],
```

This Go file adds a route that loads the second one. If your framework’s entry has another ending, such as `src/admin.tsx`, use that name in both places. With React, the new page also needs [one more field](frameworks.md#react).


```go admin.go
package setlist

import (
	"fmt"
	"net/http"

	"frankgo.dev/frank"
	"frankgo.dev/frank/view"
	"frankgo.dev/frank/vite"
)

func addAdmin(app *frank.App, pages *view.Renderer, assets *vite.Assets) error {
	entry, err := assets.Entry("src/admin.ts")
	if err != nil {
		return fmt.Errorf("find the admin front end: %w", err)
	}
	return app.Get("/admin", func(c *frank.Ctx) error {
		return pages.Render(c.Response, http.StatusOK, "page.html", page{Entry: entry})
	})
}
```


Call it in `New`, on a new line above `app.Get("/api/encore", encore)`:

```go setlist.go
		addAdmin(app, pages, assets),
```

Restart `frank dev` and open [the admin page](http://127.0.0.1:8080/admin). Vite puts code that both pages share in a file of its own, and Frank serves that too.

Watch out if two pages import the same CSS file, such as one from a package. In the finished program it can load after your own stylesheet, so it wins when two rules are equally specific. In development yours wins. To keep the order the same, load the shared file with `@import` at the top of each page’s own CSS file.

## Add images and fonts

Keep them in `frontend/src` and import them, or point to them from CSS with `url()`. Vite gives each one a name that changes with its contents, and Frank lets browsers cache it for a year.

```ts frontend/src/main.ts
import logo from "./logo.svg";
```

Vite leaves files in its `public` folder out of its list, so Frank doesn’t serve them. The one exception is a file in `public/assets` that a built script names. For a fixed address such as `/favicon.svg` or `/robots.txt`, [embed the file and give it a route](views.md#serve-the-stylesheet).

Web workers need one more step in development, because browsers refuse to start one from another address. In the finished program they work as they are. To use one while you work, let Vite pass everything else to Go, and open [Vite’s address](http://127.0.0.1:5173/) instead:

```ts frontend/vite.config.ts
  server: {
    origin: "http://127.0.0.1:5173",
    cors: false,
    proxy: { "^/(?!_frank/dev/)": "http://127.0.0.1:8080" },
  },
```

Without `cors: false`, a page on any other port of your computer could read your app’s answers through Vite. With it, scripts load only at Vite’s address, so the page at Go’s address stays blank.

## Know what the headers allow

`headers.go` sends one Content Security Policy. Every setup on this page and on [Frameworks](frameworks.md) ran with it. The browser loads scripts, styles, fonts and data from your own server and nowhere else. `data:` is allowed for images and fonts, because Vite puts small ones straight into the code.

If your page calls another service, or loads a font, style or script from another site, add that address to `connect-src`, `font-src`, `style-src` or `script-src`. The browser’s console names whatever it blocked.

Some npm packages, such as styled-components and MUI, write their own styles into the page. The policy blocks those. If a package you use needs it, and only then, change `style-src 'self'` in `headers.go` to `style-src 'self' 'unsafe-inline'`. You give up some protection: if someone finds a way to put their own HTML into your page, they could restyle it or hide parts of it. Scripts are still limited to your own files.

A `style="…"` attribute written in HTML needs the same change. So can one in a Vue, Svelte or Solid template, because those builds may turn it into HTML. Check the finished program in Firefox too, which can hide a style that Chrome and Safari still show. Styles that JavaScript sets through `element.style`, as React’s `style` prop does, don’t.

`cmd/dev` doesn’t send these headers, because Vite’s hot reload needs more than they allow. Open the finished program before you ship, so you see what your visitors will.

## Fix common problems

- **The page is blank in development.** Open the browser’s console. If it says “can’t detect preamble”, add [React’s development script](frameworks.md#react), and set `Refresh` in every route that loads React. If it couldn’t load a file such as `src/main.ts`, the name in `assets.Entry` is wrong. Use the name of your entry file, the same as in `input`.
- **The finished program stops with `unknown_entry`.** The name in `assets.Entry` must match `input` exactly, such as `src/main.tsx`. `frank dev` doesn’t stop for this. It shows a blank page instead.
- **The server stops with `invalid_manifest`.** Check `build.manifest` in the Vite config and `all:` in `embed.go`, then build the front end again.
- **Go says `pattern all:dist: no matching files found`.** Run `npm run build` in `frontend` first.
- **`frank dev` stops with `address_in_use`.** Another program has port 8080 or 5173. To move Vite, change the port in both `frank.toml` and `server.origin`. To move Go, change `server_origin`.
- **A file under `/assets/` gets an empty 404, and nothing is logged.** Being in `dist` isn’t enough. Frank serves only files that Vite’s list or a built script names, so a source map gets a 404. `assets.Handler()` answers that itself and never calls your error handler. After you ship a new build, a page that’s still open can ask for a file from the old one, and a reload fixes it. In development every `/assets/` address does this, because the files come from Vite.
- **Images are missing in development.** Check `server.origin`.

Next, [choose a framework](frameworks.md), or see [local development](development.md) for more about `frank dev`.
