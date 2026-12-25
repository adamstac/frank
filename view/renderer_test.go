package view

import (
	"html/template"
	"reflect"
	"testing"
)

func TestRendererStaysComparable(t *testing.T) {
	if !reflect.TypeFor[Renderer]().Comparable() {
		t.Fatal("Renderer values can't be compared with ==")
	}
	renderer, err := New(template.Must(template.New("page").Parse("page")))
	if err != nil {
		t.Fatal(err)
	}
	if duplicate := any(*renderer); duplicate != any(*renderer) {
		t.Error("a copy differs from its original")
	}
}
