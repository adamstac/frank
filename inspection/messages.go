package inspection

import (
	"fmt"
	"path/filepath"
	"strings"

	"frankgo.dev/frank"
	"frankgo.dev/frank/internal/plaintext"
)

func sourceMessage(route frank.Route, problem string) string {
	location := ""
	if route.Source.File != "" {
		location = fmt.Sprintf(" at %s:%d", plaintext.File(filepath.Base(route.Source.File)), route.Source.Line)
	}
	return fmt.Sprintf("route %q%s %s", route.Method+" "+route.Pattern, location, problem)
}

func routeFault(r Route) string {
	clean := filepath.ToSlash(filepath.Clean(r.Source.File))
	switch {
	case !validMethod(r.Method):
		return "its method is not an HTTP token" + envelopeAdvice
	case !validPattern(r.Pattern):
		return "its pattern is not a valid path pattern" + envelopeAdvice
	case r.Source.File == "" || filepath.IsAbs(r.Source.File) || strings.Contains(r.Source.File, "\\") || clean != r.Source.File || clean == ".." || strings.HasPrefix(clean, "../"):
		return "its source file must be a clean path relative to the project root, with forward slashes" + envelopeAdvice
	case r.Source.Line <= 0:
		return "its source line must be positive" + envelopeAdvice
	case r.Order < 0:
		return "its order must not be negative" + envelopeAdvice
	default:
		return ""
	}
}
