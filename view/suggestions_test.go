package view

import (
	"html/template"
	"testing"
)

func TestTemplateSuggestionsNeverHideTheRightName(t *testing.T) {
	for _, tc := range []struct {
		defined    []string
		name, want string
	}{
		{[]string{"page-a", "page-b", "page-c", "page-d"}, "page", `defined templates are "page-a", "page-b", "page-c", "page-d"`},
		{[]string{"page-a", "page-b", "page-c"}, "page", `did you mean "page-a" or "page-b" or "page-c"?`},
		{[]string{"turntable-card"}, "turntable-cards", `did you mean "turntable-card"?`},
		{[]string{"orders.html"}, "templates/orders.html", `did you mean "orders.html"?`},
		{[]string{"shelf"}, "shelf-list", `defined templates are "shelf"`},
		{[]string{"orders.html"}, "my-orders.html", `defined templates are "orders.html"`},
	} {
		templates := template.New("")
		for _, name := range tc.defined {
			template.Must(templates.New(name).Parse("x"))
		}
		got := renderError(t, templates, 200, tc.name, nil)
		if want := `template "` + tc.name + `" is not defined; ` + tc.want; got.Message != want {
			t.Errorf("got  %s\nwant %s", got.Message, want)
		}
	}
}
