// Package buildidentity extracts and compares Frank module build identities.
package buildidentity

import (
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"runtime/debug"
)

const (
	modulePath  = "frankgo.dev/frank"
	commandPath = "frankgo.dev/frank/cmd/frank"
)

// ErrUnavailable reports build information that cannot establish one complete
// Frank module identity.
var ErrUnavailable = errors.New("frank module identity unavailable")

// ErrMismatch reports two complete Frank module identities that differ.
var ErrMismatch = errors.New("frank module identity mismatch")

// Source classifies the running command's build provenance without exposing a
// replacement token.
type Source string

const (
	SourceModule        Source = "module"
	SourceCheckout      Source = "checkout"
	SourceLocalReplace  Source = "local-replace"
	SourceModuleReplace Source = "module-replace"
)

// Identity is the complete embedded Frank module record. Replacement paths are
// deliberately not exposed through formatting or display helpers.
type Identity struct {
	Path               string
	Version            string
	Sum                string
	ReplacementPresent bool
	ReplacementPath    string
	ReplacementVersion string
	ReplacementSum     string
}

// Running reads and validates the running Frank command identity.
func Running() (Identity, Source, error) {
	info, ok := debug.ReadBuildInfo()
	return fromRunningBuildInfo(info, ok)
}

func fromRunningBuildInfo(info *debug.BuildInfo, ok bool) (Identity, Source, error) {
	if !ok || info == nil || info.Path != commandPath || info.Main.Path != modulePath {
		return Identity{}, "", ErrUnavailable
	}
	id, err := fromModule(&info.Main)
	if err != nil {
		return Identity{}, "", err
	}
	return id, classify(id, info.Settings), nil
}

// ReadFile reads exactly one Frank module identity from a Go executable.
func ReadFile(ctx context.Context, path string) (Identity, error) {
	if err := ctx.Err(); err != nil {
		return Identity{}, fmt.Errorf("read artifact build information: %w", errors.Join(ErrUnavailable, err))
	}
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return Identity{}, fmt.Errorf("read artifact build information: %w", errors.Join(ErrUnavailable, err))
	}
	if err := ctx.Err(); err != nil {
		return Identity{}, fmt.Errorf("read artifact build information: %w", errors.Join(ErrUnavailable, err))
	}
	identity, err := FromBuildInfo(info)
	if err != nil {
		return Identity{}, fmt.Errorf("validate artifact build information: %w", err)
	}
	return identity, nil
}

// FromBuildInfo selects the target's unique Frank module record.
func FromBuildInfo(info *debug.BuildInfo) (Identity, error) {
	if info == nil {
		return Identity{}, ErrUnavailable
	}
	if info.Main.Path == modulePath {
		return fromModule(&info.Main)
	}
	var selected *debug.Module
	for _, dependency := range info.Deps {
		if dependency != nil && dependency.Path == modulePath {
			if selected != nil {
				return Identity{}, ErrUnavailable
			}
			selected = dependency
		}
	}
	if selected == nil {
		return Identity{}, ErrUnavailable
	}
	return fromModule(selected)
}

func fromModule(module *debug.Module) (Identity, error) {
	if module == nil || module.Path != modulePath {
		return Identity{}, ErrUnavailable
	}
	if !validVersion(module.Version) {
		return Identity{}, ErrUnavailable
	}
	id := Identity{Path: module.Path, Version: module.Version, Sum: module.Sum}
	if module.Replace == nil {
		return id, nil
	}
	if module.Replace.Path == "" || !validVersion(module.Replace.Version) {
		return Identity{}, ErrUnavailable
	}
	id.ReplacementPresent = true
	id.ReplacementPath = module.Replace.Path
	id.ReplacementVersion = module.Replace.Version
	id.ReplacementSum = module.Replace.Sum
	return id, nil
}

// DisplayVersion normalizes only development markers for safe self-version
// output; compatibility continues to compare the original tokens.
func DisplayVersion(version string) (string, error) {
	if !validVersion(version) {
		return "", ErrUnavailable
	}
	if version == "" || version == "(devel)" {
		return "devel", nil
	}
	return version, nil
}

func validVersion(version string) bool {
	for i := range len(version) {
		if version[i] < 0x21 || version[i] > 0x7e || version[i] == '=' {
			return false
		}
	}
	return true
}

func classify(id Identity, settings []debug.BuildSetting) Source {
	if id.ReplacementPresent {
		if id.ReplacementVersion == "" || id.ReplacementVersion == "(devel)" {
			return SourceLocalReplace
		}
		return SourceModuleReplace
	}
	for _, setting := range settings {
		if setting.Key == "vcs.revision" && setting.Value != "" {
			return SourceCheckout
		}
	}
	return SourceModule
}

// Equal reports whether both identities name the same Frank module, version and
// replacement. It compares each checksum only when both identities have one.
func Equal(left, right Identity) bool {
	return left.Path == right.Path && left.Version == right.Version &&
		(left.Sum == "" || right.Sum == "" || left.Sum == right.Sum) &&
		left.ReplacementPresent == right.ReplacementPresent &&
		(!left.ReplacementPresent || (left.ReplacementPath == right.ReplacementPath &&
			left.ReplacementVersion == right.ReplacementVersion &&
			(left.ReplacementSum == "" || right.ReplacementSum == "" || left.ReplacementSum == right.ReplacementSum)))
}

// Verify applies the combined availability and equality rule. Both callers
// perform their reads before invoking Verify so unavailable always outranks a
// comparison derived from partial identity.
func Verify(left Identity, leftErr error, right Identity, rightErr error) error {
	if leftErr != nil || rightErr != nil {
		return ErrUnavailable
	}
	if !Equal(left, right) {
		return ErrMismatch
	}
	return nil
}
