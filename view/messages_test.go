package view

import (
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func renderError(t *testing.T, templates *template.Template, status int, name string, data any) *Error {
	t.Helper()
	renderer, err := New(templates)
	if err != nil {
		t.Fatal(err)
	}
	var typed *Error
	if err := renderer.Render(httptest.NewRecorder(), status, name, data); !errors.As(err, &typed) {
		t.Fatalf("Render = %v, want an *Error", err)
	}
	return typed
}

func TestUnknownTemplateListsDefinedNames(t *testing.T) {
	files := template.Must(template.ParseFS(fstest.MapFS{
		"templates/orders.html": {Data: []byte(`{{define "shelf"}}x{{end}}orders`)},
	}, "templates/*.html"))
	twelve := template.Must(template.New("t11").Parse("x"))
	for i := range 11 {
		template.Must(twelve.New(fmt.Sprintf("t%02d", 10-i)).Parse("x"))
	}
	eleven := template.New("root")
	for i := range 11 {
		template.Must(eleven.New(fmt.Sprintf("t%02d", i)).Parse("x"))
	}
	const firstTen = `"t00", "t01", "t02", "t03", "t04", "t05", "t06", "t07", "t08", "t09"`
	for _, tc := range []struct {
		name      string
		templates *template.Template
		ask, want string
	}{
		{"file path", files, "templates/orders.html", `template "templates/orders.html" is not defined; did you mean "orders.html"?`},
		{"empty name", files, "", `a template name is required; defined templates are "orders.html", "shelf"`},
		{"none defined", template.New(""), "x", `template "x" is not defined; no templates are defined; parse them before view.New`},
		{"twelve", twelve, "x", `template "x" is not defined; defined templates are ` + firstTen + ` and 2 more`},
		{"eleven beside an empty root", eleven, "x", `template "x" is not defined; defined templates are ` + firstTen + ` and 1 more`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := renderError(t, tc.templates, 200, tc.ask, nil)
			if got.Code != CodeUnknownTemplate || got.Message != tc.want {
				t.Fatalf("got  %v\nwant %s", got, tc.want)
			}
		})
	}
}

func TestUnknownTemplateSuggestsSimilarNames(t *testing.T) {
	templates := template.New("")
	names := []string{"turntable-card", "Header", "header-wide", "page-a", "page-b", "page-c", "page-d", "ab"}
	for i := len(names); i < 150; i++ {
		names = append(names, fmt.Sprintf("item%03d", i))
	}
	for _, name := range names {
		template.Must(templates.New(name).Parse("x"))
	}
	const list = `defined templates are "Header", "ab", "header-wide", "item008", "item009", "item010", "item011", "item012", "item013", "item014" and 140 more`
	for name, want := range map[string]string{
		"turntable-cards": `did you mean "turntable-card"?`,
		"turntable":       `did you mean "turntable-card"?`,
		"header":          `did you mean "Header"?`,
		"page":            list,
		"pa":              list,
		"xabx":            list,
		"missing":         list,
	} {
		got := renderError(t, templates, 200, name, nil)
		if want = fmt.Sprintf("template %q is not defined; %s", name, want); got.Code != CodeUnknownTemplate || got.Message != want {
			t.Errorf("got  %v\nwant %s", got, want)
		}
	}
}

func TestExecuteFailureLocatesWithoutTheReason(t *testing.T) {
	const secret = "visitor-secret"
	fail := template.FuncMap{
		"fail": func(s string) (string, error) { return "", errors.New("refused " + s) },
		"forge": func() (string, error) {
			return "", errors.New(`template: forged:1:2: executing "` + secret + `" at <x`)
		},
	}
	parse := func(name, text string) *template.Template {
		return template.Must(template.New(name).Funcs(fail).Parse(text))
	}
	data := map[string]string{"Value": secret}
	for _, tc := range []struct {
		name      string
		templates *template.Template
		ask, want string
	}{
		{"nested", parse("orders.html", "{{define \"shelf\"}}\n  {{fail .Value}}{{end}}{{define \"slip\"}}{{template \"shelf\" .}}{{end}}"), "slip",
			`template "slip" failed at orders.html:2:4 in "shelf"; unwrap this error for the reason`},
		{"direct", parse("page", "{{fail .Value}}"), "page",
			`template "page" failed at page:1:2 in "page"; unwrap this error for the reason`},
		{"escaped context", parse("page", "{{define \"cell\"}}{{fail .Value}}{{end}}<a title=\"{{template \"cell\" .}}\">"), "page",
			`template "page" failed at page:1:19 in "cell"; unwrap this error for the reason`},
		{"quoted name", parse("page", "{{define \"a\\\"b\"}}{{fail .Value}}{{end}}{{template \"a\\\"b\" .}}"), "page",
			`template "page" failed at page:1:19 in "a\"b"; unwrap this error for the reason`},
		{"forged reason", parse("page", "{{forge}}"), "page",
			`template "page" failed at page:1:2 in "page"; unwrap this error for the reason`},
		{"colon in the file name", parse("a:b", "{{fail .Value}}"), "a:b",
			`template "a:b" failed; unwrap this error for the reason`},
		{"unsafe context", parse("page", "\n<a href=\"{{if .Value}}\"{{end}}>"), "page",
			`template "page" failed at page:2:14; unwrap this error for the reason`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := renderError(t, tc.templates, 200, tc.ask, data)
			if got.Code != CodeExecuteFailed || got.Message != tc.want {
				t.Errorf("got  %v\nwant %s\nreason %v", got, tc.want, errors.Unwrap(got))
			}
			if text := got.Error(); strings.Contains(text, secret) || strings.Contains(text, "refused") {
				t.Errorf("error shows the reason: %s", text)
			}
			if reason := errors.Unwrap(got); reason == nil || !strings.HasPrefix(reason.Error(), "execute template: ") {
				t.Errorf("Unwrap = %v, want the reason", reason)
			}
		})
	}
}

func TestExecuteMessageFallsBackToTheName(t *testing.T) {
	const want = `template "page" failed; unwrap this error for the reason`
	for _, text := range []string{
		"visitor-secret",
		`template: page: "page" is an incomplete or empty template`,
		`x template: page:1:2: executing "page" at <.X>: visitor-secret`,
		`template: page:1:2: visitor-secret`,
		`html/template: "page" is an incomplete template`,
		`html/template:page: visitor-secret`,
	} {
		if got := executeMessage("page", map[string]string{"page": "page"}, errors.New(text)); got != want {
			t.Errorf("%s\ngot  %s\nwant %s", text, got, want)
		}
	}
}

func TestInvalidStatusAndCloneFailuresSayWhatToDo(t *testing.T) {
	page := template.Must(template.New("page").Parse("page"))
	for _, status := range []int{0, 199, 204, 205, 304, 600} {
		got := renderError(t, page, status, "page", nil)
		want := fmt.Sprintf("status %d cannot carry a rendered body; use 200 to 599, except 204, 205 and 304", status)
		if got.Code != CodeInvalidStatus || got.Message != want {
			t.Errorf("got  %v\nwant %s", got, want)
		}
	}
	if err := page.Execute(io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	_, err := New(page)
	const want = "invalid_state: templates cannot be cloned; make them with template.ParseFS, and call New before executing them"
	if err == nil || err.Error() != want {
		t.Errorf("got  %v\nwant %s", err, want)
	}
}

func TestUnusableValuesSayHowToGetThem(t *testing.T) {
	page, err := New(template.Must(template.New("page").Parse("page")))
	if err != nil {
		t.Fatal(err)
	}
	newError := func(templates *template.Template) error {
		_, err := New(templates)
		return err
	}
	var missing *Renderer
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"nil templates", newError(nil), "nil templates; parse them with template.ParseFS and check its error"},
		{"zero-value template", newError(new(template.Template)), "templates cannot be cloned; make them with template.ParseFS, and call New before executing them"},
		{"nil renderer", missing.Render(httptest.NewRecorder(), 200, "page", nil), "nil renderer; create one with view.New and check its error"},
		{"zero-value renderer", (&Renderer{}).Render(httptest.NewRecorder(), 200, "page", nil), "zero-value renderer; create one with view.New"},
		{"nil writer", page.Render(nil, 200, "page", nil), "nil response writer; pass the Response of the handler's Ctx"},
	} {
		if want := "invalid_state: " + tc.want; tc.err == nil || tc.err.Error() != want {
			t.Errorf("%s\ngot  %v\nwant %s", tc.name, tc.err, want)
		}
	}
}

type goneWriter struct{ *httptest.ResponseRecorder }

func (goneWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestWriteFailureSaysTheVisitorUsuallyLeft(t *testing.T) {
	page, err := New(template.Must(template.New("page").Parse("page")))
	if err != nil {
		t.Fatal(err)
	}
	err = page.Render(goneWriter{httptest.NewRecorder()}, 200, "page", nil)
	const want = "rendered response write failed; usually the visitor left, and there's nothing to do; otherwise, unwrap this error for the reason"
	var typed *Error
	if !errors.As(err, &typed) || typed.Message != want || !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("got  %v\nwant %s", err, want)
	}
	if got := (*Error)(nil).Error(); got != "nil *view.Error returned as an error; return a plain nil instead" {
		t.Errorf("nil error: %s", got)
	}
}
