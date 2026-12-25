package vite

import (
	"reflect"
	"strings"
	"testing"
)

func TestOneStylesheetBuildsStyleEveryEntry(t *testing.T) {
	for _, tc := range []struct{ dir, source, style string }{
		{"testdata/vite7/one-stylesheet", "src/own-first.ts", "/assets/style-Cb6iee_M.css"},
		{"testdata/vite7/one-stylesheet", "src/own-last.ts", "/assets/style-Cb6iee_M.css"},
		{"testdata/vite8/one-stylesheet", "src/own-first.ts", "/assets/style-DZlWSU8p.css"},
		{"testdata/vite8/one-stylesheet", "src/own-last.ts", "/assets/style-DZlWSU8p.css"},
		{"testdata/vite7/one-stylesheet-one-entry", "src/own-last.ts", "/assets/style-COWuKBm_.css"},
		{"testdata/vite8/one-stylesheet-one-entry", "src/own-last.ts", "/assets/style-DOcj2-h4.css"},
		{"testdata/vite7/one-stylesheet-own-style", "src/both.ts", "/assets/style-BDGFbe10.css"},
		{"testdata/vite7/one-stylesheet-own-style", "src/plain.ts", "/assets/style-BDGFbe10.css"},
		{"testdata/vite8/one-stylesheet-own-style", "src/both.ts", "/assets/style-BDGFbe10.css"},
		{"testdata/vite8/one-stylesheet-own-style", "src/plain.ts", "/assets/style-BDGFbe10.css"},
	} {
		t.Run(tc.dir+"/"+tc.source, func(t *testing.T) {
			if styles, want := stylesOf(t, tc.dir, tc.source), []string{tc.style}; !reflect.DeepEqual(styles, want) {
				t.Errorf("Styles = %q, want %q", styles, want)
			}
		})
	}
}

func TestOneStylesheetIsTheFullOne(t *testing.T) {
	for _, version := range []string{"vite7", "vite8"} {
		dir := "testdata/" + version + "/one-stylesheet-own-style"
		for _, style := range stylesOf(t, dir, "src/plain.ts") {
			content, err := fixtures.ReadFile(dir + style)
			if err != nil {
				t.Fatal(err)
			}
			for _, rule := range []string{".main{", ".b{", ".root{"} {
				if !strings.Contains(string(content), rule) {
					t.Errorf("%s: %s has no %s rule", version, style, rule)
				}
			}
		}
	}
}

func stylesOf(t *testing.T, dir, source string) []string {
	t.Helper()
	assets, err := NewProduction(fixtures, dir)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := assets.Entry(source)
	if err != nil {
		t.Fatal(err)
	}
	return entry.Styles
}

func TestOwnStylesheetIsNotLinkedFromOtherEntries(t *testing.T) {
	for _, tc := range []struct{ name, dir string }{
		{"imported on demand, the only CSS", "root-style-lazy-only"},
		{"imported on demand, with other CSS", "root-style-lazy-with-css"},
		{"imported by a glob", "root-style-glob"},
		{"imported on demand, named by no script", "root-style-lazy-hidden"},
		{"used as an asset, named by no script", "root-style-asset-hidden"},
		{"an entry", "root-style-style-entry"},
	} {
		for _, version := range []string{"vite7", "vite8"} {
			t.Run(version+"/"+tc.name, func(t *testing.T) {
				if styles := stylesOf(t, "testdata/"+version+"/"+tc.dir, "src/plain.ts"); len(styles) != 0 {
					t.Errorf("Styles = %q, want none", styles)
				}
			})
		}
	}
	for _, dir := range []string{"testdata/shared-src/dist", "testdata/shared-type/dist"} {
		t.Run(dir, func(t *testing.T) {
			if styles := stylesOf(t, dir, "main.ts"); len(styles) != 0 {
				t.Errorf("Styles = %q, want none", styles)
			}
		})
	}
}

func TestOwnStylesheetUsedAsAnAssetIsNotLinked(t *testing.T) {
	for _, tc := range []struct{ dir, style string }{
		{"own-style", "/assets/newurl-DAW7TvUU.css"},
		{"own-style-one-stylesheet", "/assets/style-DAW7TvUU.css"},
	} {
		for _, version := range []string{"vite7", "vite8"} {
			t.Run(version+"/"+tc.dir, func(t *testing.T) {
				assets, err := NewProduction(fixtures, "testdata/"+version+"/"+tc.dir)
				if err != nil {
					t.Fatal(err)
				}
				entry, err := assets.Entry("src/newurl.ts")
				if err != nil {
					t.Fatal(err)
				}
				if want := []string{tc.style}; !reflect.DeepEqual(entry.Styles, want) {
					t.Errorf("Styles = %q, want %q", entry.Styles, want)
				}
			})
		}
	}
}
