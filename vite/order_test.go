package vite

import (
	"html/template"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"testing"

	"frankgo.dev/frank/view"
)

var stylesheetLink = regexp.MustCompile(`<link rel="stylesheet"[^>]* href="([^"]+)">`)

func TestStylesFollowTheOrderOfVitesOwnHTML(t *testing.T) {
	for _, version := range []string{"vite7", "vite8"} {
		assets, err := NewProduction(fixtures, "testdata/"+version+"/order")
		if err != nil {
			t.Fatal(err)
		}

		for name, links := range map[string]int{"last": 4, "first": 4, "own-last": 2, "own-first": 2} {
			t.Run(version+"/"+name, func(t *testing.T) {
				page, err := fs.ReadFile(fixtures, "testdata/"+version+"/order-html/"+name+".html")
				if err != nil {
					t.Fatal(err)
				}
				var want []string
				for _, match := range stylesheetLink.FindAllSubmatch(page, -1) {
					want = append(want, string(match[1]))
				}
				if len(want) != links {
					t.Fatalf("the page links %q, want %d stylesheets", want, links)
				}
				entry, err := assets.Entry("src/" + name + ".ts")
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(entry.Styles, want) {
					t.Errorf("Styles = %q\nVite's HTML links %q", entry.Styles, want)
				}
			})
		}
	}
}

func TestStylesheetEntry(t *testing.T) {
	templates := template.Must(template.New("page").Parse(
		`{{range .Styles}}<link rel="stylesheet" href="{{.}}">{{end}}{{range .Scripts}}<script type="module" src="{{.}}"></script>{{end}}`))
	views, err := view.New(templates)
	if err != nil {
		t.Fatal(err)
	}
	render := func(t *testing.T, entry Entry) string {
		t.Helper()
		response := httptest.NewRecorder()
		if err := views.Render(response, http.StatusOK, "page", entry); err != nil {
			t.Fatal(err)
		}
		return response.Body.String()
	}
	for _, version := range []string{"vite7", "vite8"} {
		t.Run(version, func(t *testing.T) {
			assets, err := NewProduction(fixtures, "testdata/"+version+"/order")
			if err != nil {
				t.Fatal(err)
			}
			entry, err := assets.Entry("src/print.css")
			if err != nil {
				t.Fatal(err)
			}
			if want := (Entry{Scripts: []string{}, Styles: []string{"/assets/print-CaeD3iXd.css"}}); !reflect.DeepEqual(entry, want) {
				t.Errorf("entry = %#v, want %#v", entry, want)
			}
			if got, want := render(t, entry), `<link rel="stylesheet" href="/assets/print-CaeD3iXd.css">`; got != want {
				t.Errorf("page = %s, want %s", got, want)
			}
		})
	}

	t.Run("development", func(t *testing.T) {
		assets, err := NewDevelopment("http://127.0.0.1:5173")
		if err != nil {
			t.Fatal(err)
		}
		entry, err := assets.Entry("src/print.css")
		if err != nil {
			t.Fatal(err)
		}
		want := `<script type="module" src="http://127.0.0.1:5173/@vite/client"></script><script type="module" src="http://127.0.0.1:5173/src/print.css"></script>`
		if got := render(t, entry); got != want {
			t.Errorf("page = %s, want %s", got, want)
		}
	})
}
