package buildidentity

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"testing"
	"time"
)

func TestFromBuildInfoAndSources(t *testing.T) {
	for _, test := range []struct {
		name     string
		module   debug.Module
		settings []debug.BuildSetting
		version  string
		source   Source
	}{
		{"module", debug.Module{Path: modulePath, Version: "v1.2.3"}, nil, "v1.2.3", SourceModule},
		{"checkout", debug.Module{Path: modulePath, Version: "(devel)"}, []debug.BuildSetting{{Key: "vcs.revision", Value: "abc"}}, "devel", SourceCheckout},
		{"local replacement", debug.Module{Path: modulePath, Version: "v1", Replace: &debug.Module{Path: "/private/secret"}}, nil, "v1", SourceLocalReplace},
		{"module replacement", debug.Module{Path: modulePath, Version: "v1", Replace: &debug.Module{Path: "example.com/fork", Version: "v2"}}, nil, "v1", SourceModuleReplace},
	} {
		t.Run(test.name, func(t *testing.T) {
			info := &debug.BuildInfo{Main: test.module, Settings: test.settings}
			id, err := FromBuildInfo(info)
			version, displayErr := DisplayVersion(id.Version)
			if err != nil || displayErr != nil || version != test.version || classify(id, test.settings) != test.source {
				t.Fatalf("id=%#v source=%q err=%v", id, classify(id, test.settings), err)
			}
		})
	}
}

func TestMalformedVersionTokensAreUnavailable(t *testing.T) {
	for _, version := range []string{"v1.0.0 dirty", "v1.0.0\nextra", "v1\x00", "v1\x7f", "v1.é", "v1=bad"} {
		if _, err := FromBuildInfo(&debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: version}}); err != ErrUnavailable {
			t.Fatalf("version=%q err=%v", version, err)
		}
		if output, err := DisplayVersion(version); err != ErrUnavailable || output != "" {
			t.Fatalf("version=%q output=%q err=%v", version, output, err)
		}
		module := debug.Module{Path: modulePath, Version: "v1", Replace: &debug.Module{Path: "example.com/replacement", Version: version}}
		if _, err := FromBuildInfo(&debug.BuildInfo{Main: module}); err != ErrUnavailable {
			t.Fatalf("replacement version=%q err=%v", version, err)
		}
	}
	for _, version := range []string{"v1.2.3", "v1.2.3+incompatible", "v1.2.3-0.20260801120000-abcdefabcdef", "v1.2.3-GoEscape", "", "(devel)"} {
		if _, err := FromBuildInfo(&debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: version}}); err != nil {
			t.Fatalf("valid version=%q err=%v", version, err)
		}
	}
}

func TestRunningBuildInfoValidation(t *testing.T) {
	valid := &debug.BuildInfo{Path: commandPath, Main: debug.Module{Path: modulePath, Version: "v1"}}
	for _, test := range []struct {
		name string
		info *debug.BuildInfo
		ok   bool
	}{
		{"absent", nil, false},
		{"nil despite available", nil, true},
		{"wrong command", &debug.BuildInfo{Path: "example.com/other", Main: valid.Main}, true},
		{"wrong main module", &debug.BuildInfo{Path: commandPath, Main: debug.Module{Path: "example.com/other", Version: "v1"}}, true},
		{"malformed version", &debug.BuildInfo{Path: commandPath, Main: debug.Module{Path: modulePath, Version: "v1 bad"}}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := fromRunningBuildInfo(test.info, test.ok); err != ErrUnavailable {
				t.Fatalf("error=%v", err)
			}
		})
	}
	if identity, source, err := fromRunningBuildInfo(valid, true); err != nil || identity.Version != "v1" || source != SourceModule {
		t.Fatalf("identity=%#v source=%q error=%v", identity, source, err)
	}
}

func TestSelectionUnavailable(t *testing.T) {
	for _, info := range []*debug.BuildInfo{
		nil,
		{},
		{Deps: []*debug.Module{{Path: modulePath}, {Path: modulePath}}},
		{Deps: []*debug.Module{{Path: modulePath, Replace: &debug.Module{}}}},
	} {
		if _, err := FromBuildInfo(info); err != ErrUnavailable {
			t.Fatalf("info=%#v err=%v", info, err)
		}
	}
}

func TestFrankMainModuleTakesPrecedenceOverDependencies(t *testing.T) {
	info := &debug.BuildInfo{
		Main: debug.Module{Path: modulePath, Version: "main-version"},
		Deps: []*debug.Module{{Path: modulePath, Version: "dependency-version"}},
	}
	id, err := FromBuildInfo(info)
	if err != nil || id.Version != "main-version" {
		t.Fatalf("identity=%#v err=%v", id, err)
	}
}

func TestEqualCompleteIdentity(t *testing.T) {
	base := Identity{Path: modulePath, Version: "v1", Sum: "sum1", ReplacementPresent: true, ReplacementPath: "/opaque/path", ReplacementVersion: "v2", ReplacementSum: "sum2"}
	if !Equal(base, base) {
		t.Fatal("identical records differ")
	}
	for _, changed := range []Identity{
		{Path: "example.com/other", Version: "v1", ReplacementPresent: true, ReplacementPath: "/opaque/path", ReplacementVersion: "v2"},
		{Path: modulePath, Version: "other", ReplacementPresent: true, ReplacementPath: "/opaque/path", ReplacementVersion: "v2"},
		{Path: modulePath, Version: "v1"},
		{Path: modulePath, Version: "v1", ReplacementPresent: true, ReplacementPath: "/different", ReplacementVersion: "v2"},
		{Path: modulePath, Version: "v1", ReplacementPresent: true, ReplacementPath: "/opaque/path", ReplacementVersion: "other"},
	} {
		if Equal(base, changed) {
			t.Fatalf("mismatch accepted: %#v", changed)
		}
	}
	for _, clear := range []func(*Identity){
		func(identity *Identity) { identity.Sum = "" },
		func(identity *Identity) { identity.ReplacementSum = "" },
	} {
		missingSum := base
		clear(&missingSum)
		if !Equal(base, missingSum) || !Equal(missingSum, base) {
			t.Fatal("one-sided missing sum should compare symmetrically")
		}
	}
	badSum := base
	badSum.Sum = "different"
	if Equal(base, badSum) {
		t.Fatal("comparable original sum mismatch accepted")
	}
	badSum = base
	badSum.ReplacementSum = "different"
	if Equal(base, badSum) {
		t.Fatal("comparable replacement sum mismatch accepted")
	}
	if Equal(Identity{Path: modulePath}, Identity{Path: modulePath, Version: "(devel)"}) {
		t.Fatal("display normalization changed verbatim identity equality")
	}
	if Equal(
		Identity{Path: modulePath, Version: "v1", ReplacementPresent: true, ReplacementPath: "/same"},
		Identity{Path: modulePath, Version: "v1", ReplacementPresent: true, ReplacementPath: "/same", ReplacementVersion: "(devel)"},
	) {
		t.Fatal("replacement display normalization changed verbatim identity equality")
	}
	versioned := Identity{Path: modulePath, Version: "v1", ReplacementPresent: true, ReplacementPath: "example.com/fork", ReplacementVersion: "v2"}
	if !Equal(versioned, versioned) || Equal(versioned, Identity{Path: modulePath, Version: "v1", ReplacementPresent: true, ReplacementPath: "example.com/fork", ReplacementVersion: "v3"}) {
		t.Fatal("versioned replacement equality is not exact")
	}
}

func TestVerifyCombinedDecision(t *testing.T) {
	valid := Identity{Path: modulePath, Version: "v1"}
	for _, test := range []struct {
		name     string
		left     Identity
		leftErr  error
		right    Identity
		rightErr error
		expected error
	}{
		{"left unavailable", Identity{}, ErrUnavailable, valid, nil, ErrUnavailable},
		{"right unavailable", valid, nil, Identity{}, ErrUnavailable, ErrUnavailable},
		{"both unavailable", Identity{}, ErrUnavailable, Identity{}, ErrUnavailable, ErrUnavailable},
		{"equal", valid, nil, valid, nil, nil},
		{"unequal", valid, nil, Identity{Path: modulePath, Version: "v2"}, nil, ErrMismatch},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := Verify(test.left, test.leftErr, test.right, test.rightErr); err != test.expected {
				t.Fatalf("error=%v expected=%v", err, test.expected)
			}
		})
	}
}

func TestReadFileRealProjectPinnedModuleAndWorkspaceBuilds(t *testing.T) {
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	moduleRoot := filepath.Clean(filepath.Join(workingDirectory, "..", ".."))
	identities := map[string]Identity{}
	for _, mode := range []string{"module-relative", "module-absolute", "workspace"} {
		t.Run(mode, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			app := filepath.Join(root, "app")
			if err := os.Mkdir(app, 0o700); err != nil {
				t.Fatal(err)
			}
			goMod := "module fixture\n\ngo 1.25\n\nrequire frankgo.dev/frank v0.0.0\n\ntool frankgo.dev/frank/cmd/frank\n"
			if mode == "module-relative" {
				relativeRoot, err := filepath.Rel(app, moduleRoot)
				if err != nil {
					t.Fatal(err)
				}
				goMod += "replace frankgo.dev/frank => " + filepath.ToSlash(relativeRoot) + "\n"
			} else if mode == "module-absolute" {
				goMod += "replace frankgo.dev/frank => " + filepath.ToSlash(moduleRoot) + "\n"
			} else {
				goWork := "go 1.25\n\nuse ./app\n\nreplace frankgo.dev/frank => " + filepath.ToSlash(moduleRoot) + "\n"
				if err := os.WriteFile(filepath.Join(root, "go.work"), []byte(goWork), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(app, "go.mod"), []byte(goMod), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(app, "main.go"), []byte("package main\nimport _ \"frankgo.dev/frank\"\nfunc main() {}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cli, target := filepath.Join(root, "frank"), filepath.Join(root, "target")
			buildRealFixture(t, root, mode, cli, "frankgo.dev/frank/cmd/frank")
			targetPackage := "./app"
			if mode != "workspace" {
				targetPackage = "."
			}
			buildRealFixture(t, root, mode, target, targetPackage)
			runProjectToolVersion(t, root, mode)
			cliIdentity, err := ReadFile(context.Background(), cli)
			if err != nil {
				t.Fatalf("read CLI identity: %v", err)
			}
			targetIdentity, err := ReadFile(context.Background(), target)
			if err != nil {
				t.Fatalf("read target identity: %v", err)
			}
			if !Equal(cliIdentity, targetIdentity) || !cliIdentity.ReplacementPresent {
				t.Fatalf("CLI=%#v target=%#v", cliIdentity, targetIdentity)
			}
			identities[mode] = targetIdentity
		})
	}
	if len(identities) != 3 || identities["module-relative"].ReplacementPath == identities["module-absolute"].ReplacementPath || Equal(identities["module-relative"], identities["module-absolute"]) {
		t.Fatalf("Go replacement tokens were unexpectedly canonicalized: %#v", identities)
	}
	if !Equal(identities["module-absolute"], identities["workspace"]) {
		t.Fatalf("equal token in different contexts did not compare equally: %#v", identities)
	}
	checkout := filepath.Join(t.TempDir(), "checkout-frank")
	buildCheckout := exec.CommandContext(testCommandContext(t), "go", "build", "-o", checkout, "./cmd/frank")
	buildCheckout.Dir = moduleRoot
	buildCheckout.Env = append(os.Environ(), "GOPROXY=off", "GOWORK=off", "GOTOOLCHAIN=go1.26.5")
	if output, err := buildCheckout.CombinedOutput(); err != nil {
		t.Fatalf("build standalone checkout CLI: %v\n%s", err, output)
	}
	checkoutIdentity, err := ReadFile(context.Background(), checkout)
	if err != nil {
		t.Fatal(err)
	}
	if Equal(checkoutIdentity, identities["module-absolute"]) {
		t.Fatalf("standalone checkout unexpectedly matched local replacement: checkout=%#v target=%#v", checkoutIdentity, identities["module-absolute"])
	}
}

func TestEqualReplacementTokenDifferentContexts(t *testing.T) {
	var identities []Identity
	var sourcePaths, markerIdentities []string
	for index := range 2 {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		frank := filepath.Join(root, "frank")
		app := filepath.Join(root, "app")
		if err := os.Mkdir(frank, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(app, 0o700); err != nil {
			t.Fatal(err)
		}
		marker := fmt.Sprintf("distinct-source-%d", index)
		if err := os.WriteFile(filepath.Join(frank, "go.mod"), []byte("module frankgo.dev/frank\n\ngo 1.25\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(frank, "frank.go"), []byte(fmt.Sprintf("package frank\nconst FixtureMarker = %q\n", marker)), 0o600); err != nil {
			t.Fatal(err)
		}
		resolvedSource, err := filepath.EvalSymlinks(frank)
		if err != nil {
			t.Fatal(err)
		}
		sourcePaths = append(sourcePaths, resolvedSource)
		markerIdentities = append(markerIdentities, marker)
		goMod := "module fixture\n\ngo 1.25\n\nrequire frankgo.dev/frank v0.0.0\nreplace frankgo.dev/frank => ../frank\n"
		if err := os.WriteFile(filepath.Join(app, "go.mod"), []byte(goMod), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(app, "main.go"), []byte("package main\nimport _ \"frankgo.dev/frank\"\nfunc main() {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, "target")
		buildRealFixture(t, root, "module-relative", target, ".")
		identity, err := ReadFile(context.Background(), target)
		if err != nil {
			t.Fatal(err)
		}
		identities = append(identities, identity)
	}
	if len(sourcePaths) != 2 || sourcePaths[0] == sourcePaths[1] || markerIdentities[0] == markerIdentities[1] {
		t.Fatalf("fixture sources were not distinct: paths=%q markers=%q", sourcePaths, markerIdentities)
	}
	if len(identities) != 2 || !identities[0].ReplacementPresent || !identities[1].ReplacementPresent || identities[0].ReplacementPath != "../frank" || identities[1].ReplacementPath != "../frank" || !Equal(identities[0], identities[1]) {
		t.Fatalf("same token in different contexts did not preserve record equality: %#v", identities)
	}
}

func TestOfflineVersionedReplacementBuildRecords(t *testing.T) {
	proxy := filepath.Join(t.TempDir(), "proxy")
	writeProxyVersion(t, proxy, "v1.2.0")
	writeProxyVersion(t, proxy, "v1.2.1")
	proxyURL := (&url.URL{Scheme: "file", Path: proxy}).String()
	build := func(name, replacementVersion, pkg string) Identity {
		root := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		goMod := fmt.Sprintf("module fixture\n\ngo 1.25\n\nrequire frankgo.dev/frank v1.0.0\nreplace frankgo.dev/frank => example.com/frankfork %s\n", replacementVersion)
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(goMod), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nimport _ \"frankgo.dev/frank\"\nfunc main() {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		output := filepath.Join(root, "artifact")
		cmd := exec.CommandContext(testCommandContext(t), "go", "build", "-mod=mod", "-o", output, pkg)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOPROXY="+proxyURL, "GOSUMDB=off", "GONOSUMDB=*", "GOWORK=off", "GOTOOLCHAIN=go1.26.5")
		if commandOutput, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build versioned %s: %v\n%s", name, err, commandOutput)
		}
		identity, err := ReadFile(context.Background(), output)
		if err != nil {
			t.Fatal(err)
		}
		return identity
	}
	cli := build("cli", "v1.2.0", "frankgo.dev/frank/cmd/frank")
	matching := build("matching", "v1.2.0", ".")
	mismatching := build("mismatching", "v1.2.1", ".")
	if !Equal(cli, matching) || Equal(cli, mismatching) {
		t.Fatalf("CLI=%#v matching=%#v mismatching=%#v", cli, matching, mismatching)
	}
}

func writeProxyVersion(t *testing.T, proxy, version string) {
	t.Helper()
	directory := filepath.Join(proxy, "example.com", "frankfork", "@v")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	module := "module example.com/frankfork\n\ngo 1.25\n"
	if err := os.WriteFile(filepath.Join(directory, version+".mod"), []byte(module), 0o600); err != nil {
		t.Fatal(err)
	}
	info := fmt.Sprintf("{\"Version\":%q,\"Time\":\"2026-08-01T00:00:00Z\"}\n", version)
	if err := os.WriteFile(filepath.Join(directory, version+".info"), []byte(info), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(directory, version+".zip"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	prefix := "example.com/frankfork@" + version + "/"
	for name, content := range map[string]string{
		"go.mod":            module,
		"frank.go":          "package frank\n",
		"cmd/frank/main.go": "package main\nfunc main() {}\n",
	} {
		entry, err := writer.Create(prefix + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReadFileRejectsMalformedArtifact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-go-executable")
	if err := os.WriteFile(path, []byte("not Go build info"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(context.Background(), path); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error=%v", err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadFile(cancelled, path); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("cancelled error=%v", err)
	}
}

func buildRealFixture(t *testing.T, root, mode, output, pkg string) {
	t.Helper()
	args := []string{"build", "-o", output, pkg}
	if mode != "workspace" {
		args = []string{"build", "-mod=mod", "-o", output, pkg}
	}
	cmd := exec.CommandContext(testCommandContext(t), "go", args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=go1.26.5", "GOWORK=auto")
	if mode != "workspace" {
		cmd.Dir = filepath.Join(root, "app")
		cmd.Env = append(cmd.Env, "GOWORK=off")
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s %s: %v\n%s", mode, pkg, err, output)
	}
}

func runProjectToolVersion(t *testing.T, root, mode string) {
	t.Helper()
	cmd := exec.CommandContext(testCommandContext(t), "go", "tool", "frank", "version")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=go1.26.5", "GOWORK=auto")
	if mode != "workspace" {
		cmd.Dir = filepath.Join(root, "app")
		cmd.Env = append(cmd.Env, "GOWORK=off")
	}
	output, err := cmd.CombinedOutput()
	if err != nil || string(output) != "frank module=frankgo.dev/frank version=v0.0.0 source=local-replace\n" {
		t.Fatalf("go tool frank version (%s): %v output=%q", mode, err, output)
	}
}

func testCommandContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}
