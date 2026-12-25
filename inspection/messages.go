package inspection

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"frankgo.dev/frank"
)

func sourceMessage(route frank.Route, problem string) string {
	location := ""
	if route.Source.File != "" {
		file := filepath.Base(route.Source.File)
		if !utf8.ValidString(file) || strings.ContainsFunc(file, func(r rune) bool { return !unicode.IsPrint(r) }) {
			file = strconv.Quote(file)
		}
		location = fmt.Sprintf(" at %s:%d", file, route.Source.Line)
	}
	return fmt.Sprintf("route %q%s %s", route.Method+" "+route.Pattern, location, problem)
}

func routeFault(r Route) string {
	clean := filepath.ToSlash(filepath.Clean(r.Source.File))
	switch {
	case !validMethod(r.Method):
		return "its method is not an HTTP token"
	case !validPattern(r.Pattern):
		return "its pattern is not a valid path pattern"
	case r.Source.File == "" || filepath.IsAbs(r.Source.File) || strings.Contains(r.Source.File, "\\") || clean != r.Source.File || clean == ".." || strings.HasPrefix(clean, "../"):
		return "its source file must be a clean path relative to the project root, with forward slashes"
	case r.Source.Line <= 0:
		return "its source line must be positive"
	case r.Order < 0:
		return "its order must not be negative"
	default:
		return ""
	}
}
