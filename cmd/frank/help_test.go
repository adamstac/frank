package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"frankgo.dev/frank/internal/buildidentity"
	"frankgo.dev/frank/internal/devcoord"
)

func offlineDependencies(t *testing.T) dependencies {
	t.Helper()
	return dependencies{
		process: func(context.Context, string, []string, string) (processResult, error) {
			t.Error("help ran a subprocess")
			return processResult{}, errors.New("no")
		},
		development: func(context.Context, devcoord.Options) *devcoord.Error {
			t.Error("help started development")
			return nil
		},
		runningIdentity: func() (buildidentity.Identity, buildidentity.Source, error) {
			t.Error("help read build identity")
			return buildidentity.Identity{}, "", errors.New("unavailable")
		},
		readArtifactIdentity: func(context.Context, string) (buildidentity.Identity, error) {
			t.Error("help read an artifact identity")
			return buildidentity.Identity{}, errors.New("no")
		},
		removeAll: func(string) error {
			t.Error("help removed files")
			return nil
		},
	}
}

func TestHelpRequests(t *testing.T) {
	cases := map[string]string{
		"help":   generalHelp,
		"--help": generalHelp,
		"-h":     generalHelp,
	}
	for _, command := range []string{"inspect", "routes", "dev", "version"} {
		cases["help "+command] = commandHelp[command]
		cases[command+" -h"] = commandHelp[command]
		cases[command+" --help"] = commandHelp[command]
	}
	for invocation, want := range cases {
		t.Run(invocation, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			exit := run(context.Background(), strings.Fields(invocation), &stdout, &stderr, offlineDependencies(t))
			if exit != 0 || stdout.String() != want || stderr.Len() != 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, stdout.String(), stderr.String())
			}
		})
	}
}

func TestNonHelpInvocationsStayUsageErrors(t *testing.T) {
	for _, invocation := range []string{
		"",
		"nope",
		"help nope",
		"help help",
		"help inspect extra",
		"-h extra",
		"inspect --project-root . -h",
		"routes -h --format json",
		"dev --project-root . --help",
	} {
		t.Run(invocation, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			exit := run(context.Background(), strings.Fields(invocation), &stdout, &stderr, offlineDependencies(t))
			if exit != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "usage") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, stdout.String(), stderr.String())
			}
		})
	}
}

func TestUnknownCommandPointsToHelp(t *testing.T) {
	enterProject(t, toolGoMod)
	var stdout, stderr bytes.Buffer
	if exit := run(context.Background(), nil, &stdout, &stderr, offlineDependencies(t)); exit != 2 || !strings.Contains(stderr.String(), `; run "go tool frank help"`) {
		t.Fatalf("exit=%d stderr=%q", exit, stderr.String())
	}
}

func TestVersionUsageBytesUnchangedForNonHelpArguments(t *testing.T) {
	var stdout, stderr bytes.Buffer
	exit := run(context.Background(), []string{"version", "-x"}, &stdout, &stderr, testDependencies(executeProcess))
	if exit != 2 || stdout.Len() != 0 || stderr.String() != "usage: version accepts no arguments\n" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, stdout.String(), stderr.String())
	}
}

func TestCommandHelpNamesEveryFlag(t *testing.T) {
	for command, flags := range map[string][]string{
		"inspect": {"--project-root", "--entrypoint", "--format", "Example:"},
		"routes":  {"--project-root", "--entrypoint", "--format", "human|json", "Example:"},
		"dev":     {"--project-root", "frank.toml", "server_package", "server_origin", "[dev.vite]", "Example:"},
		"version": {"frank module=frankgo.dev/frank", "Example:"},
	} {
		for _, flag := range flags {
			if !strings.Contains(commandHelp[command], flag) {
				t.Errorf("%s help lacks %q", command, flag)
			}
		}
	}
}

func TestHelpWriteFailure(t *testing.T) {
	var stderr bytes.Buffer
	if exit := run(context.Background(), []string{"help"}, failingWriter{}, &stderr, offlineDependencies(t)); exit != 1 || !strings.Contains(stderr.String(), "write_failed") {
		t.Fatalf("exit=%d stderr=%q", exit, stderr.String())
	}
}
