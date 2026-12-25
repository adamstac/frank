// Package vite resolves explicit Vite development URLs and serves validated,
// application-embedded production outputs.
//
// # Production asset paths
//
// In production, [Assets.Entry] returns root-relative URLs under /assets/, such
// as /assets/main-1a2b3c4d.js, and [Assets.Handler] serves them only when it is
// registered at [AssetPattern]. Production assets must therefore be served at
// the root /assets/ path of the origin the browser loads the page from:
//
//	app.Get(vite.AssetPattern, assets.Handler())
//
// [NewProduction] rejects outputs outside assets/. Build with Vite's default
// assets directory, "assets", and its default base, "/", so that URLs Vite
// writes into built files also point at /assets/.
//
// Recommended setups:
//   - Give the application its own origin or port, such as app.example.com or
//     example.com:8443, so its /assets/ is the origin's /assets/.
//   - Put a reverse proxy in front that forwards /assets/ to the application
//     unchanged, without adding or stripping a path prefix.
//
// Mounting the application under a path prefix, such as example.com/app/, is
// not supported in production today. Production Entry URLs take no base path,
// so they would miss the mount. In development, [WithBase] sets the Vite base
// path.
package vite

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"unicode/utf8"

	"frankgo.dev/frank"
)

// AssetPattern is the route pattern to register [Assets.Handler] at. Production
// assets must be served at this root path; see the package documentation.
const AssetPattern = "/assets/{path...}"

// Code identifies a stable Vite failure class.
type Code string

const (
	// CodeInvalidState reports an unusable value or output directory.
	CodeInvalidState Code = "invalid_state"
	// CodeInvalidOrigin reports an unsafe development origin.
	CodeInvalidOrigin Code = "invalid_origin"
	// CodeInvalidSource reports an unsafe caller source key.
	CodeInvalidSource Code = "invalid_source"
	// CodeInvalidManifest reports an invalid manifest or reference graph.
	CodeInvalidManifest Code = "invalid_manifest"
	// CodeMissingOutput reports a missing or unreadable manifest-listed file.
	CodeMissingOutput Code = "missing_output"
	// CodeUnknownEntry reports an absent or non-entry source key.
	CodeUnknownEntry Code = "unknown_entry"
	// CodeWriteFailed reports an authorized response body write failure.
	CodeWriteFailed Code = "write_failed"
)

// Error is a typed Vite failure with a private cause.
type Error struct {
	Code    Code
	Message string
	cause   error
}

func (e *Error) Error() string {
	if e == nil {
		return "nil *vite.Error returned as an error"
	}
	return string(e.Code) + ": " + e.Message
}
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// Entry contains structured browser asset URLs for one Vite entrypoint.
type Entry struct {
	Scripts []string
	Styles  []string
}

type assetMode uint8

const (
	modeDevelopment assetMode = iota + 1
	modeProduction
)

type manifestChunk struct {
	File           string   `json:"file"`
	Src            string   `json:"src"`
	Name           string   `json:"name"`
	IsEntry        bool     `json:"isEntry"`
	IsDynamicEntry bool     `json:"isDynamicEntry"`
	Imports        []string `json:"imports"`
	DynamicImports []string `json:"dynamicImports"`
	CSS            []string `json:"css"`
	Assets         []string `json:"assets"`
}

// Assets is an immutable development or production asset resolver.
type Assets struct {
	mode      assetMode
	origin    string
	base      string
	files     embed.FS
	outputDir string
	manifest  map[string]manifestChunk
	allow     map[string]struct{}
}

// DevelopmentOption configures trusted development URL construction.
type DevelopmentOption func(*developmentOptions) error

type developmentOptions struct{ base string }

// WithBase uses an explicit trusted Vite base URL path.
func WithBase(base string) DevelopmentOption {
	return func(options *developmentOptions) error {
		normalized, err := normalizeBase(base)
		if err != nil {
			return err
		}
		options.base = normalized
		return nil
	}
}

// NewDevelopment constructs browser URLs for an explicit trusted Vite origin.
func NewDevelopment(origin string, options ...DevelopmentOption) (*Assets, error) {
	parsed, err := url.Parse(origin)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Hostname() == "" || parsed.Opaque != "" || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery {
		return nil, viteError(CodeInvalidOrigin, "development origin must be trusted http or https", nil)
	}
	configuration := developmentOptions{}
	for _, option := range options {
		if option == nil {
			return nil, viteError(CodeInvalidState, "development option must not be nil", nil)
		}
		if err := option(&configuration); err != nil {
			return nil, err
		}
	}
	normalized := parsed.Scheme + "://" + parsed.Host
	return &Assets{mode: modeDevelopment, origin: normalized, base: configuration.base}, nil
}

// NewProduction validates a completed Vite build in an application-owned embed.FS.
func NewProduction(files embed.FS, outputDir string) (*Assets, error) {
	if !validPath(outputDir) {
		return nil, viteError(CodeInvalidState, "output directory is invalid", nil)
	}
	manifestPath := path.Join(outputDir, ".vite/manifest.json")

	data, err := files.ReadFile(manifestPath)
	if err != nil {
		return nil, viteError(CodeInvalidManifest, "Vite manifest is unavailable", fmt.Errorf("read manifest: %w", err))
	}
	manifest, err := decodeManifest(data)
	if err != nil {
		return nil, err
	}
	assets := &Assets{mode: modeProduction, files: files, outputDir: outputDir, manifest: manifest, allow: make(map[string]struct{})}
	for key, chunk := range manifest {
		if chunk.File == "" {
			return nil, viteError(CodeInvalidManifest, "manifest chunk has no output file", nil)
		}
		for _, reference := range append(append([]string(nil), chunk.Imports...), chunk.DynamicImports...) {
			if _, ok := manifest[reference]; !ok {
				return nil, viteError(CodeInvalidManifest, "manifest references an unknown chunk", nil)
			}
		}
		outputs := append([]string{chunk.File}, chunk.CSS...)
		outputs = append(outputs, chunk.Assets...)
		for _, output := range outputs {
			if !validOutput(output) {
				return nil, viteError(CodeInvalidManifest, "manifest output path is invalid", nil)
			}
			if err := validateEmbeddedOutput(files, outputDir, output); err != nil {
				return nil, err
			}
			assets.allow[output] = struct{}{}
		}
		manifest[key] = chunk
	}
	return assets, nil
}

func decodeManifest(data []byte) (map[string]manifestChunk, error) {
	if !utf8.Valid(data) {
		return nil, viteError(CodeInvalidManifest, "Vite manifest is not valid UTF-8", nil)
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	manifest := map[string]manifestChunk{}
	if err := decoder.Decode(&manifest); err != nil || len(manifest) == 0 {
		return nil, viteError(CodeInvalidManifest, "Vite manifest is malformed or empty", wrapDecode(err))
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, viteError(CodeInvalidManifest, "Vite manifest has trailing data", fmt.Errorf("decode trailing manifest data: %w", err))
	}
	return manifest, nil
}

// Entry resolves one exact Vite logical source key. Production URLs are
// root-relative paths under /assets/; development URLs are absolute URLs on the
// Vite origin.
func (a *Assets) Entry(source string) (Entry, error) {
	if a == nil || (a.mode != modeDevelopment && a.mode != modeProduction) {
		return Entry{}, viteError(CodeInvalidState, "assets are not initialized", nil)
	}
	if !validPath(source) {
		return Entry{}, viteError(CodeInvalidSource, "source key is invalid", nil)
	}
	if a.mode == modeDevelopment {
		prefix := a.origin + a.base + "/"
		return Entry{Scripts: []string{prefix + "@vite/client", prefix + escapePath(source)}, Styles: []string{}}, nil
	}
	chunk, ok := a.manifest[source]
	if !ok || !chunk.IsEntry {
		return Entry{}, viteError(CodeUnknownEntry, "source is not a manifest entry", nil)
	}
	styles := make([]string, 0)
	seenChunks := make(map[string]bool)
	seenStyles := make(map[string]bool)
	var visit func(string)
	visit = func(key string) {
		if seenChunks[key] {
			return
		}
		seenChunks[key] = true
		current := a.manifest[key]
		for _, style := range current.CSS {
			if !seenStyles[style] {
				seenStyles[style] = true
				styles = append(styles, "/"+escapePath(style))
			}
		}
		for _, imported := range current.Imports {
			visit(imported)
		}
	}
	visit(source)
	return Entry{Scripts: []string{"/" + escapePath(chunk.File)}, Styles: styles}, nil
}

// Handler serves the validated production allowlist or development 404s.
func (a *Assets) Handler() frank.Handler {
	return func(ctx *frank.Ctx) error {
		if a == nil || (a.mode != modeDevelopment && a.mode != modeProduction) || ctx == nil || ctx.Response == nil || ctx.Request == nil {
			return viteError(CodeInvalidState, "assets and HTTP context are required", nil)
		}
		if a.mode == modeDevelopment {
			writeNotFound(ctx.Response)
			return nil
		}
		output := "assets/" + ctx.Param("path")
		if !validOutput(output) {
			writeNotFound(ctx.Response)
			return nil
		}
		if _, ok := a.allow[output]; !ok {
			writeNotFound(ctx.Response)
			return nil
		}
		data, err := a.files.ReadFile(path.Join(a.outputDir, output))
		if err != nil {
			return viteError(CodeMissingOutput, "embedded output became unavailable", fmt.Errorf("read embedded output: %w", err))
		}
		contentType := mime.TypeByExtension(path.Ext(output))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		header := ctx.Response.Header()
		header.Set("Content-Type", contentType)
		header.Set("Cache-Control", "public, max-age=31536000, immutable")
		header.Set("X-Content-Type-Options", "nosniff")
		ctx.Response.WriteHeader(http.StatusOK)
		if ctx.Request.Method == http.MethodHead {
			return nil
		}
		n, writeErr := ctx.Response.Write(data)
		if writeErr == nil && n != len(data) {
			writeErr = io.ErrShortWrite
		}
		if writeErr != nil {
			return viteError(CodeWriteFailed, "asset response write failed", fmt.Errorf("write asset response: %w", writeErr))
		}
		return nil
	}
}

func validateEmbeddedOutput(files embed.FS, outputDir, output string) error {
	name := path.Join(outputDir, output)
	info, err := fs.Stat(files, name)
	if err != nil || !info.Mode().IsRegular() {
		return viteError(CodeMissingOutput, "manifest-listed output is unavailable", fmt.Errorf("stat embedded output: %w", err))
	}
	if _, err := files.ReadFile(name); err != nil {
		return viteError(CodeMissingOutput, "manifest-listed output is unreadable", fmt.Errorf("read embedded output: %w", err))
	}
	return nil
}

func validPath(value string) bool {
	return value != "" && value != "." && utf8.ValidString(value) && fs.ValidPath(value) && path.Clean(value) == value && !strings.ContainsAny(value, "\\\x00?#")
}

func validOutput(value string) bool {
	return validPath(value) && strings.HasPrefix(value, "assets/")
}

func normalizeBase(base string) (string, error) {
	if !utf8.ValidString(base) || !strings.HasPrefix(base, "/") || !strings.HasSuffix(base, "/") || strings.ContainsAny(base, "\\\x00?#") {
		return "", viteError(CodeInvalidState, "development base must be a clean absolute URL path ending in slash", nil)
	}
	if base == "/" {
		return "", nil
	}
	trimmed := strings.TrimSuffix(strings.TrimPrefix(base, "/"), "/")
	if trimmed == "" || path.Clean(trimmed) != trimmed {
		return "", viteError(CodeInvalidState, "development base contains an invalid segment", nil)
	}
	for _, segment := range strings.Split(trimmed, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return "", viteError(CodeInvalidState, "development base contains an invalid segment", nil)
		}
	}
	return "/" + escapePath(trimmed), nil
}

func escapePath(value string) string {
	segments := strings.Split(value, "/")
	for i := range segments {
		segments[i] = url.PathEscape(segments[i])
	}
	return strings.Join(segments, "/")
}

func writeNotFound(w http.ResponseWriter) {
	header := w.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusNotFound)
}

func viteError(code Code, message string, cause error) error {
	return &Error{Code: code, Message: message, cause: cause}
}

func wrapDecode(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("decode manifest: %w", err)
}
