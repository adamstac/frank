package vite

import (
	"strconv"
	"testing"
)

const (
	wantRebuild = "; run `vite build` again, then `go build`; if it still fails, this Vite writes a manifest format that this Frank doesn't know"
	wantEmbed   = "; run `vite build` again, then `go build`, and use the all: prefix in go:embed because Go skips names starting with _ or a dot"
)

func wantOutputDir(value string) string {
	return "invalid_state: outputDir " + strconv.Quote(value) + " is invalid; use the folder's path in the embed.FS, such as \"dist\", with no leading / or ./ and no trailing slash"
}

func TestProductionErrorsSayWhatToDo(t *testing.T) {
	for _, tc := range []struct{ dir, want string }{
		{"testdata/absent/dist", "invalid_manifest: nothing is embedded at \"testdata/absent/dist\"; run `vite build` before `go build`, and check that outputDir is the path of Vite's output folder in the embed.FS"},
		{"testdata/README.md", "invalid_manifest: nothing is embedded at \"testdata/README.md\"; run `vite build` before `go build`, and check that outputDir is the path of Vite's output folder in the embed.FS"},
		{"testdata/no-manifest-file/dist", "invalid_manifest: \"testdata/no-manifest-file/dist/.vite/manifest.json\" isn't embedded; set `build.manifest: true` in the Vite config, use the all: prefix in go:embed because Go skips names starting with a dot, and run `vite build` before `go build`"},
		{"testdata/malformed/dist", "invalid_manifest: \"testdata/malformed/dist/.vite/manifest.json\" can't be decoded as a Vite manifest" + wantRebuild},
		{"testdata/empty/dist", "invalid_manifest: \"testdata/empty/dist/.vite/manifest.json\" is empty" + wantRebuild},
		{"testdata/trailing/dist", "invalid_manifest: \"testdata/trailing/dist/.vite/manifest.json\" has extra data after the manifest" + wantRebuild},
		{"testdata/newer/dist", "invalid_manifest: \"testdata/newer/dist/.vite/manifest.json\" can't be decoded at key \"version\"" + wantRebuild},
		{"testdata/no-file/dist", "invalid_manifest: key \"src/main.ts\" in \"testdata/no-file/dist/.vite/manifest.json\" has no file" + wantRebuild},
		{"testdata/bad-reference/dist", "invalid_manifest: key \"frontend/main.ts\" in the Vite manifest refers to key \"missing\", which isn't there; run `vite build` again, then `go build`"},
		{"testdata/bad-path/dist", "invalid_manifest: the Vite manifest lists \"../main-A.js\", but every output must be under assets/; in the Vite config keep build.assetsDir as \"assets\", and start any entryFileNames, chunkFileNames and assetFileNames with \"assets/\""},
		{"./dist", wantOutputDir("./dist")},
		{"dist/", wantOutputDir("dist/")},
		{"/dist", wantOutputDir("/dist")},
		{"", wantOutputDir("")},
		{"testdata/missing/dist", "missing_output: the Vite manifest lists \"testdata/missing/dist/assets/missing-A.js\", which isn't embedded; if `vite build --watch` is running, stop it first" + wantEmbed},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			_, err := NewProduction(fixtures, tc.dir)
			if err == nil || err.Error() != tc.want {
				t.Errorf("error = %v\nwant    %s", err, tc.want)
			}
		})
	}
}

func TestEntryErrorsSayWhatToDo(t *testing.T) {
	for _, tc := range []struct{ dir, source, want string }{
		{"testdata/many-entries/dist", "mian.ts", `unknown_entry: "mian.ts" isn't an entry in the Vite manifest; its entries include "a.ts", "b.ts", "c.ts"`},
		{"testdata/valid/dist", "_shared.js", `unknown_entry: "_shared.js" isn't an entry in the Vite manifest; its entries include "frontend/main.ts", "frontend/other.ts"`},
		{"testdata/no-entries/dist", "main.ts", "unknown_entry: \"main.ts\" isn't an entry in the Vite manifest; it has no entries, so add this one to the Vite config's build input and run `vite build` again"},
		{"testdata/valid/dist", "/src/main.ts", `invalid_source: source key "/src/main.ts" is invalid; use the entry's path from the Vite root, such as "src/main.ts", with no leading / or ./`},
		{"testdata/valid/dist", "./src/main.ts", `invalid_source: source key "./src/main.ts" is invalid; use the entry's path from the Vite root, such as "src/main.ts", with no leading / or ./`},
	} {
		t.Run(tc.source, func(t *testing.T) {
			assets, err := NewProduction(fixtures, tc.dir)
			if err != nil {
				t.Fatal(err)
			}
			_, err = assets.Entry(tc.source)
			if err == nil || err.Error() != tc.want {
				t.Errorf("error = %v\nwant    %s", err, tc.want)
			}
		})
	}
}
