package view

import (
	"html/template"
	"testing"
	"text/template/parse"
)

func TestNewRejectsTemplatesMadeByHand(t *testing.T) {
	for name, templates := range map[string]*template.Template{
		"zero value": new(template.Template),
		"tree only":  {Tree: new(parse.Tree)},
	} {
		t.Run(name, func(t *testing.T) {
			renderer, err := New(templates)
			if renderer != nil || errorCode(err) != CodeInvalidState {
				t.Fatalf("renderer = %v, error = %v, want %s", renderer, err, CodeInvalidState)
			}
		})
	}
}

func TestNewAcceptsAnEmptyName(t *testing.T) {
	if _, err := New(template.Must(template.New("").Parse(`{{define "page"}}page{{end}}`))); err != nil {
		t.Fatal(err)
	}
}
