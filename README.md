# Frank

Frank brings the feel of Sinatra to Go. Name a route once, build links from
its name, and serve the app as an ordinary `http.Handler`.

## Try one route

Start in an empty directory with Go 1.25 or later. Use the newest patch of a
Go release that still gets [security fixes](https://go.dev/doc/devel/release#policy).
If you already have a module, skip the first command.

```sh
go mod init example.com/songbook
go get frankgo.dev/frank@v0.4.0
go get -tool frankgo.dev/frank/cmd/frank@v0.4.0
go tool frank version
```

Save this as `main.go`. The song title goes into a URL and comes back out
through the handler. It's sent as plain text, because whoever wrote the link
chose that title and a browser could run it as HTML. The whole request runs in
memory.

```go
package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"

	"frankgo.dev/frank"
)

func main() {
	app, err := frank.New()
	if err != nil {
		log.Fatal(err)
	}
	song := func(c *frank.Ctx) error {
		c.Response.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, err := io.WriteString(c.Response, c.Param("title"))
		return err
	}
	if err := app.Get("/songs/{title}", song, frank.Name("song")); err != nil {
		log.Fatal(err)
	}
	if err := app.Build(); err != nil {
		log.Fatal(err)
	}

	link, err := app.Path("song", map[string]string{"title": "My Way"})
	if err != nil {
		log.Fatal(err)
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, link, nil))
	fmt.Printf("GET %s -> %d %s\n", link, rec.Code, rec.Body)
}
```

Run `go run .` and expect this output.

```text
GET /songs/My%20Way -> 200 My Way
```

Change `/songs/{title}` to `/tracks/{title}` and run it again. The link
follows the new pattern. The handler stays the same.

## Use Frank in an existing app

Mount the built app with `mux.Handle("/songs/", app)` on your
`http.ServeMux`. The [one-route test](https://frankgo.dev/#agent) lets you
or your agent verify the new route alongside an existing health check.

The [songbook](https://frankgo.dev/#example) adds HTML templates and
embedded assets. Frank renders the whole page before writing the response.
Its [inspection example](https://frankgo.dev/#inspect) shows how to list
routes and source locations as a table or JSON without starting a server.

To use React, Vue, Svelte or TypeScript, follow the
[front end guide](https://frankgo.dev/docs/frontend).

## Optional standalone CLI

The project command `go tool frank` uses the version pinned in your module.
For a standalone `frank` binary, use the install script or the BKT client.

```sh
curl -fsSL https://bkt.sh/adamstac/frank/install.sh -o frank.sh && sh frank.sh
# or
bkt install adamstac/frank
```

If the download fails, the first command shows an error and installs nothing.
You can delete `frank.sh` afterwards.

The standalone CLI runs on macOS and Linux, on arm64 and amd64. `frank dev`
needs macOS or Linux, whichever way you run it.

[BKT](https://bkt.sh/) is currently in invite-only beta. Match the standalone
CLI version to your project's Frank version.

## Links

- [Website](https://frankgo.dev)
- [Docs](https://frankgo.dev/docs)
- [Guides](guides), the same docs as Markdown files, with their example files
- [Changelog](https://frankgo.dev/changelog)
- [Blog](https://frankgo.dev/blog)
- [API reference](https://pkg.go.dev/frankgo.dev/frank)
- [Issues](https://github.com/adamstac/frank/issues)

## Contributing

Frank is open source but does not accept code contributions. Bug reports and
ideas are welcome as [issues](https://github.com/adamstac/frank/issues). See
[CONTRIBUTING.md](CONTRIBUTING.md).

## License

MIT. See [LICENSE](LICENSE).
