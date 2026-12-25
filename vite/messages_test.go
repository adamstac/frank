package vite

import (
	"strconv"
	"testing"

	"frankgo.dev/frank"
)

const (
	wantRebuild = "; run `npx vite build` in the folder of the Vite config, then build your Go program again; if it still fails, this Vite writes a manifest format that this Frank doesn't know"
	wantEmbed   = "; use the all: prefix in go:embed because Go skips names starting with _ or a dot, and run `npx vite build` in the folder of the Vite config, then build your Go program again"
	wantInput   = "; to add it, put it in the build input in the Vite config, and run `npx vite build` in the folder of the Vite config, then build your Go program again"
)

func wantOutputDir(value string) string {
	return "invalid_state: outputDir " + strconv.Quote(value) + " is invalid; use the folder's path in the embed.FS, such as \"dist\", with no leading / or ./ and no trailing slash"
}

func TestProductionErrorsSayWhatToDo(t *testing.T) {
	for _, tc := range []struct{ dir, want string }{
		{"testdata/absent/dist", "invalid_manifest: nothing is embedded at \"testdata/absent/dist\"; check that outputDir is the path of Vite's output folder in the embed.FS, and run `npx vite build` in the folder of the Vite config, then build your Go program again"},
		{"testdata/README.md", "invalid_manifest: nothing is embedded at \"testdata/README.md\"; check that outputDir is the path of Vite's output folder in the embed.FS, and run `npx vite build` in the folder of the Vite config, then build your Go program again"},
		{"testdata/no-manifest-file/dist", "invalid_manifest: \"testdata/no-manifest-file/dist/.vite/manifest.json\" isn't embedded; set `build.manifest: true` in the Vite config, use the all: prefix in go:embed because Go skips names starting with a dot, and run `npx vite build` in the folder of the Vite config, then build your Go program again"},
		{"testdata/malformed/dist", "invalid_manifest: \"testdata/malformed/dist/.vite/manifest.json\" can't be decoded as a Vite manifest" + wantRebuild},
		{"testdata/empty/dist", "invalid_manifest: \"testdata/empty/dist/.vite/manifest.json\" is empty" + wantRebuild},
		{"testdata/trailing/dist", "invalid_manifest: \"testdata/trailing/dist/.vite/manifest.json\" has extra data after the manifest" + wantRebuild},
		{"testdata/newer/dist", "invalid_manifest: \"testdata/newer/dist/.vite/manifest.json\" can't be decoded at key \"version\"" + wantRebuild},
		{"testdata/no-file/dist", "invalid_manifest: key \"src/main.ts\" in \"testdata/no-file/dist/.vite/manifest.json\" has no file" + wantRebuild},
		{"testdata/bad-reference/dist", "invalid_manifest: key \"frontend/main.ts\" in the Vite manifest refers to key \"missing\", which isn't there; run `npx vite build` in the folder of the Vite config, then build your Go program again"},
		{"testdata/bad-path/dist", "invalid_manifest: the Vite manifest lists \"../main-A.js\", but every output must be under assets/; in the Vite config keep build.assetsDir as \"assets\", and start any entryFileNames, chunkFileNames and assetFileNames with \"assets/\"; run `npx vite build` in the folder of the Vite config, then build your Go program again"},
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
		{"testdata/many-entries/dist", "mian.ts", `unknown_entry: "mian.ts" isn't an entry in the Vite manifest, whose entries include "a.ts", "b.ts", "c.ts"` + wantInput},
		{"testdata/valid/dist", "_shared.js", `unknown_entry: "_shared.js" isn't an entry in the Vite manifest, whose entries include "frontend/main.ts", "frontend/other.ts"` + wantInput},
		{"testdata/no-entries/dist", "main.ts", `unknown_entry: "main.ts" isn't an entry in the Vite manifest, which has no entries` + wantInput},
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

func TestDevelopmentOriginSaysWhatToPass(t *testing.T) {
	const want = `invalid_origin: development origin must be Vite's address without a path, such as "http://127.0.0.1:5173"; pass a base path with WithBase`
	for _, origin := range []string{"", "localhost:5173", "http://127.0.0.1:5173/app/", "http://127.0.0.1:5173/_frank/dev/abc", "ws://127.0.0.1:5173", "http://user:secret@127.0.0.1:5173"} {
		if _, err := NewDevelopment(origin); err == nil || err.Error() != want {
			t.Errorf("NewDevelopment(%q)\ngot  %v\nwant %s", origin, err, want)
		}
	}
	if _, err := NewDevelopment("http://127.0.0.1:5173", WithBase("/app/")); err != nil {
		t.Errorf("following the message: %v", err)
	}
}

func TestUnusableAssetsSayHowToGetThem(t *testing.T) {
	development, err := NewDevelopment("http://127.0.0.1:5173")
	if err != nil {
		t.Fatal(err)
	}
	entryError := func(assets *Assets) error {
		_, err := assets.Entry("src/main.ts")
		return err
	}
	const (
		unusable = "invalid_state: assets are nil or a zero value; create them with vite.NewProduction or vite.NewDevelopment and check its error"
		context  = "invalid_state: the context must have a response and a request; register this handler with app.Get(vite.AssetPattern, assets.Handler())"
	)
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"nil Entry", entryError(nil), unusable},
		{"nil Handler", (*Assets)(nil).Handler()(&frank.Ctx{}), unusable},
		{"zero Entry", entryError(&Assets{}), unusable},
		{"zero Handler", (&Assets{}).Handler()(&frank.Ctx{}), unusable},
		{"nil context", development.Handler()(nil), context},
		{"empty context", development.Handler()(&frank.Ctx{}), context},
	} {
		if tc.err == nil || tc.err.Error() != tc.want {
			t.Errorf("%s\ngot  %v\nwant %s", tc.name, tc.err, tc.want)
		}
	}
}

func TestBaseErrorsShowACorrectBase(t *testing.T) {
	const want = `invalid_state: development base must be Vite's base as a clean path that begins and ends with a slash, such as "/app/"`
	for _, base := range []string{"app", "/app", "/a//b/", "/../a/"} {
		if _, err := NewDevelopment("http://127.0.0.1:5173", WithBase(base)); err == nil || err.Error() != want {
			t.Errorf("WithBase(%q)\ngot  %v\nwant %s", base, err, want)
		}
	}
	const option = "invalid_state: development option must not be nil; pass vite.WithBase, or leave it out"
	if _, err := NewDevelopment("http://127.0.0.1:5173", nil); err == nil || err.Error() != option {
		t.Errorf("got  %v\nwant %s", err, option)
	}
}
