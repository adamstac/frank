// Package devconfig owns the strict frank.toml development configuration boundary.
// It uses pelletier/go-toml/v2 for mature TOML syntax, duplicate, type, and
// unknown-field enforcement; Frank owns the bounded file and semantic checks.
package devconfig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"
)

const maxConfigBytes = 1 << 20

// ErrNotFound reports a project root without a frank.toml.
var ErrNotFound = errors.New("no frank.toml was found in the project root")

var (
	errPackageForm   = errors.New(`dev.server_package must be a directory inside the project, written like "./cmd/server"`)
	errDirectoryForm = errors.New(`dev.vite.directory must be a directory inside the project, written like "web"`)
)

// Config is a validated development configuration.
type Config struct {
	ServerPackage string
	ServerOrigin  string
	ServerPort    int
	Vite          *Vite
}

// Vite is a validated optional Vite configuration.
type Vite struct {
	Directory string
	Origin    string
	Port      int
}

type document struct {
	Dev devDocument `toml:"dev"`
}

type devDocument struct {
	ServerPackage string        `toml:"server_package"`
	ServerOrigin  string        `toml:"server_origin"`
	Vite          *viteDocument `toml:"vite"`
}

type viteDocument struct {
	Directory string `toml:"directory"`
	Origin    string `toml:"origin"`
}

// Load reads and validates exactly frank.toml beneath canonicalRoot. Its error
// text is one line of printable characters, safe to show in a terminal, and names
// every mistake in a file that can be decoded, up to a limit.
func Load(canonicalRoot string) (Config, error) {
	data, err := readConfig(filepath.Join(canonicalRoot, "frank.toml"))
	if err != nil {
		return Config{}, err
	}
	var raw document
	decoder := toml.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var found mistakes
	var unknown *toml.StrictMissingError
	if err := decoder.Decode(&raw); errors.As(err, &unknown) {
		found.addUnknown(unknown)
	} else if err != nil {
		return Config{}, tomlReason(data, err)
	}
	exact := map[string]any{}
	if err := toml.Unmarshal(data, &exact); err != nil {
		return Config{}, tomlReason(data, err)
	}
	dev := found.lookup([]setting{{value: exact}}, "dev")
	vite := found.lookup(dev, "dev.vite")
	serverPackage := text(found.lookup(dev, "dev.server_package"))
	serverOrigin := text(found.lookup(dev, "dev.server_origin"))
	viteDirectory := text(found.lookup(vite, "dev.vite.directory"))
	viteOrigin := text(found.lookup(vite, "dev.vite.origin"))
	required := func(name, value string) bool {
		if value == "" {
			found.add(name + " is missing or empty")
		}
		return value != ""
	}
	config := Config{ServerPackage: serverPackage}
	if required("dev.server_package", serverPackage) {
		found.check(validatePackage(canonicalRoot, serverPackage))
	}
	if required("dev.server_origin", serverOrigin) {
		config.ServerOrigin, config.ServerPort, err = validateOrigin("dev.server_origin", serverOrigin, "http://127.0.0.1:8080")
		found.check(err)
	}
	if len(vite) > 0 {
		config.Vite = &Vite{}
		if required("dev.vite.directory", viteDirectory) {
			config.Vite.Directory, err = validateDirectory(canonicalRoot, viteDirectory)
			found.check(err)
		}
		if required("dev.vite.origin", viteOrigin) {
			config.Vite.Origin, config.Vite.Port, err = validateOrigin("dev.vite.origin", viteOrigin, "http://127.0.0.1:5173")
			found.check(err)
		}

		if config.ServerPort != 0 && config.Vite.Port == config.ServerPort {
			found.add("dev.server_origin and dev.vite.origin must use different ports")
		}
	}
	if err := found.err(); err != nil {
		return Config{}, err
	}
	return config, nil
}

func readConfig(name string) (_ []byte, err error) {
	file, err := openConfig(name)
	if err != nil {
		if _, statErr := os.Lstat(name); errors.Is(statErr, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("cannot open it: %w", systemReason(err))
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			if err == nil {
				err = fmt.Errorf("cannot close it: %w", systemReason(closeErr))
			} else {
				err = fmt.Errorf("%w; cannot close it: %w", err, systemReason(closeErr))
			}
		}
	}()

	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		return nil, errors.New("it is not a regular file")
	}
	if opened.Size() > maxConfigBytes {
		return nil, fmt.Errorf("it is larger than %d bytes", maxConfigBytes)
	}
	named, err := os.Lstat(name)
	if err == nil && named.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("it is a symbolic link, not a regular file")
	}
	if err != nil || !named.Mode().IsRegular() || !os.SameFile(opened, named) {
		return nil, errors.New("it changed while it was being opened; start frank dev again")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read it: %w", systemReason(err))
	}
	if len(data) > maxConfigBytes {
		return nil, fmt.Errorf("it is larger than %d bytes", maxConfigBytes)
	}
	if !utf8.Valid(data) {
		return nil, errors.New("it is not valid UTF-8")
	}
	return data, nil
}

func validatePackage(root, value string) error {
	if !utf8.ValidString(value) || strings.IndexFunc(value, unicode.IsSpace) >= 0 || !strings.HasPrefix(value, "./") || value == "./" || strings.ContainsAny(value, "\\@") || strings.HasSuffix(value, ".go") {
		return errPackageForm
	}
	relative := strings.TrimPrefix(value, "./")
	if path.Clean(relative) != relative {
		return errPackageForm
	}
	for _, element := range strings.Split(relative, "/") {
		if element == "" || element == "." || element == ".." || strings.HasPrefix(element, "-") {
			return errPackageForm
		}
	}
	_, err := containedDirectory(root, filepath.Join(root, filepath.FromSlash(relative)))
	if err != nil {
		return fmt.Errorf("dev.server_package %s %w", printable(strconv.Quote(value)), err)
	}
	return nil
}

func validateDirectory(root, value string) (string, error) {
	if !utf8.ValidString(value) || value == "" || value == "." || path.IsAbs(value) || path.Clean(value) != value || strings.ContainsAny(value, "\\\x00?#") {
		return "", errDirectoryForm
	}
	for _, element := range strings.Split(value, "/") {
		if element == "" || element == "." || element == ".." || strings.HasPrefix(element, "-") {
			return "", errDirectoryForm
		}
	}
	resolved, err := containedDirectory(root, filepath.Join(root, filepath.FromSlash(value)))
	if err != nil {
		return "", fmt.Errorf("dev.vite.directory %s %w", printable(strconv.Quote(value)), err)
	}
	return resolved, nil
}

func containedDirectory(root, candidate string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("cannot be checked, because the project root has no absolute path: %w", systemReason(err))
	}
	candidate, err = filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("has no absolute path: %w", systemReason(err))
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("cannot be checked, because the project root cannot be resolved: %w", systemReason(err))
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("cannot be used: %w", systemReason(err))
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", errors.New("is not a directory")
	}
	relative, err := filepath.Rel(canonicalRoot, resolved)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("must be a directory below the project root")
	}
	return resolved, nil
}

func validateOrigin(name, value, example string) (string, int, error) {
	wrongForm := fmt.Errorf("%s must be http://127.0.0.1 with a port, such as %q", name, example)
	parsed, err := url.Parse(value)
	if err != nil || !strings.HasPrefix(value, "http://") || parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" || parsed.Opaque != "" || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || strings.Contains(value, "#") || parsed.ForceQuery {
		return "", 0, wrongForm
	}
	portText := parsed.Port()
	if portText == "" || parsed.Host != "127.0.0.1:"+portText {
		return "", 0, wrongForm
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portText {
		return "", 0, errors.New(name + " must have a port from 1 to 65535, without leading zeros")
	}
	return "http://127.0.0.1:" + portText, port, nil
}
