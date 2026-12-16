package main

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const compilerHintLimit = 512

var compilerDiagnostic = regexp.MustCompile(
	`^([A-Za-z0-9_][A-Za-z0-9_./-]*\.go):([1-9][0-9]{0,8}):([1-9][0-9]{0,8}): ` +
		`(undefined|syntax error|declared and not used): [[:print:]]+$`)

func compilerHint(ctx context.Context, root string, stderr []byte) string {

	line, rest, _ := bytes.Cut(stderr, []byte("\n"))
	if bytes.HasPrefix(line, []byte("# ")) {
		line, _, _ = bytes.Cut(rest, []byte("\n"))
	}
	if ctx.Err() != nil || len(line) > compilerHintLimit {
		return ""
	}
	m := compilerDiagnostic.FindStringSubmatch(strings.TrimPrefix(string(line), "./"))
	if m == nil || !fs.ValidPath(m[1]) {
		return ""
	}
	for part := range strings.SplitSeq(m[1], "/") {
		if strings.EqualFold(part, "vendor") || strings.HasPrefix(part, ".") {
			return ""
		}
	}
	var category string
	switch m[4] {
	case "undefined":
		category = "undefined identifier"
	case "syntax error":
		category = "syntax error"
	case "declared and not used":
		category = "unused declaration"
	default:
		return ""
	}
	hint := fmt.Sprintf("  --> %s:%s:%s: %s\n", m[1], m[2], m[3], category)
	if len(hint) > compilerHintLimit {
		return ""
	}

	path := filepath.Join(root, filepath.FromSlash(m[1]))
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path || ctx.Err() != nil {
		return ""
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || ctx.Err() != nil {
		return ""
	}
	return hint
}
