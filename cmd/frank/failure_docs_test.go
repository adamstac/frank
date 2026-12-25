package main

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func TestFailureDocumentationCoversOnlyInspectAndRoutes(t *testing.T) {
	source, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, parser.ParseComments|parser.PackageClauseOnly)
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(source.Doc.Text(), "# When something fails\n\n")
	if !found || !strings.HasPrefix(section, "The inspect and routes commands report failures") {
		t.Errorf("the section starts with %.80q", section)
	}
}

func TestDocumentationSaysWhereToRunTheEntrypoint(t *testing.T) {
	source, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, parser.ParseComments|parser.PackageClauseOnly)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"the package documentation": source.Doc.Text(),
		"inspect help":              commandHelp["inspect"],
		"routes help":               commandHelp["routes"],
	} {
		before, _, found := strings.Cut(strings.Join(strings.Fields(text), " "), "go run ./cmd/inspect")
		if !found || !strings.Contains(before[max(0, len(before)-80):], "n the project's root directory") {
			t.Errorf("%s doesn't say where to run go run ./cmd/inspect", name)
		}
	}
}
