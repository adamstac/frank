package main

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

func packageText(t *testing.T, file string) string {
	t.Helper()
	source, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ParseComments|parser.PackageClauseOnly)
	if err != nil {
		t.Fatal(err)
	}
	return source.Doc.Text()
}

func TestDocumentationSaysWhatTheCommandsRun(t *testing.T) {
	command := packageText(t, "main.go")
	const (
		projectCode = "the project's own code"
		environment = "with your environment"
		anyTool     = "go tool frank builds and runs whichever tool named frank the project's go.mod lists"
		replacement = "a match doesn't prove that a local replacement of Frank is unchanged"
	)
	for _, doc := range []struct {
		name, text string
		want       []string
	}{
		{"general help", generalHelp, []string{"build and run", projectCode, environment}},
		{"inspect help", commandHelp["inspect"], []string{"Builds and runs", projectCode, environment, replacement}},
		{"routes help", commandHelp["routes"], []string{"Builds and runs", projectCode, environment, replacement}},
		{"version help", commandHelp["version"], []string{anyTool}},
		{"command documentation", command, []string{"build and run", projectCode, environment, anyTool, replacement}},
		{"inspection documentation", packageText(t, filepath.Join("..", "..", "inspection", "inspection.go")), []string{"build and run", projectCode, environment}},
	} {
		text := strings.ReplaceAll(strings.Join(strings.Fields(doc.text), " "), `"`, "")
		for _, want := range doc.want {
			if !strings.Contains(text, want) {
				t.Errorf("the %s lacks %q", doc.name, want)
			}
		}
	}
	for _, name := range []string{"inspect", "routes", "version"} {
		for line := range strings.Lines(commandHelp[name]) {
			if len(line) > 80 && !strings.HasPrefix(line, "  frank "+name+" [") {
				t.Errorf("%s help has a line of %d columns: %s", name, len(line)-1, line)
			}
		}
	}
}
