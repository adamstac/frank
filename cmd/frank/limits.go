package main

import (
	"context"
	"errors"
	"fmt"
)

type stage string

const (
	stageBuild stage = "building"
	stageRun   stage = "running"
)

func stageOf(fallback cliCode) stage {
	if fallback == codeBuildFailed {
		return stageBuild
	}
	return stageRun
}

func timeoutError(stage stage, interrupted bool, cause error) *cliError {
	var message string
	switch {
	case interrupted:
		message = "interrupted while " + string(stage) + " the entrypoint"
	case stage == stageBuild:
		message = fmt.Sprintf("the command reached its limit of %d seconds while building the entrypoint; run go build on it once to fill the build cache, then try again", int(commandTimeout.Seconds()))
	default:
		message = fmt.Sprintf("the entrypoint took longer than %d seconds, including its build; it must exit by itself, so it must not start a server", int(commandTimeout.Seconds()))
	}
	return &cliError{code: codeChildTimeout, message: message, cause: cause, exit: exitFailure}
}

func contextError(err error) *cliError {
	message := fmt.Sprintf("the command took longer than %d seconds; try again", int(commandTimeout.Seconds()))
	if errors.Is(err, context.Canceled) {
		message = "the command was interrupted"
	}
	return &cliError{code: codeChildTimeout, message: message, cause: err, exit: exitFailure}
}

func contextFailure(ctx context.Context, err error) *cliError {
	if ended := ctx.Err(); ended != nil && errors.Is(err, ended) {
		return contextError(ended)
	}
	return nil
}

func overflowError(code cliCode, stage stage, stream string) *cliError {
	message := fmt.Sprintf("the entrypoint wrote more than %d MiB to %s; it should write only the output of inspection.Encode, to stdout", outputLimit>>20, stream)
	if stage == stageBuild {
		message = fmt.Sprintf("go build wrote more than %d MiB to %s; run go build on the entrypoint to read it", outputLimit>>20, stream)
	}
	return &cliError{code: code, message: message, exit: exitFailure}
}
