package buildidentity

import (
	"errors"
	"runtime/debug"
	"testing"
)

func replacedIdentity() Identity {
	return Identity{
		Path: modulePath, Version: "v1.2.3", Sum: "h1:original",
		ReplacementPresent: true, ReplacementPath: "example.com/fork", ReplacementVersion: "v1.2.4", ReplacementSum: "h1:replacement",
	}
}

func requireVerified(t *testing.T, left, right Identity, want error) {
	t.Helper()
	for _, pair := range [][2]Identity{{left, right}, {right, left}} {
		if err := Verify(pair[0], nil, pair[1], nil); !errors.Is(err, want) {
			t.Fatalf("Verify(%+v, %+v) = %v, want %v", pair[0], pair[1], err, want)
		}
	}
}

func TestEachDifferenceAloneIsAMismatch(t *testing.T) {
	requireVerified(t, replacedIdentity(), replacedIdentity(), nil)
	for name, change := range map[string]func(*Identity){
		"path":                func(id *Identity) { id.Path = "example.com/frank" },
		"version":             func(id *Identity) { id.Version = "v1.2.2" },
		"sum":                 func(id *Identity) { id.Sum = "h1:other" },
		"replacement":         func(id *Identity) { id.ReplacementPresent = false },
		"replacement path":    func(id *Identity) { id.ReplacementPath = "example.com/other" },
		"replacement version": func(id *Identity) { id.ReplacementVersion = "v1.2.5" },
		"replacement sum":     func(id *Identity) { id.ReplacementSum = "h1:other" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := replacedIdentity()
			change(&changed)
			requireVerified(t, replacedIdentity(), changed, ErrMismatch)
		})
	}
}

func TestRunningSource(t *testing.T) {
	revision := debug.BuildSetting{Key: "vcs.revision", Value: "abc"}
	for _, test := range []struct {
		name     string
		version  string
		replace  *debug.Module
		settings []debug.BuildSetting
		want     Source
	}{
		{"released", "v1.2.3", nil, nil, "module"},
		{"first and last allowed characters", "!~", nil, nil, "module"},
		{"no revision", "(devel)", nil, []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision"}}, "module"},
		{"checkout", "(devel)", nil, []debug.BuildSetting{{Key: "vcs", Value: "git"}, revision}, "checkout"},
		{"stamped checkout", "v1.2.3", nil, []debug.BuildSetting{revision}, "checkout"},
		{"folder", "v1.2.3", &debug.Module{Path: "../frank"}, nil, "local-replace"},
		{"development folder", "v1.2.3", &debug.Module{Path: "../frank", Version: "(devel)"}, []debug.BuildSetting{revision}, "local-replace"},
		{"fork", "v1.2.3", &debug.Module{Path: "example.com/fork", Version: "v2.0.0"}, []debug.BuildSetting{revision}, "module-replace"},
	} {
		t.Run(test.name, func(t *testing.T) {
			info := &debug.BuildInfo{Path: commandPath, Main: debug.Module{Path: modulePath, Version: test.version, Replace: test.replace}, Settings: test.settings}
			id, source, err := fromRunningBuildInfo(info, true)
			if err != nil || source != test.want || id.Version != test.version {
				t.Fatalf("identity=%+v source=%q error=%v, want %q", id, source, err, test.want)
			}
		})
	}
}
