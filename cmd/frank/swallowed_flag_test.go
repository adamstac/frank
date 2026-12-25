package main

import "testing"

func TestFlagThatSwallowsAFlagWithAValue(t *testing.T) {
	const want = "frank: usage: --project-root needs a value, but \"--entrypoint\" follows it; pass the project's directory, such as ., or leave the flag out\n"
	for _, args := range [][]string{
		{"routes", "--project-root", "--entrypoint=./cmd/good"},
		{"inspect", "--project-root", "--entrypoint=./cmd/good", "--format=json"},
		{"routes", "--project-root", "--entrypoint=./cmd/good", "extra"},
	} {
		checkFailure(t, args, offlineDependencies(t), 2, want)
	}
}

func TestSwallowedFlagWithOneDash(t *testing.T) {
	const want = "frank: usage: --project-root needs a value, but \"--entrypoint\" follows it; pass the project's directory, such as ., or leave the flag out\n"
	for _, args := range [][]string{
		{"routes", "-project-root", "-entrypoint", "./cmd/inspect"},
		{"inspect", "-project-root", "-entrypoint=./cmd/inspect"},
		{"routes", "--project-root", "-entrypoint", "./cmd/inspect"},
		{"routes", "-project-root", "--entrypoint=./cmd/inspect"},
	} {
		checkFailure(t, args, offlineDependencies(t), 2, want)
	}
	for _, value := range []string{"-x", "---entrypoint", "entrypoint", "-", "--", "-=entrypoint"} {
		checkFailure(t, []string{"routes", "--project-root", value, "extra"}, offlineDependencies(t), 2,
			"frank: usage: unexpected argument \"extra\"; routes accepts only --project-root, --entrypoint and --format\n")
	}
}

func TestFormatThatSwallowsAFlag(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"routes", "--format", "--entrypoint=./cmd/inspect"}, `--format needs a value, but "--entrypoint" follows it; pass one such as json, or leave the flag out`},
		{[]string{"inspect", "-format", "-project-root=."}, `--format needs a value, but "--project-root" follows it; pass one such as json, or leave the flag out`},
		{[]string{"routes", "--format=--entrypoint"}, "--format has another flag as its value; pass one such as json, or leave the flag out"},
		{[]string{"routes", "--project-root=--entrypoint"}, "--project-root has another flag as its value; pass the project's directory, such as ., or leave the flag out"},
		{[]string{"routes", "--project-root", ".", "--entrypoint", "./x", "--format", "--project-root"}, `unsupported format "--project-root"; routes accepts human or json`},
	} {
		checkFailure(t, tc.args, offlineDependencies(t), 2, "frank: usage: "+tc.want+"\n")
	}
}

func TestWrongFormatIsReportedBeforeAMissingGoMod(t *testing.T) {
	t.Chdir(t.TempDir())
	checkFailure(t, []string{"routes", "--format", "yaml"}, offlineDependencies(t), 2, "frank: usage: unsupported format \"yaml\"; routes accepts human or json\n")
	checkFailure(t, []string{"inspect", "--format", "human"}, offlineDependencies(t), 2, "frank: usage: unsupported format \"human\"; inspect accepts only json\n")
}

func TestSwallowedFlagIsReportedWhenAnotherIsRepeated(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"routes", "--entrypoint", "--project-root=/nodir", "--entrypoint=./cmd/inspect"}, `--entrypoint needs a value, but "--project-root" follows it; pass a package such as ./cmd/inspect, or leave the flag out`},
		{[]string{"inspect", "--entrypoint", "--project-root", "--entrypoint", "./cmd/inspect"}, `--entrypoint needs a value, but "--project-root" follows it; pass a package such as ./cmd/inspect, or leave the flag out`},
		{[]string{"routes", "--project-root", "--entrypoint=./x", "--project-root=."}, `--project-root needs a value, but "--entrypoint" follows it; pass the project's directory, such as ., or leave the flag out`},
		{[]string{"routes", "--format", "--project-root=/nodir", "--format=json"}, `--format needs a value, but "--project-root" follows it; pass one such as json, or leave the flag out`},
		{[]string{"routes", "--format=--project-root", "--format=json", "--"}, "--format has another flag as its value; pass one such as json, or leave the flag out"},
	} {
		checkFailure(t, tc.args, offlineDependencies(t), 2, "frank: usage: "+tc.want+"\n")
	}
}
