package main

import (
	"flag"
	"fmt"
	"slices"
	"strings"
)

const acceptedList = "--project-root, --entrypoint and --format"

var graphFlags = []string{"project-root", "entrypoint", "format"}

var valueAdvice = map[string]string{
	"project-root": "pass the project's directory, such as ., or leave the flag out",
	"entrypoint":   "pass a package such as ./cmd/inspect, or leave the flag out",
	"format":       "pass one such as json, or leave the flag out",
}

func usageError(message, hint string) *cliError {
	return &cliError{code: codeUsage, message: message, buildHint: hint, exit: exitUsage}
}

func acceptedFlag(arg string) string {
	text, _, _ := strings.Cut(arg, "=")
	name, dashed := strings.CutPrefix(text, "-")
	name = strings.TrimPrefix(name, "-")
	if !dashed || !slices.Contains(graphFlags, name) {
		return ""
	}
	return name
}

func commandError(problem, startedAs string) *cliError {
	return usageError(fmt.Sprintf("%s; commands are inspect, routes, dev and version; run \"%s help\"", problem, workingStart(startedAs)), "")
}

func argumentError(command command, args []string, startedAs string) *cliError {
	swallowed, assigned := "", ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if len(arg) < 2 || arg[0] != '-' || arg == "--" {
			if arg == "--" {
				if i+1 == len(args) {
					break
				}
				arg = args[i+1]
			}
			if swallowed != "" {
				return usageError(swallowed, "")
			}
			return usageError(fmt.Sprintf("unexpected argument %q; %s accepts only %s", arg, command, acceptedList), "")
		}
		flagText, value, hasValue := strings.Cut(arg, "=")
		name := strings.TrimPrefix(flagText[1:], "-")
		if name == "h" || name == "help" {
			problem := flagText + " can't be combined with other arguments"
			switch {
			case len(args) == 1 && hasValue:
				problem = "help flags take no value"
			case len(args) == 1:
				problem = fmt.Sprintf("unknown help flag %q", flagText)
			}
			return usageError(fmt.Sprintf("%s; run \"%s help %s\"", problem, workingStart(startedAs), command), "")
		}
		if !slices.Contains(graphFlags, name) {
			return usageError(fmt.Sprintf("unknown flag %q; %s accepts %s", flagText, command, acceptedList), "")
		}
		if hasValue {
			if acceptedFlag(value) != "" {
				assigned = name
			}
			continue
		}
		if i++; i == len(args) {
			return usageError(fmt.Sprintf("--%s needs a value; %s", name, valueAdvice[name]), "")
		}
		if next := acceptedFlag(args[i]); next != "" {
			swallowed = fmt.Sprintf("--%s needs a value, but %q follows it; %s", name, "--"+next, valueAdvice[name])
		}
	}
	if swallowed != "" {
		return usageError(swallowed, "")
	}
	return usageError(fmt.Sprintf("--%s has another flag as its value; %s", assigned, valueAdvice[assigned]), "")
}

func flagAsValue(given map[string]bool, args []string) bool {
	if given["project-root"] && given["entrypoint"] {
		return false
	}
	for i := 0; i < len(args) && args[i] != "--"; i++ {
		_, value, hasValue := strings.Cut(args[i], "=")
		if i+1 < len(args) && !hasValue {
			i++
			value = args[i]
		}
		if acceptedFlag(value) != "" {
			return true
		}
	}
	return false
}

func givenFlags(flags *flag.FlagSet) map[string]bool {
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	return given
}

func emptyValue(given map[string]bool, root, entrypoint string) *cliError {
	switch {
	case given["project-root"] && root == "":
		return usageError("--project-root is empty; "+valueAdvice["project-root"], "")
	case given["entrypoint"] && entrypoint == "":
		return usageError("--entrypoint is empty; "+valueAdvice["entrypoint"], "")
	default:
		return nil
	}
}

func formatError(command command, format string) *cliError {
	if command == commandInspect {
		return usageError(fmt.Sprintf("unsupported format %q; inspect accepts only json", format), "")
	}
	return usageError(fmt.Sprintf("unsupported format %q; routes accepts human or json", format), "")
}
