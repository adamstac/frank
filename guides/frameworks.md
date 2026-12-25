# Frameworks

Use the framework you already know. Each section shows only what changes from the front end guide.

The app under [No build step](#no-build-step) is in [`_examples/plain`](_examples/plain). React’s `refresh.go` is in [`_examples/setlist/_optional`](_examples/setlist/_optional).

## Swap in your framework

Start with [the front end guide](frontend.md#start-a-project) and change three things:

1. In `npm create vite`, use the template name from your framework’s section below.
2. Replace `vite.config.ts` and `src/main.ts` with the files shown here. Keep `songs.ts` and `style.css`.
3. If the first file has a new name, such as `src/main.tsx`, use that name in `setlist.go` too.

Everything in `cmd`, `frank.toml`, the headers and the build commands stay the same. React also changes `page.html`, adds a field in `setlist.go`, and adds `refresh.go`.

We ran every version below on December 25, 2026 with Frank v0.3.3, Vite 8.4.6 and Node 24.14.0 on macOS: hot reload through `frank dev`, then the finished program with its security headers, in Chromium 160, WebKit 27.2 and Firefox 162. The starters came from `create-vite` 9.4.2 with `typescript` 7.1.2, or 6.0.3 for Vue and Svelte. Frank isn’t affiliated with any of these projects.

## React

Template `react-ts`. We ran React 19.3.1 with `@vitejs/plugin-react` 6.4.0.

```ts frontend/vite.config.ts
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [react()],
  input: "src/main.tsx",
  server: { origin: "http://127.0.0.1:5173" },
  build: { manifest: true },
});
```

```tsx frontend/src/main.tsx
import { createRoot } from "react-dom/client";
import App from "./App";
import "./style.css";

createRoot(document.querySelector("#app")!).render(<App />);
```

```tsx frontend/src/App.tsx
import { useState } from "react";
import { encore, setlist } from "./songs";

export default function App() {
  const [songs, setSongs] = useState(setlist);

  async function playEncore() {
    const song = await encore();
    setSongs((current) => [...current, song]);
  }

  return (
    <>
      <h1>Tonight’s setlist</h1>
      <ol>
        {songs.map((song, i) => <li key={i}>{song.title}, {song.year}</li>)}
      </ol>
      <button onClick={playEncore}>Encore</button>
    </>
  );
}
```

React needs one more thing. In development, its plugin expects a short script on the page before your code runs. Vite adds it when Vite sends the page. Here Go sends the page, so you add it. Without it, the page stays blank and the console says “can’t detect preamble”.

Save this file next to `setlist.go`. It finds the script’s address in development and returns nothing in the finished program.


```go refresh.go
package setlist

import "frankgo.dev/frank/vite"

func refreshURL(assets *vite.Assets) string {
	entry, err := assets.Entry("@react-refresh")
	if err != nil {
		return ""
	}
	return entry.Scripts[len(entry.Scripts)-1]
}
```


In `setlist.go`, add a `Refresh` field to `page`, fill it in, and use the new entry name:

```go setlist.go
type page struct {
	Entry   vite.Entry
	Refresh string
	Songs   []Song
}
```

```go setlist.go
	entry, err := assets.Entry("src/main.tsx")
```

```go setlist.go
	home := page{
		Entry:   entry,
		Refresh: refreshURL(assets),
		Songs:   []Song{{"The Best Is Yet to Come", 1964}, {"Summer Wind", 1966}},
	}
```

In `page.html`, put this just above the line that starts with `{{range .Entry.Scripts}}`:

```html page.html
  {{with .Refresh}}<script type="module">
    import RefreshRuntime from "{{.}}";
    RefreshRuntime.injectIntoGlobalHook(window);
    window.$RefreshReg$ = () => {};
    window.$RefreshSig$ = () => (type) => type;
    window.__vite_plugin_react_preamble_installed__ = true;
  </script>{{end}}
```

Every page that loads React needs `Refresh`. If you [add another page](frontend.md#add-another-page), its entry can be `src/admin.tsx`. Give its component another name, such as `AdminPage.tsx`, because a Mac treats `Admin.tsx` and `admin.tsx` as one file.

```ts frontend/vite.config.ts
  input: ["src/main.tsx", "src/admin.tsx"],
```

Change these two lines of `admin.go` to match:

```go admin.go
	entry, err := assets.Entry("src/admin.tsx")
```

```go admin.go
		return pages.Render(c.Response, http.StatusOK, "page.html", page{Entry: entry, Refresh: refreshURL(assets)})
```

Save a component and it updates in place, with its state kept. Add a hook such as `useState` and its state starts over. `npm run build` checks types first. While you work, run `npx tsc -b` in `frontend`.

## Vue

Template `vue-ts`. We ran Vue 3.5.48 with `@vitejs/plugin-vue` 6.1.2.

```ts frontend/vite.config.ts
import vue from "@vitejs/plugin-vue";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [vue()],
  input: "src/main.ts",
  server: { origin: "http://127.0.0.1:5173" },
  build: { manifest: true },
});
```

```ts frontend/src/main.ts
import { createApp } from "vue";
import App from "./App.vue";
import "./style.css";

createApp(App).mount("#app");
```

```vue frontend/src/App.vue
<script setup lang="ts">
import { ref } from "vue";
import { encore, setlist } from "./songs";

const songs = ref(setlist());

async function playEncore() {
  songs.value.push(await encore());
}
</script>

<template>
  <h1>Tonight’s setlist</h1>
  <ol>
    <li v-for="song in songs">{{ song.title }}, {{ song.year }}</li>
  </ol>
  <button @click="playEncore">Encore</button>
</template>
```

Nothing changes in Go. Change a component’s template and it updates in place, with its state kept. Change its script and it updates without a page reload, but its state starts over. The state can also start over when the template first uses something the script imports. `npm run build` checks types with `vue-tsc` first. While you work, run `npx vue-tsc -b` in `frontend`.

Go templates and Vue both use `{{ }}`. Keep Vue’s in `.vue` files and they never meet.

## Svelte

Template `svelte-ts`. We ran Svelte 5.63.0 with `@sveltejs/vite-plugin-svelte` 7.4.0.

```ts frontend/vite.config.ts
import { svelte } from "@sveltejs/vite-plugin-svelte";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [svelte()],
  input: "src/main.ts",
  server: { origin: "http://127.0.0.1:5173" },
  build: { manifest: true },
});
```

```ts frontend/src/main.ts
import { mount } from "svelte";
import App from "./App.svelte";
import "./style.css";

mount(App, { target: document.querySelector("#app")! });
```

```svelte frontend/src/App.svelte
<script lang="ts">
  import { encore, setlist } from "./songs";

  let songs = $state(setlist());

  async function playEncore() {
    songs.push(await encore());
  }
</script>

<h1>Tonight’s setlist</h1>
<ol>
  {#each songs as song}
    <li>{song.title}, {song.year}</li>
  {/each}
</ol>
<button onclick={playEncore}>Encore</button>
```

Nothing changes in Go. Save a component and it updates without a page reload, but its state starts over. This template’s `npm run build` doesn’t check types. Run `npm run check` in `frontend` for that.

## Solid

Template `solid-ts`. We ran Solid 2.0.6 with `@solidjs/vite-plugin` 3.0.1. Its first file is `src/index.tsx`, so use `assets.Entry("src/index.tsx")` in `setlist.go`.

```ts frontend/vite.config.ts
import solid from "@solidjs/vite-plugin";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [solid()],
  input: "src/index.tsx",
  server: { origin: "http://127.0.0.1:5173" },
  build: { manifest: true },
});
```

```tsx frontend/src/index.tsx
import { render } from "@solidjs/web";
import App from "./App";
import "./style.css";

render(() => <App />, document.querySelector("#app")!);
```

```tsx frontend/src/App.tsx
import { createSignal, For } from "solid-js";
import { encore, setlist } from "./songs";

export default function App() {
  const [songs, setSongs] = createSignal(setlist());

  async function playEncore() {
    const song = await encore();
    setSongs((current) => [...current, song]);
  }

  return (
    <>
      <h1>Tonight’s setlist</h1>
      <ol>
        <For each={songs()}>{(song) => <li>{song.title}, {song.year}</li>}</For>
      </ol>
      <button onClick={playEncore}>Encore</button>
    </>
  );
}
```

Save a component and it updates without a page reload, but its state starts over. `npm run build` checks types first. While you work, run `npx tsc -b` in `frontend`.

## Preact

Template `preact-ts`. We ran Preact 11.3.0 with `@preact/preset-vite` 2.10.6. Use `assets.Entry("src/main.tsx")` in `setlist.go`. Preact doesn’t need React’s development script.

```ts frontend/vite.config.ts
import preact from "@preact/preset-vite";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [preact()],
  input: "src/main.tsx",
  server: { origin: "http://127.0.0.1:5173" },
  build: { manifest: true },
});
```

```tsx frontend/src/main.tsx
import { render } from "preact";
import App from "./App";
import "./style.css";

render(<App />, document.querySelector("#app")!);
```

`App.tsx` is [the React one](#react) with a different first line:

```tsx frontend/src/App.tsx
import { useState } from "preact/hooks";
```

Save a component and it updates in place, with its state kept. Add a hook such as `useState` and its state starts over. `npm run build` checks types first. While you work, run `npx tsc -b` in `frontend`.

## Plain JavaScript

Template `vanilla`. Use the same files as TypeScript with the types taken out, and name them `.js`. In `vite.config.js` and `setlist.go`, the entry is `src/main.js`.

## Tailwind CSS

Tailwind works with any setup above. We ran Tailwind CSS 4.3.5 with plain TypeScript. In `frontend`:

```sh Terminal
npm install tailwindcss @tailwindcss/vite
```

```ts frontend/vite.config.ts
import tailwindcss from "@tailwindcss/vite";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [tailwindcss()],
  input: "src/main.ts",
  server: { origin: "http://127.0.0.1:5173" },
  build: { manifest: true },
});
```

Put this line at the top of `style.css`, and use Tailwind’s classes in your front-end files.

```css frontend/src/style.css
@import "tailwindcss";
```

## Any npm package

Install it and import it. We ran `date-fns` 4.4.0 in the TypeScript app.

```sh Terminal
npm install date-fns
```

```ts frontend/src/main.ts
import { formatDistanceToNowStrict } from "date-fns";
```

Vite bundles what you use into the built files. If a package has its own CSS, import that first and your `style.css` last, so your rules win when two are equally specific. If two pages use the package, see [Add another page](frontend.md#add-another-page). Three kinds of package need care:

- **It expects Node.** Anything that reads files, for example, can’t run in a browser.
- **It loads code, fonts or data from another site.** Add that address to [your headers](frontend.md#know-what-the-headers-allow).
- **It writes its own styles into the page.** styled-components and MUI do. The page looks right in development and loses those styles only in the finished program. Make [one change to your headers](frontend.md#know-what-the-headers-allow), then check the finished program.

## No build step

You can skip npm, Vite and TypeScript. Browsers load JavaScript modules on their own, and Go can embed the files as they are. This is a whole app in four files. In an empty directory:

```sh Terminal
go mod init example.com/plain
go get frankgo.dev/frank@v0.4.0
```


```go main.go
package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"time"

	"frankgo.dev/frank"
	"frankgo.dev/frank/view"
)

//go:embed page.html static
var files embed.FS

type song struct {
	Title string `json:"title"`
	Year  int    `json:"year"`
}

func newApp() (*frank.App, error) {
	templates, err := template.ParseFS(files, "page.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	pages, err := view.New(templates)
	if err != nil {
		return nil, fmt.Errorf("prepare views: %w", err)
	}
	app, err := frank.New(frank.WithErrorHandler(func(c *frank.Ctx, err error) {
		slog.ErrorContext(c.Request.Context(), "request failed", "route", c.Request.Pattern, "error", err, "reason", errors.Unwrap(err))
	}))
	if err != nil {
		return nil, fmt.Errorf("create app: %w", err)
	}
	songs := []song{{"The Best Is Yet to Come", 1964}, {"Summer Wind", 1966}}
	encore := song{"My Way", 1969}
	if err := errors.Join(
		app.Get("/{$}", func(c *frank.Ctx) error {
			return pages.Render(c.Response, http.StatusOK, "page", songs)
		}),
		app.Get("/api/encore", func(c *frank.Ctx) error {
			c.Response.Header().Set("Content-Type", "application/json")
			return json.NewEncoder(c.Response).Encode(encore)
		}),
		app.Get("/encore", func(c *frank.Ctx) error {
			return pages.Render(c.Response, http.StatusOK, "song", encore)
		}),
		app.Get("/static/{file}", func(c *frank.Ctx) error {
			http.ServeFileFS(c.Response, c.Request, files, "static/"+c.Param("file"))
			return nil
		}),
	); err != nil {
		return nil, fmt.Errorf("declare routes: %w", err)
	}
	if err := app.Build(); err != nil {
		return nil, fmt.Errorf("build routes: %w", err)
	}
	return app, nil
}

func main() {
	app, err := newApp()
	if err != nil {
		slog.Error("server could not start", "error", err)
		os.Exit(1)
	}
	server := &http.Server{
		Addr:              "127.0.0.1:8080",
		Handler:           app,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       time.Minute,
	}
	slog.Error("server stopped", "error", server.ListenAndServe())
	os.Exit(1)
}
```

```html page.html
{{define "page"}}<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Tonight’s setlist</title>
  <script type="module" src="/static/app.js"></script>
</head>
<body>
  <h1>Tonight’s setlist</h1>
  <ol>
    {{range .}}{{template "song" .}}
    {{end}}</ol>
  <button>Encore</button>
</body>
</html>{{end}}
{{define "song"}}<li>{{.Title}}, {{.Year}}</li>{{end}}
```

```js static/app.js
import { encore } from "./encore.js";

document.querySelector("button").addEventListener("click", async () => {
  const song = await encore();
  const item = document.createElement("li");
  item.textContent = `${song.title}, ${song.year}`;
  document.querySelector("ol").append(item);
});
```

```js static/encore.js
export async function encore() {
  const response = await fetch("/api/encore");
  if (!response.ok) throw new Error(`No encore: ${response.status}`);
  return response.json();
}
```


```sh Terminal
go run .
```

Open [the setlist](http://127.0.0.1:8080/). Go draws the list, and `app.js` adds the encore. There’s no hot reload here. The files are embedded, so run it again after a change.

If a handler returns an error, `newApp` logs it with the reason, which can hold data your visitors sent. A missing file under `/static/` isn’t logged, because Go answers it with a plain 404 and the handler returns no error.

[htmx](https://htmx.org) fits this setup too, and needs no JavaScript of your own. We ran htmx 2.0.11. Download [htmx.min.js](https://cdn.jsdelivr.net/npm/htmx.org@2.0.11/dist/htmx.min.js) into `static`, load it in place of `app.js`, and let the button ask Go for the next `<li>`:

```html page.html
  <script src="/static/htmx.min.js"></script>
```

```html page.html
  <button hx-get="/encore" hx-target="ol" hx-swap="beforeend">Encore</button>
```

To add the security headers, copy `headers.go` from [the front end guide](frontend.md#ship-one-binary) and change its first line:

```go headers.go
package main
```

Then change the `Handler` line in `main.go`:

```go main.go
		Handler:           SecureHeaders(app),
```

With htmx, also tell it not to write its own styles, which [the headers block](frontend.md#know-what-the-headers-allow). Put this line in the page’s `<head>`:

```html page.html
  <meta name="htmx-config" content='{"includeIndicatorStyles":false}'>
```
