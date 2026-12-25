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
//     unchanged, without adding or stripping a path prefix. In nginx before
//     1.29.7, set proxy_http_version 1.1. Its default is HTTP/1.0, where a
//     download cut off by a restart can look complete and stay in a browser's
//     cache.
//
// Mounting the application under a path prefix, such as example.com/app/, is
// not supported in production today. Production Entry URLs take no base path,
// so they would miss the mount. In development, [WithBase] sets the Vite base
// path.
//
// # Build
//
//   - Set build.manifest to true in the Vite config.
//   - Set the build input there to your entry, such as src/main.ts. It's
//     build.rollupOptions.input, and the default is index.html. [Assets.Entry]
//     takes the same path.
//   - Keep the hash in output file names, as Vite does by default. Browsers
//     cache files in the manifest for a year, so a changed file needs a new
//     name. Files that only a script names, such as Vite 7's web workers, are
//     fetched again on every use.
//   - Embed a folder that also holds a committed file, so that the application
//     compiles, and can be inspected with [NewDevelopment], before the first
//     build. For example, write go:embed all:embedded, commit a file in embedded,
//     and pass "embedded/dist" to [NewProduction]. In the Vite config, set
//     build.outDir to that folder and build.emptyOutDir to true. Vite then
//     empties it before each build, so the committed file can't be inside it.
//   - Keep the all: prefix. Without it Go skips names that start with _ or a
//     dot, such as .vite.
//   - Run npx vite build in the folder of the Vite config, before you build your Go program.
//
// Files in Vite's public folder aren't in the manifest, so they aren't served,
// except one in public/assets that a built script names. Give each of the others
// its own route.
//
// In the paths of entries and of files that entries share, use only the letters
// a to z and A to Z, digits and -, _, . or @. html/template and Vite can write a
// URL with other characters differently, and a browser can then load the file
// twice. An entry with parentheses can run twice. With other letters, a space or
// parentheses in the path of a shared file, its CSS can load after the page's own.
//
// [Assets.Handler] answers Range requests, which browsers use to play and seek
// media, only when the request doesn't accept compression. Browsers ask for audio
// and video that way. In any other client, send Accept-Encoding: identity.
//
// Middleware that adds text to responses must skip these paths. The handler can
// send the file's length, and the added text is then lost, or the response fails.
//
// Middleware that sets cookies must skip them too. The handler marks a file
// private when it sees a cookie on the response. It can't see one that is added
// later, or that is set outside [http.TimeoutHandler], and a shared cache could
// then give one visitor's cookie to another.
//
// # Development
//
// Set server.origin in the Vite config to Vite's own address, such as
// http://127.0.0.1:5173. Otherwise the browser asks the Go server for imported
// images and fonts, and for files that CSS names with url(), and gets a 404.
//
// If you start Vite yourself, set server.strictPort to true too, as frank dev
// does. Without it, Vite takes the next free port when its own is busy, and the
// page can load another project's code from the old one.
//
// Web workers don't start on the Go server's address in development. Browsers
// refuse a worker script from another origin, and Vite serves it from its own.
package vite

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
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
		return "nil *vite.Error returned as an error; return a plain nil instead"
	}
	return string(e.Code) + ": " + e.Message
}
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// Entry contains structured browser asset URLs for one Vite entrypoint. In
// production, Scripts is empty when the entrypoint is a stylesheet, and Styles
// has the CSS of imported chunks before the entrypoint's own, as Vite's own HTML
// does.
//
// Vite's manifest doesn't give the order of a CSS file that several entrypoints
// import directly, such as a package's. It can come after the entrypoint's own
// CSS and win a tie. To keep the order, load it with @import at the top of each
// entrypoint's own CSS file.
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

	allow map[string]bool

	sharedStyle string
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
		return nil, viteError(CodeInvalidOrigin, "development origin must be Vite's address without a path, such as \"http://127.0.0.1:5173\"; pass a base path with WithBase", nil)
	}
	configuration := developmentOptions{}
	for _, option := range options {
		if option == nil {
			return nil, viteError(CodeInvalidState, "development option must not be nil; pass vite.WithBase, or leave it out", nil)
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
		return nil, viteError(CodeInvalidState, fmt.Sprintf("outputDir %q is invalid; use the folder's path in the embed.FS, such as \"dist\", with no leading / or ./ and no trailing slash", outputDir), nil)
	}
	manifestPath := path.Join(outputDir, ".vite/manifest.json")

	if info, err := fs.Stat(files, outputDir); err != nil || !info.IsDir() {
		return nil, viteError(CodeInvalidManifest, fmt.Sprintf("nothing is embedded at %q; check that outputDir is the path of Vite's output folder in the embed.FS, and "+buildSteps, outputDir), wrapCause("stat output directory", err))
	}
	data, err := files.ReadFile(manifestPath)
	if err != nil {
		return nil, viteError(CodeInvalidManifest, fmt.Sprintf("%q isn't embedded; set `build.manifest: true` in the Vite config, use the all: prefix in go:embed because Go skips names starting with a dot, and "+buildSteps, manifestPath), fmt.Errorf("read manifest: %w", err))
	}
	manifest, err := decodeManifest(manifestPath, data)
	if err != nil {
		return nil, err
	}
	assets := &Assets{mode: modeProduction, files: files, outputDir: outputDir, manifest: manifest, allow: make(map[string]bool)}
	for _, key := range slices.Sorted(maps.Keys(manifest)) {
		chunk := manifest[key]
		if chunk.File == "" {
			return nil, viteError(CodeInvalidManifest, fmt.Sprintf("key %q in %q has no file; %s", key, manifestPath, rebuildAdvice), nil)
		}
		for _, reference := range append(append([]string(nil), chunk.Imports...), chunk.DynamicImports...) {
			if _, ok := manifest[reference]; !ok {
				return nil, viteError(CodeInvalidManifest, fmt.Sprintf("key %q in the Vite manifest refers to key %q, which isn't there; "+buildSteps, key, reference), nil)
			}
		}
		outputs := append([]string{chunk.File}, chunk.CSS...)
		outputs = append(outputs, chunk.Assets...)
		for _, output := range outputs {
			if !validOutput(output) {
				return nil, viteError(CodeInvalidManifest, fmt.Sprintf("the Vite manifest lists %q, but every output must be under assets/; in the Vite config keep build.assetsDir as \"assets\", and start any entryFileNames, chunkFileNames and assetFileNames with \"assets/\"; "+buildSteps, output), nil)
			}
			if err := validateEmbeddedOutput(files, outputDir, output); err != nil {
				return nil, err
			}
			assets.allow[output] = true
		}
	}
	if err := assets.allowNamedOutputs(); err != nil {
		return nil, err
	}
	assets.sharedStyle, err = assets.findSharedStyle()
	if err != nil {
		return nil, err
	}
	return assets, nil
}

func (a *Assets) findSharedStyle() (string, error) {
	const key = "style.css"
	shared := a.manifest[key]
	if shared.Src != key || shared.IsEntry || path.Ext(shared.File) != ".css" {
		return "", nil
	}
	for _, chunk := range a.manifest {
		if len(chunk.CSS) > 0 || slices.Contains(chunk.Assets, shared.File) {
			return "", nil
		}
	}
	names := map[string][]string{path.Base(shared.File): nil}
	for output := range a.allow {
		script, err := a.readScript(output)
		if err != nil {
			return "", err
		}
		if len(namedFiles(script, names)) > 0 {
			return "", nil
		}
	}
	return shared.File, nil
}

func (a *Assets) readScript(output string) ([]byte, error) {
	if extension := path.Ext(output); extension != ".js" && extension != ".mjs" {
		return nil, nil
	}
	script, err := a.files.ReadFile(path.Join(a.outputDir, output))
	if err != nil {
		return nil, viteError(CodeMissingOutput, fmt.Sprintf("%q can't be read; %s", output, embedAdvice), fmt.Errorf("read script %q: %w", output, err))
	}
	return script, nil
}

func (a *Assets) allowNamedOutputs() error {
	unlisted := make(map[string][]string)
	err := fs.WalkDir(a.files, path.Join(a.outputDir, "assets"), func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("walk %q: %w", name, err)
		}
		output := strings.TrimPrefix(name, a.outputDir+"/")
		if _, listed := a.allow[output]; listed || !entry.Type().IsRegular() || !validOutput(output) || strings.HasSuffix(output, ".map") {
			return nil
		}
		base := path.Base(output)
		unlisted[base] = append(unlisted[base], output)
		return nil
	})
	if err != nil {
		return viteError(CodeMissingOutput, fmt.Sprintf("the files under %q can't be listed; %s", path.Join(a.outputDir, "assets"), embedAdvice), fmt.Errorf("list embedded assets: %w", err))
	}
	if len(unlisted) == 0 {
		return nil
	}
	pending := slices.Collect(maps.Keys(a.allow))
	for len(pending) > 0 && len(unlisted) > 0 {
		output := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		script, err := a.readScript(output)
		if err != nil {
			return err
		}
		for _, name := range namedFiles(script, unlisted) {
			for _, found := range unlisted[name] {
				a.allow[found] = false
				pending = append(pending, found)
			}
			delete(unlisted, name)
		}
	}
	return nil
}

func namedFiles(script []byte, names map[string][]string) []string {
	var found []string
	start := -1
	for i, character := range script {
		switch character {
		case '/':
			start = i + 1
		case '"', '\'', '`', '?', '#':
			if start >= 0 {
				name := script[start:i]
				if bytes.IndexByte(name, '%') >= 0 {

					if decoded, err := url.PathUnescape(string(name)); err == nil {
						name = []byte(decoded)
					}
				}
				if _, ok := names[string(name)]; ok {
					found = append(found, string(name))
				}
			}
			start = -1
			if character != '?' && character != '#' {
				start = i + 1
			}
		}
	}
	return found
}

const buildSteps = "run `npx vite build` in the folder of the Vite config, then build your Go program again"

const rebuildAdvice = buildSteps + "; if it still fails, this Vite writes a manifest format that this Frank doesn't know"

const embedAdvice = "use the all: prefix in go:embed because Go skips names starting with _ or a dot, and " + buildSteps

func decodeManifest(manifestPath string, data []byte) (map[string]manifestChunk, error) {
	invalid := func(problem string, cause error) error {
		return viteError(CodeInvalidManifest, fmt.Sprintf("%q %s; %s", manifestPath, problem, rebuildAdvice), cause)
	}
	if !utf8.Valid(data) {
		return nil, invalid("isn't valid UTF-8", nil)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	var chunks map[string]json.RawMessage
	if err := decoder.Decode(&chunks); err != nil {
		return nil, invalid("can't be decoded as a Vite manifest", wrapCause("decode manifest", err))
	}
	if len(chunks) == 0 {
		return nil, invalid("is empty", nil)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, invalid("has extra data after the manifest", wrapCause("decode trailing manifest data", err))
	}
	manifest := make(map[string]manifestChunk, len(chunks))
	for _, key := range slices.Sorted(maps.Keys(chunks)) {
		var chunk manifestChunk
		if err := json.Unmarshal(chunks[key], &chunk); err != nil {
			return nil, invalid(fmt.Sprintf("can't be decoded at key %q", key), wrapCause("decode manifest chunk", err))
		}
		manifest[key] = chunk
	}
	return manifest, nil
}

func (a *Assets) unusable() error {
	if a == nil || a.mode != modeDevelopment && a.mode != modeProduction {
		return viteError(CodeInvalidState, "assets are nil or a zero value; create them with vite.NewProduction or vite.NewDevelopment and check its error", nil)
	}
	return nil
}

// Entry resolves one exact Vite logical source key. Production URLs are
// root-relative paths under /assets/; development URLs are absolute URLs on the
// Vite origin.
func (a *Assets) Entry(source string) (Entry, error) {
	if err := a.unusable(); err != nil {
		return Entry{}, err
	}
	if !validPath(source) {
		return Entry{}, viteError(CodeInvalidSource, fmt.Sprintf("source key %q is invalid; use the entry's path from the Vite root, such as \"src/main.ts\", with no leading / or ./", source), nil)
	}
	if a.mode == modeDevelopment {
		prefix := a.origin + a.base + "/"
		return Entry{Scripts: []string{prefix + "@vite/client", prefix + escapePath(source)}, Styles: []string{}}, nil
	}
	chunk, ok := a.manifest[source]
	if !ok || !chunk.IsEntry {
		return Entry{}, viteError(CodeUnknownEntry, unknownEntryMessage(source, a.manifest), nil)
	}
	scripts, styles := []string{}, []string{}
	seenChunks := make(map[string]bool)
	seenStyles := make(map[string]bool)
	addStyle := func(style string) {
		if !seenStyles[style] {
			seenStyles[style] = true
			styles = append(styles, "/"+escapePath(style))
		}
	}
	var visit func(string)
	visit = func(key string) {
		if seenChunks[key] {
			return
		}
		seenChunks[key] = true
		current := a.manifest[key]

		for _, imported := range current.Imports {
			visit(imported)
		}
		for _, style := range current.CSS {
			addStyle(style)
		}
	}
	visit(source)
	if path.Ext(chunk.File) == ".css" {
		addStyle(chunk.File)
	} else {
		scripts = append(scripts, "/"+escapePath(chunk.File))
	}
	if a.sharedStyle != "" {
		addStyle(a.sharedStyle)
	}
	return Entry{Scripts: scripts, Styles: styles}, nil
}

// Handler serves the validated production allowlist or development 404s.
//
// It sets Cache-Control for each file and replaces what middleware set, even
// no-store. Browsers and shared caches can keep a file that is in the manifest
// for a year. They must check any other file each time they use it. When
// the handler sees a cookie on the response, it lets only the visitor's own browser
// keep the file. The package docs say which cookies it can't see.
func (a *Assets) Handler() frank.Handler {
	return func(ctx *frank.Ctx) error {
		if err := a.unusable(); err != nil {
			return err
		}
		if ctx == nil || ctx.Response == nil || ctx.Request == nil {
			return viteError(CodeInvalidState, "the context must have a response and a request; register this handler with app.Get(vite.AssetPattern, assets.Handler())", nil)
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
		listed, ok := a.allow[output]
		if !ok {
			writeNotFound(ctx.Response)
			return nil
		}
		file, err := a.files.Open(path.Join(a.outputDir, output))
		if err != nil {
			return viteError(CodeMissingOutput, "an embedded file can't be opened; "+embedAdvice, fmt.Errorf("open embedded output: %w", err))
		}

		defer func() { _ = file.Close() }()
		content, ok := file.(io.ReadSeeker)
		if !ok {
			return viteError(CodeMissingOutput, "an embedded file can't be read from an offset; "+embedAdvice, nil)
		}
		info, err := file.Stat()
		if err != nil {
			return viteError(CodeMissingOutput, "an embedded file can't be opened; "+embedAdvice, fmt.Errorf("stat embedded output: %w", err))
		}
		contentType := mime.TypeByExtension(path.Ext(output))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		header := ctx.Response.Header()
		header.Set("Content-Type", contentType)

		cache := "no-cache"
		if listed {
			cache = "public, max-age=31536000, immutable"
		}
		if len(header["Set-Cookie"]) > 0 {

			cache = "private, " + strings.TrimPrefix(cache, "public, ")
		}
		header.Set("Cache-Control", cache)
		header.Set("X-Content-Type-Options", "nosniff")
		body := &bodyWriter{ResponseWriter: ctx.Response}
		if header.Get("Content-Encoding") != "" || acceptsCompression(ctx.Request) {
			body.serveWhole(ctx.Request, info.Size(), content)
		} else {
			serveRanges(body, ctx.Request, output, info.Size(), content)
		}
		if body.err != nil {
			return viteError(CodeWriteFailed, "asset response write failed; usually the visitor left, and there's nothing to do; otherwise, unwrap this error for the reason", fmt.Errorf("write asset response: %w", body.err))
		}
		return nil
	}
}

func acceptsCompression(request *http.Request) bool {
	for _, value := range request.Header.Values("Accept-Encoding") {
		for coding := range strings.SplitSeq(value, ",") {
			name, parameters, _ := strings.Cut(coding, ";")
			name = strings.TrimSpace(name)
			if name == "" || strings.EqualFold(name, "identity") {
				continue
			}
			weight, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(parameters)), "q=")
			if !ok || weight == "" || !strings.HasPrefix("0.000", weight) {
				return true
			}
		}
	}
	return false
}

func serveRanges(w http.ResponseWriter, request *http.Request, name string, size int64, content io.ReadSeeker) {
	if size == 0 && request.Header.Get("Range") != "" {

		request = request.Clone(request.Context())
		request.Header.Del("Range")
	}
	http.ServeContent(w, request, name, time.Time{}, content)
}

type bodyWriter struct {
	http.ResponseWriter
	err error
}

// WriteHeader keeps shared caches from storing a 416, which can hold a cookie.
// http.ServeContent removes Cache-Control from it.
func (w *bodyWriter) WriteHeader(status int) {
	if status == http.StatusRequestedRangeNotSatisfiable {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *bodyWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil && w.err == nil {
		w.err = err
	}
	return n, err
}

type plainBody bodyWriter

func (w *plainBody) Write(data []byte) (int, error) { return (*bodyWriter)(w).Write(data) }

const copyBufferSize = 32 << 10

var copyBuffers = sync.Pool{New: func() any { return new([copyBufferSize]byte) }}

// ReadFrom is what io.Copy and http.ServeContent use to send the body. It
// writes the pieces that io.Copy would, but reuses the buffer. A short body with
// a known length still gets its own small one, so that a slow client doesn't
// hold 32 KB for it.
func (w *bodyWriter) ReadFrom(content io.Reader) (int64, error) {
	if limited, ok := content.(*io.LimitedReader); ok && limited.N < copyBufferSize {
		return io.Copy((*plainBody)(w), content)
	}
	buffer := copyBuffers.Get().(*[copyBufferSize]byte)
	n, err := io.CopyBuffer((*plainBody)(w), content, buffer[:])
	if err != nil {

		return n, err
	}
	copyBuffers.Put(buffer)
	return n, nil
}

func (w *bodyWriter) serveWhole(request *http.Request, size int64, content io.Reader) {
	header := w.Header()
	if !request.ProtoAtLeast(1, 1) && header.Get("Content-Encoding") == "" && wrapsOnlyServer(w.ResponseWriter) {
		header.Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.WriteHeader(http.StatusOK)
	if request.Method == http.MethodHead {
		return
	}
	if size == 0 {

		_, _ = w.Write(nil)
		return
	}
	if _, err := io.Copy(w, content); err != nil && w.err == nil {
		w.err = err
	}
}

func wrapsOnlyServer(w http.ResponseWriter) bool {
	own, ok := w.(interface{ Unwrap() http.ResponseWriter })
	if !ok || packageOf(w) != packageOf(&frank.App{}) {
		return false
	}
	server := own.Unwrap()

	_, copies := server.(io.ReaderFrom)
	return copies && packageOf(server) == packageOf(&http.Server{})
}

func packageOf(value any) string {
	if t := reflect.TypeOf(value); t.Kind() == reflect.Pointer {
		return t.Elem().PkgPath()
	}
	return ""
}

const maxNamedEntries = 3

func unknownEntryMessage(source string, manifest map[string]manifestChunk) string {
	var entries []string
	for _, key := range slices.Sorted(maps.Keys(manifest)) {
		if manifest[key].IsEntry {
			entries = append(entries, strconv.Quote(key))
		}
	}
	known := "which has no entries"
	if len(entries) > 0 {
		known = "whose entries include " + strings.Join(entries[:min(len(entries), maxNamedEntries)], ", ")
	}
	return fmt.Sprintf("%q isn't an entry in the Vite manifest, %s; to add it, put it in the build input in the Vite config, and "+buildSteps, source, known)
}

func validateEmbeddedOutput(files embed.FS, outputDir, output string) error {
	name := path.Join(outputDir, output)
	info, err := fs.Stat(files, name)
	if err != nil || !info.Mode().IsRegular() {
		return viteError(CodeMissingOutput, fmt.Sprintf("the Vite manifest lists %q, which isn't embedded; if `vite build --watch` is running, stop it first; %s", name, embedAdvice), wrapCause("stat embedded output", err))
	}
	if _, err := files.ReadFile(name); err != nil {
		return viteError(CodeMissingOutput, fmt.Sprintf("the Vite manifest lists %q, which can't be read; %s", name, embedAdvice), fmt.Errorf("read embedded output: %w", err))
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
	invalid := viteError(CodeInvalidState, "development base must be Vite's base as a clean path that begins and ends with a slash, such as \"/app/\"", nil)
	if !utf8.ValidString(base) || !strings.HasPrefix(base, "/") || !strings.HasSuffix(base, "/") || strings.ContainsAny(base, "\\\x00?#") {
		return "", invalid
	}
	if base == "/" {
		return "", nil
	}
	trimmed := strings.TrimSuffix(strings.TrimPrefix(base, "/"), "/")
	if trimmed == "" || path.Clean(trimmed) != trimmed {
		return "", invalid
	}
	for _, segment := range strings.Split(trimmed, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return "", invalid
		}
	}
	return "/" + escapePath(trimmed), nil
}

func escapePath(value string) string {
	segments := strings.Split(value, "/")
	for i := range segments {

		segments[i] = strings.ReplaceAll(url.PathEscape(segments[i]), "%21", "!")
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

func wrapCause(operation string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", operation, err)
}
