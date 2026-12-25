package frank

import (
	"errors"
	"strings"
	"testing"
	"unicode"
)

func TestDiagnosticTextIsPrintable(t *testing.T) {
	const odd = "\u202e\x1b[2K\u0085"
	handler := func(*Ctx) error { return nil }
	failures := map[string]error{}
	declare := func(name string, change func(*App) error) {
		app, err := New()
		if err != nil {
			t.Fatal(err)
		}
		failures[name] = errors.Join(change(app), app.Build())
	}
	declare("method", func(a *App) error { return a.Handle("GET"+odd, "/a", handler) })
	declare("pattern", func(a *App) error { return a.Get(odd, handler) })
	declare("wildcard", func(a *App) error { return a.Get("/{"+odd+"}", handler) })
	declare("handler", func(a *App) error { return a.Get("/"+odd, nil) })
	declare("option", func(a *App) error { return a.Get("/"+odd, handler, nil) })
	declare("group prefix", func(a *App) error { _, err := a.Group(odd + "/"); return err })
	declare("repeated route", func(a *App) error { return errors.Join(a.Get("/"+odd, handler), a.Get("/"+odd, handler)) })
	declare("repeated name", func(a *App) error {
		return errors.Join(a.Get("/a", handler, Name(odd)), a.Get("/b", handler, Name(odd)))
	})
	declare("conflict", func(a *App) error {
		return errors.Join(a.Get("/"+odd+"/{x}", handler), a.Get("/{x}/"+odd, handler))
	})
	declare("frozen route", func(a *App) error { return errors.Join(a.Build(), a.Get("/"+odd, handler)) })
	declare("suggested name", func(a *App) error {
		if err := errors.Join(a.Get("/a", handler, Name("song"+odd)), a.Build()); err != nil {
			t.Fatal(err)
		}
		_, err := a.Path("song", nil)
		return err
	})
	for name, err := range failures {
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		text := err.Error()
		if !strings.Contains(text, `\u202e`) {
			t.Errorf("%s: %q doesn't show the value", name, text)
		}
		if strings.ContainsFunc(text, func(r rune) bool { return r != '\n' && !unicode.IsPrint(r) }) {
			t.Errorf("%s: %q isn't printable", name, text)
		}
	}
	for file, want := range map[string]string{
		"a\n\u202eb.go": ` at "a\n\u202eb.go":7`,
		"a.go:1: b.go":  ` at "a.go:1: b.go":7`,
		"a  b.go":       ` at "a  b.go":7`,
		"日本 my café.go": " at 日本 my café.go:7",
	} {
		if got := at(Source{File: "/nowhere/" + file, Line: 7}); got != want {
			t.Errorf("location = %s, want %s", got, want)
		}
	}
}
