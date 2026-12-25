package inspection

import (
	"context"
	"path/filepath"
	"testing"

	"frankgo.dev/frank"
)

func TestSourceErrorsQuoteUnprintableFileNames(t *testing.T) {
	root := t.TempDir()
	const problem = " has a source file that cannot be found; build and inspect where the source is"
	for file, shown := range map[string]string{
		"a\x1b[31mred.go": `"a\x1b[31mred.go"`,
		"a\u202eb.go":     `"a\u202eb.go"`,
		"a.go:1: b.go":    `"a.go:1: b.go"`,
		"a  b.go":         `"a  b.go"`,
		"café menu.go":    "café menu.go",
	} {
		_, err := normalizeSource(context.Background(), root, frank.Route{Method: "GET", Pattern: "/x", Source: frank.Source{File: filepath.Join(root, file), Line: 7}})
		if got, want := protocolMessage(t, err, CodeInvalidSource), `route "GET /x" at `+shown+":7"+problem; got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
}
