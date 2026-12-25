package view

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func TestDocumentationSaysTheLocationCanBeMissing(t *testing.T) {
	source, err := parser.ParseFile(token.NewFileSet(), "view.go", nil, parser.ParseComments|parser.PackageClauseOnly)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(strings.Fields(source.Doc.Text()), " ")
	if !strings.Contains(text, "gives the file, line and column when they are known") {
		t.Error("the documentation promises a location for every execute_failed error")
	}
}
