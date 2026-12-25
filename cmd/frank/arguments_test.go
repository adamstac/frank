package main

import (
	"bytes"
	"context"
	"testing"
)

func checkFailure(t *testing.T, args []string, deps dependencies, wantExit int, want string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	exit := run(context.Background(), args, &stdout, &stderr, deps)
	if exit != wantExit || stdout.Len() != 0 || stderr.String() != want {
		t.Errorf("args=%q exit=%d stdout=%q\ngot  %s\nwant %s", args, exit, stdout.String(), stderr.String(), want)
	}
}

func TestUsageErrorsNameTheMistake(t *testing.T) {
	const accepts = " accepts only --project-root, --entrypoint and --format\n"
	const commands = "; commands are inspect, routes, dev and version; run \"frank help\"\n"
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no command", nil, "no command given" + commands},
		{"unknown command", []string{"rotues"}, `unknown command "rotues"` + commands},
		{"version flag", []string{"--version"}, `unknown command "--version"` + commands},
		{"unknown flag", []string{"routes", "--root", "."}, "unknown flag \"--root\"; routes accepts --project-root, --entrypoint and --format\n"},
		{"unknown flag hides its value", []string{"inspect", "-root=/private/secret"}, "unknown flag \"-root\"; inspect accepts --project-root, --entrypoint and --format\n"},
		{"flag without a value", []string{"routes", "--project-root", ".", "--entrypoint"}, "--entrypoint needs a value; pass a package such as ./cmd/inspect, or leave the flag out\n"},
		{"flag swallows the next flag", []string{"routes", "--project-root", "--entrypoint", "./x"}, "--project-root needs a value, but \"--entrypoint\" follows it; pass the project's directory, such as ., or leave the flag out\n"},
		{"flag swallows the last flag", []string{"routes", "--project-root", "--entrypoint"}, "--project-root needs a value, but \"--entrypoint\" follows it; pass the project's directory, such as ., or leave the flag out\n"},
		{"argument first", []string{"routes", "./x", "--project-root", "."}, `unexpected argument "./x"; routes` + accepts},
		{"argument last", []string{"inspect", "-project-root=.", "--entrypoint", "./x", "arg"}, `unexpected argument "arg"; inspect` + accepts},
		{"argument after a terminator", []string{"routes", "--project-root", ".", "--entrypoint", "./x", "--", "--format"}, `unexpected argument "--format"; routes` + accepts},
		{"lone hyphen", []string{"routes", "-"}, `unexpected argument "-"; routes` + accepts},
		{"root empty", []string{"inspect", "--project-root", "", "--entrypoint", "./x"}, "--project-root is empty; pass the project's directory, such as ., or leave the flag out\n"},
		{"help with flags", []string{"inspect", "--project-root", ".", "-h"}, "-h can't be combined with other arguments; run \"frank help inspect\"\n"},
		{"help before flags", []string{"routes", "--help", "--format", "json"}, "--help can't be combined with other arguments; run \"frank help routes\"\n"},
		{"inspect format", []string{"inspect", "--project-root", ".", "--entrypoint", "./x", "--format", "human"}, "unsupported format \"human\"; inspect accepts only json\n"},
		{"routes format", []string{"routes", "--project-root", ".", "--entrypoint", "./x", "--format", "yaml"}, "unsupported format \"yaml\"; routes accepts human or json\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := offlineDependencies(t)
			deps.startedAs = "frank"
			checkFailure(t, tc.args, deps, 2, "frank: usage: "+tc.want)
		})
	}
}
