package main

import (
	"io"
	"slices"
)

var helpTokens = []string{"-h", "--help"}

const generalHelp = `frank inspects and develops Frank applications.

Usage:
  frank <command> [flags]

Commands:
  inspect   Print the application's route graph as frank.inspect/v1 JSON.
  routes    Print the route graph as a table, or as JSON.
  dev       Run the development server, and Vite when configured.
            Runs on macOS and Linux only.
  version   Print the CLI's Frank module identity.

inspect and routes build and run the project's own code, with your environment.

Run "frank help <command>" or "frank <command> -h" for a command's flags.
In a project, run the pinned tool: go tool frank <command>.
`

const entrypointHelp = `  package main

  import (
    "context"
    "log"
    "os"

    "example.com/shop/web"
    "frankgo.dev/frank/inspection"
  )

  func main() {
    app, err := web.NewApp()
    if err != nil {
      log.Fatal(err)
    }
    ctx := context.Background()
    graph, err := inspection.FromApp(ctx, app, ".")
    if err != nil {
      log.Fatal(err)
    }
    if err := inspection.Encode(ctx, os.Stdout, graph); err != nil {
      log.Fatal(err)
    }
  }
`

const graphHelp = `
The entrypoint:
  A small program that you write. It builds your app, writes its route graph
  to stdout and exits. It starts no server and prints nothing else. Frank runs
  it in the project directory. Here, web.NewApp is your own constructor, the
  one your server uses: it declares the routes, calls Build and returns the
  *frank.App. Save this as cmd/inspect/main.go and change the web import:

` + entrypointHelp + `
  If it fails, run it yourself to read its error. In the project's root
  directory: go run ./cmd/inspect

JSON fields:
  schema, framework  The format and its version, not your Frank release.
  routes             One object per route: method, pattern, name ("" if it has
                     none), source.file (relative to the project), source.line
                     and order (declaration order, from 0).
  diagnostics        Always empty. A graph with problems is an error instead.

Exit status:
  0  The graph was printed.
  1  The project, the entrypoint or its output has a problem.
  2  The command line is wrong.
  Failures go to stderr as "frank: <code>: <message>", and may add indented
  lines below. Nothing goes to stdout.
`

var commandHelp = map[string]string{
	string(commandInspect): `Usage:
  frank inspect [--project-root <dir>] [--entrypoint <./package>] [--format json]

Builds and runs the project's inspection entrypoint, which is the project's
own code, with your environment. Prints its validated route graph as canonical
frank.inspect/v1 JSON. The CLI and the project must use the same Frank
version; run the project's pinned tool with go tool frank. The version check
compares what the two builds recorded, so a match doesn't prove that a local
replacement of Frank is unchanged.

Flags:
  --project-root <dir>     Project directory. Default: the nearest one, here
                           or above, with a go.mod.
  --entrypoint <./package> Project-relative inspection package.
                           Default: ./cmd/inspect.
  --format json            Output format. Only json is supported.
                           Default: json.

Example:
  go tool frank inspect
` + graphHelp,
	string(commandRoutes): `Usage:
  frank routes [--project-root <dir>] [--entrypoint <./package>] [--format human|json]

Builds and runs the project's inspection entrypoint, which is the project's
own code, with your environment. Prints its routes: method, pattern, name and
source location. JSON output is the same frank.inspect/v1 envelope that inspect
prints. The CLI and the project must use the same Frank version; run the
project's pinned tool with go tool frank. The version check compares what the
two builds recorded, so a match doesn't prove that a local replacement of Frank
is unchanged.

Flags:
  --project-root <dir>     Project directory. Default: the nearest one, here
                           or above, with a go.mod.
  --entrypoint <./package> Project-relative inspection package.
                           Default: ./cmd/inspect.
  --format human|json      Output format. Default: human.

Example:
  go tool frank routes
` + graphHelp,
	string(commandDev): `Usage:
  frank dev --project-root <dir>

Reads <dir>/frank.toml, builds and starts the server package and, when
[dev.vite] is configured, runs Vite with npm exec in that directory. Prints
"frank: ready: ..." once everything answers. Interrupt (Ctrl-C) stops it all.
Runs on macOS and Linux only.

Flags:
  --project-root <dir>     Project directory containing frank.toml. Required.

frank.toml:
  [dev]
  server_package = "./cmd/server"
  server_origin  = "http://127.0.0.1:8080"

  [dev.vite]                # optional
  directory = "web"
  origin    = "http://127.0.0.1:5173"

Example:
  go tool frank dev --project-root .
`,
	"version": `Usage:
  frank version

Prints the Frank module identity the CLI was built from, for example:
  frank module=frankgo.dev/frank version=v0.4.0 source=module

The standalone "frank version" reads only the CLI's own build information: no
project, network or files. But "go tool frank" builds and runs whichever tool
named frank the project's go.mod lists.

version accepts no flags or arguments.

Example:
  go tool frank version
`,
}

func helpRequest(args []string) (text string, ok bool, usage *cliError) {
	switch {
	case len(args) == 1 && (args[0] == "help" || slices.Contains(helpTokens, args[0])):
		return generalHelp, true, nil
	case len(args) >= 1 && args[0] == "help":
		if len(args) == 2 {
			if text, known := commandHelp[args[1]]; known {
				return text, true, nil
			}
		}
		return "", true, &cliError{code: codeUsage, message: "help accepts one command: inspect, routes, dev, or version", exit: exitUsage}
	case len(args) == 2 && slices.Contains(helpTokens, args[1]):
		if text, known := commandHelp[args[0]]; known {
			return text, true, nil
		}
	}
	return "", false, nil
}

func runHelp(text string, stdout, stderr io.Writer) int {
	if _, err := io.WriteString(stdout, text); err != nil {
		return report(stderr, writeError(err))
	}
	return int(exitSuccess)
}
