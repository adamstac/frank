# Frank

A small, explicit Go web framework for applications that serve HTML, assets,
and APIs. Your app stays an ordinary `net/http` program: you own its
dependencies, authentication, data, and lifecycle.

- **Ordinary `net/http`.** A Frank app is an `http.Handler`.
- **Explicit routes.** Name each route and build the graph once. Frank
  validates it before serving and turns names back into paths.
- **Inspectable.** `go tool frank inspect` reports every route, its name, and
  where it was declared, without starting your server.
- **Complete renders.** Templates render fully before the response is
  committed.
- **One binary.** Embed templates and assets, including production Vite builds,
  in your Go executable.

## Install

Frank needs Go 1.25 or later.

```sh
go get frankgo.dev/frank@v0.2.0
go get -tool frankgo.dev/frank/cmd/frank@v0.2.0
go tool frank version
```

`go tool frank` always matches the Frank version your project pins. A
standalone `frank` command is also available:

```sh
bkt install adamstac/frank
# or
curl -fsSL https://bkt.sh/adamstac/frank/install.sh | sh
```

The standalone command works with projects pinned to the same Frank version.

## Hello, Frank

```go
package main

import (
	"io"
	"log"
	"net/http"

	"frankgo.dev/frank"
)

func main() {
	app, err := frank.New()
	if err != nil {
		log.Fatal(err)
	}
	hello := func(c *frank.Ctx) error {
		_, err := io.WriteString(c.Response, "Hello, Frank\n")
		return err
	}
	if err := app.Get("/{$}", hello, frank.Name("home")); err != nil {
		log.Fatal(err)
	}
	if err := app.Build(); err != nil {
		log.Fatal(err)
	}
	log.Fatal(http.ListenAndServe("127.0.0.1:8080", app))
}
```

## Links

- Website: <https://frankgo.dev>
- API reference: <https://pkg.go.dev/frankgo.dev/frank>
- Issues: <https://github.com/adamstac/frank/issues>

## Contributing

Frank is open source but does not accept code contributions. Bug reports and
ideas are welcome as [issues](https://github.com/adamstac/frank/issues). See
[CONTRIBUTING.md](CONTRIBUTING.md).

## License

MIT. See [LICENSE](LICENSE).
