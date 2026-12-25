package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func failAt(call int, result processResult) processRunner {
	calls := 0
	return func(context.Context, string, []string, string) (processResult, error) {
		calls++
		if calls == call {
			return result, errors.New("synthetic failure")
		}
		return processResult{}, nil
	}
}

func TestLimitErrorsSayWhichStepAndWhatToDo(t *testing.T) {
	args := []string{"inspect", "--project-root", t.TempDir(), "--entrypoint", "./x"}
	const only = "; it should write only the output of inspection.Encode, to stdout\n"
	for _, tc := range []struct {
		name   string
		call   int
		result processResult
		want   string
	}{
		{"build timeout", 1, processResult{timedOut: true}, "child_timeout: the command reached its limit of 30 seconds while building the entrypoint; run go build on it once to fill the build cache, then try again\n"},
		{"run timeout", 2, processResult{timedOut: true}, "child_timeout: the entrypoint took longer than 30 seconds, including its build; it must exit by itself, so it must not start a server\n"},
		{"build interrupted", 1, processResult{timedOut: true, interrupted: true}, "child_timeout: interrupted while building the entrypoint\n"},
		{"run interrupted", 2, processResult{timedOut: true, interrupted: true}, "child_timeout: interrupted while running the entrypoint\n"},
		{"build stderr", 1, processResult{stderrOverflow: true}, "stderr_overflow: go build wrote more than 4 MiB to stderr; run go build on the entrypoint to read it\n"},
		{"run stdout", 2, processResult{stdoutOverflow: true}, "stdout_overflow: the entrypoint wrote more than 4 MiB to stdout" + only},
		{"run stderr", 2, processResult{stderrOverflow: true}, "stderr_overflow: the entrypoint wrote more than 4 MiB to stderr" + only},
		{"not an envelope", 3, processResult{}, "malformed_envelope: inspection adapter returned an invalid envelope\n" + entrypointHint("frank", commandInspect)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkFailure(t, args, testDependencies(failAt(tc.call, tc.result)), 1, "frank: "+tc.want)
		})
	}
}

func TestEndedContextSaysWhy(t *testing.T) {
	args := []string{"inspect", "--project-root", t.TempDir(), "--entrypoint", "./x"}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancelExpired()
	for want, ctx := range map[string]context.Context{
		"frank: child_timeout: the command was interrupted\n":                        canceled,
		"frank: child_timeout: the command took longer than 30 seconds; try again\n": expired,
	} {
		var stdout, stderr bytes.Buffer
		if exit := run(ctx, args, &stdout, &stderr, offlineDependencies(t)); exit != 1 || stdout.Len() != 0 || stderr.String() != want {
			t.Errorf("exit=%d stdout=%q\ngot  %swant %s", exit, stdout.String(), stderr.String(), want)
		}
	}
}

func TestExecuteProcessTellsInterruptionFromTimeout(t *testing.T) {
	t.Setenv("FRANK_HELPER", "sleep")
	args := []string{"-test.run=^TestHelperProcess$", "-test.count=1"}
	interrupted, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(100*time.Millisecond, cancel)
	defer timer.Stop()
	defer cancel()
	if result, err := executeProcess(interrupted, os.Args[0], args, ""); err == nil || !result.timedOut || !result.interrupted {
		t.Errorf("interrupted: timedOut=%t interrupted=%t err=%v", result.timedOut, result.interrupted, err)
	}
	expired, cancelExpired := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelExpired()
	if result, err := executeProcess(expired, os.Args[0], args, ""); err == nil || !result.timedOut || result.interrupted {
		t.Errorf("expired: timedOut=%t interrupted=%t err=%v", result.timedOut, result.interrupted, err)
	}
}
