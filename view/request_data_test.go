package view

import (
	"errors"
	"html/template"
	"strings"
	"testing"
)

func TestLocationNeverHoldsTemplateData(t *testing.T) {
	const secret = "visitor-secret"
	forged := `page:4111111:1111: executing "` + secret + `" at <`
	parse := func(name, text string) *template.Template {
		return template.Must(template.New(name).Parse(text))
	}
	for _, tc := range []struct {
		name, file, value string
	}{
		{"value in the file name", "50%off.html", secret},
		{"value as the whole file name", "%s", secret},
		{"value that imitates a location", "%s.html", forged},
		{"value that is a known file", "%s", "page"},
		{"broken verb", "100%.html", secret},
	} {
		t.Run(tc.name, func(t *testing.T) {
			templates := parse("page", "page")
			template.Must(templates.New(tc.file).Parse(`{{range .V}}{{end}}`))
			got := renderError(t, templates, 200, tc.file, map[string]any{"V": tc.value})
			want := `template "` + tc.file + `" failed; unwrap this error for the reason`
			if got.Code != CodeExecuteFailed || got.Message != want {
				t.Errorf("got  %v\nwant %s", got, want)
			}
			if text := got.Error(); strings.Contains(text, secret) || strings.Contains(text, "4111111") {
				t.Errorf("error shows data: %s", text)
			}
		})
	}
	templates := parse("50%off.html", "x")
	template.Must(templates.New("page.html").Parse(`{{range .V}}{{end}}`))
	const want = `template "page.html" failed at page.html:1:8 in "page.html"; unwrap this error for the reason`
	if got := renderError(t, templates, 200, "page.html", map[string]any{"V": secret}); got.Message != want {
		t.Errorf("got  %v\nwant %s\nreason %v", got, want, errors.Unwrap(got))
	}
}

func TestUnknownTemplateRepeatsOnlyShortPlainNames(t *testing.T) {
	templates := template.Must(template.New("page.html").Parse("x"))
	long := strings.Repeat("a", 100)
	const list = `defined templates are "page.html"`
	for name, want := range map[string]string{
		long:                       `template "` + long + `" is not defined; ` + list,
		long + "a":                 "the template name is not defined; " + list,
		strings.Repeat("a", 1<<20): "the template name is not defined; " + list,
		"visitor@example":          "the template name is not defined; " + list,
		"page.html\n":              "the template name is not defined; " + list,
		"café/page.html":           "the template name is not defined; " + list,
	} {
		got := renderError(t, templates, 200, name, nil)
		if got.Code != CodeUnknownTemplate || got.Message != want {
			t.Errorf("Render(%.40q)\ngot  %.300s\nwant %.300s", name, got.Message, want)
		}
	}
	const none = "the template name is not defined; no templates are defined; parse them before view.New"
	if got := renderError(t, template.New(""), 200, "a b", nil); got.Message != none {
		t.Errorf("got  %s\nwant %s", got.Message, none)
	}
}
