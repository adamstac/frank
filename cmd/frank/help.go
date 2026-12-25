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

Run "frank help <command>" or "frank <command> -h" for a command's flags.
In a project, run the pinned tool: go tool frank <command>.
`

var commandHelp = map[string]string{
	string(commandInspect): `Usage:
  frank inspect --project-root <dir> --entrypoint <./package> [--format json]

Builds the project's inspection entrypoint and prints its validated route
graph as canonical frank.inspect/v1 JSON. The CLI and the project must use
the same Frank version; run the project's pinned tool with go tool frank.

Flags:
  --project-root <dir>     Project directory. Required.
  --entrypoint <./package> Project-relative inspection package, such as
                           ./cmd/inspect. Required.
  --format json            Output format. Only json is supported.
                           Default: json.

Example:
  go tool frank inspect --project-root . --entrypoint ./cmd/inspect
`,
	string(commandRoutes): `Usage:
  frank routes --project-root <dir> --entrypoint <./package> [--format human|json]

Builds the project's inspection entrypoint and prints its routes: method,
pattern, name and source location. JSON output is the same frank.inspect/v1
envelope that inspect prints.

Flags:
  --project-root <dir>     Project directory. Required.
  --entrypoint <./package> Project-relative inspection package, such as
                           ./cmd/inspect. Required.
  --format human|json      Output format. Default: human.

Example:
  go tool frank routes --project-root . --entrypoint ./cmd/inspect
`,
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
  frank module=frankgo.dev/frank version=v0.3.2 source=module

It reads only the CLI's own build information: no project, network or files.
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
		return report(stderr, &cliError{code: codeWriteFailed, message: "cannot write command output", exit: exitFailure})
	}
	return int(exitSuccess)
}
