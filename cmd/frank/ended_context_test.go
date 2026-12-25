package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"frankgo.dev/frank/inspection"
	"frankgo.dev/frank/internal/buildidentity"
)

type endingContext struct {
	context.Context
	err    error
	checks int
}

func (c *endingContext) end(err error, checks int) { c.err, c.checks = err, checks }

func (c *endingContext) Err() error {
	if c.err != nil && c.checks > 0 {
		c.checks--
		return nil
	}
	return c.err
}

func TestContextThatEndsBetweenStepsIsATimeout(t *testing.T) {
	for want, cause := range map[string]error{
		"the command was interrupted":                        context.Canceled,
		"the command took longer than 30 seconds; try again": context.DeadlineExceeded,
	} {
		for _, tc := range []struct {
			name         string
			call, checks int
		}{
			{"before the identity is read", 1, 0},
			{"while the identity is read", 1, 1},
			{"before decoding", 2, 0},
			{"while decoding", 2, 1},
		} {
			t.Run(cause.Error()+" "+tc.name, func(t *testing.T) {
				ctx := &endingContext{Context: context.Background()}
				calls := 0
				deps := testDependencies(func(context.Context, string, []string, string) (processResult, error) {
					if calls++; calls == tc.call {
						ctx.end(cause, tc.checks)
					}
					return processResult{stdout: []byte("{}")}, nil
				})
				if tc.call == 1 {
					deps.readArtifactIdentity = func(ctx context.Context, _ string) (buildidentity.Identity, error) {
						return buildidentity.ReadFile(ctx, os.Args[0])
					}
				}
				_, got := loadGraph(ctx, deps, graphRequest{root: t.TempDir(), entrypoint: "./x"})
				if got == nil || got.code != codeChildTimeout || got.message != want || got.exit != exitFailure || !errors.Is(got, cause) {
					t.Errorf("got %v, want child_timeout: %s", got, want)
				}
				if calls != tc.call {
					t.Errorf("ran %d processes, want %d", calls, tc.call)
				}
			})
		}
	}
}

func TestInterruptionBetweenStepsIsReported(t *testing.T) {
	for _, command := range []string{"inspect", "routes"} {
		for call := 1; call <= 2; call++ {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			deps := testDependencies(func(context.Context, string, []string, string) (processResult, error) {
				if calls++; calls == call {
					cancel()
				}
				return processResult{}, nil
			})
			if call == 1 {
				deps.readArtifactIdentity = buildidentity.ReadFile
			}
			var stdout, stderr bytes.Buffer
			exit := run(ctx, []string{command, "--project-root", t.TempDir(), "--entrypoint", "./x"}, &stdout, &stderr, deps)
			if want := "frank: child_timeout: the command was interrupted\n"; exit != 1 || stdout.Len() != 0 || stderr.String() != want {
				t.Errorf("%s after call %d: exit=%d stdout=%q\ngot  %swant %s", command, call, exit, stdout.String(), stderr.String(), want)
			}
		}
	}
}

func TestRealFailureKeepsItsCodeWhenTheContextThenEnds(t *testing.T) {
	unavailable := errors.New("unavailable")
	for _, tc := range []struct {
		name              string
		cliErr, targetErr error
		version, stdout   string
		checks            int
		want              cliCode
	}{
		{"different versions", nil, nil, "v1", "", 0, codeVersionMismatch},
		{"unreadable entrypoint identity", nil, unavailable, "v0", "", 0, codeVersionUnavailable},
		{"unreadable CLI identity", unavailable, context.Canceled, "v0", "", 0, codeVersionUnavailable},
		{"malformed envelope", nil, nil, "v0", "not JSON", 1, codeMalformedEnvelope},
		{"unsupported schema", nil, nil, "v0", `{"schema":"frank.inspect/v2","routes":[]}`, 2, codeUnsupportedSchema},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &endingContext{Context: context.Background()}
			calls := 0
			deps := testDependencies(func(context.Context, string, []string, string) (processResult, error) {
				if calls++; calls == 2 {
					ctx.end(context.Canceled, tc.checks)
				}
				return processResult{stdout: []byte(tc.stdout)}, nil
			})
			deps.runningIdentity = func() (buildidentity.Identity, buildidentity.Source, error) {
				return buildidentity.Identity{Path: "frankgo.dev/frank", Version: "v0"}, buildidentity.SourceModule, tc.cliErr
			}
			deps.readArtifactIdentity = func(context.Context, string) (buildidentity.Identity, error) {
				if tc.want == codeVersionMismatch || tc.want == codeVersionUnavailable {
					ctx.end(context.Canceled, tc.checks)
				}
				return buildidentity.Identity{Path: "frankgo.dev/frank", Version: tc.version}, tc.targetErr
			}
			if _, got := loadGraph(ctx, deps, graphRequest{root: t.TempDir(), entrypoint: "./x"}); got == nil || got.code != tc.want {
				t.Errorf("got %v, want %s", got, tc.want)
			}
			if ctx.Err() == nil {
				t.Error("the context did not end")
			}
		})
	}
}

type endingParent struct {
	context.Context
	done chan struct{}
	err  error
}

func (p *endingParent) Done() <-chan struct{} { return p.done }

func (p *endingParent) Err() error {
	select {
	case <-p.done:
		return p.err
	default:
		return nil
	}
}

func TestContextThatEndsBeforeTheGraphIsPrinted(t *testing.T) {
	const graph = `{"schema":"frank.inspect/v1","framework":"` + string(inspection.FrameworkVersion) + `","routes":[],"diagnostics":[]}`
	for message, cause := range map[string]error{
		"the command was interrupted":                        context.Canceled,
		"the command took longer than 30 seconds; try again": context.DeadlineExceeded,
	} {
		for _, tc := range []struct {
			args   string
			exit   int
			stdout string
			stderr string
		}{
			{"inspect", 1, "", "frank: child_timeout: " + message + "\n"},
			{"routes --format json", 1, "", "frank: child_timeout: " + message + "\n"},
			{"routes", 0, "METHOD  PATTERN  NAME  SOURCE\n", ""},
		} {
			t.Run(cause.Error()+" "+tc.args, func(t *testing.T) {
				parent := &endingParent{Context: context.Background(), done: make(chan struct{}), err: cause}
				var step context.Context
				deps := testDependencies(func(ctx context.Context, _ string, _ []string, _ string) (processResult, error) {
					step = ctx
					return processResult{stdout: []byte(graph)}, nil
				})
				deps.removeAll = func(path string) error {
					close(parent.done)
					<-step.Done()
					return os.RemoveAll(path)
				}
				var stdout, stderr bytes.Buffer
				args := append(strings.Fields(tc.args), "--project-root", t.TempDir(), "--entrypoint", "./x")
				if exit := run(parent, args, &stdout, &stderr, deps); exit != tc.exit || stdout.String() != tc.stdout || stderr.String() != tc.stderr {
					t.Errorf("exit=%d stdout=%q\ngot  %swant %s", exit, stdout.String(), stderr.String(), tc.stderr)
				}
			})
		}
	}
}
