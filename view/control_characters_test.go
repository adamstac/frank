package view

import (
	"html/template"
	"strconv"
	"testing"
)

func TestLocationLeavesOutUnprintableFileNames(t *testing.T) {
	for _, text := range []string{`{{range .}}{{end}}`, "<a href=\"{{if .}}\"{{end}}>"} {
		for _, file := range []string{"a\x1b[31mred", "a\u202eb", "a\xffb", "a\rb"} {
			got := renderError(t, template.Must(template.New(file).Parse(text)), 200, file, "x")
			if want := "template " + strconv.Quote(file) + " failed; unwrap this error for the reason"; got.Code != CodeExecuteFailed || got.Message != want {
				t.Errorf("got  %q\nwant %q", got.Message, want)
			}
		}
	}
	got := renderError(t, template.Must(template.New("café menu.html").Parse(`{{range .}}{{end}}`)), 200, "café menu.html", "x")
	if want := `template "café menu.html" failed at café menu.html:1:8 in "café menu.html"; unwrap this error for the reason`; got.Message != want {
		t.Errorf("got  %s\nwant %s", got.Message, want)
	}
}
