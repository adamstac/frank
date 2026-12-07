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

// Config is a validated alpha.3 development configuration.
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

// Load reads and validates exactly frank.toml beneath canonicalRoot.
func Load(canonicalRoot string) (Config, error) {
	data, err := readConfig(filepath.Join(canonicalRoot, "frank.toml"))
	if err != nil {
		return Config{}, err
	}
	var raw document
	decoder := toml.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&raw); err != nil {
		return Config{}, fmt.Errorf("decode frank.toml: %w", err)
	}
	if raw.Dev.ServerPackage == "" || raw.Dev.ServerOrigin == "" {
		return Config{}, fmt.Errorf("frank.toml requires dev.server_package and dev.server_origin")
	}
	if err := validatePackage(canonicalRoot, raw.Dev.ServerPackage); err != nil {
		return Config{}, err
	}
	serverOrigin, serverPort, err := validateOrigin(raw.Dev.ServerOrigin)
	if err != nil {
		return Config{}, fmt.Errorf("validate dev.server_origin: %w", err)
	}
	config := Config{ServerPackage: raw.Dev.ServerPackage, ServerOrigin: serverOrigin, ServerPort: serverPort}
	if raw.Dev.Vite == nil {
		return config, nil
	}
	if raw.Dev.Vite.Directory == "" || raw.Dev.Vite.Origin == "" {
		return Config{}, fmt.Errorf("frank.toml dev.vite requires directory and origin")
	}
	directory, err := validateDirectory(canonicalRoot, raw.Dev.Vite.Directory)
	if err != nil {
		return Config{}, err
	}
	viteOrigin, vitePort, err := validateOrigin(raw.Dev.Vite.Origin)
	if err != nil {
		return Config{}, fmt.Errorf("validate dev.vite.origin: %w", err)
	}
	if vitePort == serverPort {
		return Config{}, fmt.Errorf("server and Vite ports must be distinct")
	}
	config.Vite = &Vite{Directory: directory, Origin: viteOrigin, Port: vitePort}
	return config, nil
}

func readConfig(name string) (_ []byte, err error) {
	file, err := openConfig(name)
	if err != nil {
		return nil, fmt.Errorf("open frank.toml: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close frank.toml: %w", closeErr))
		}
	}()

	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		return nil, fmt.Errorf("opened frank.toml is not a regular file")
	}
	if opened.Size() > maxConfigBytes {
		return nil, fmt.Errorf("frank.toml exceeds %d bytes", maxConfigBytes)
	}
	named, err := os.Lstat(name)
	if err != nil || !named.Mode().IsRegular() || !os.SameFile(opened, named) {
		return nil, fmt.Errorf("frank.toml changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read frank.toml: %w", err)
	}
	if len(data) > maxConfigBytes {
		return nil, fmt.Errorf("frank.toml exceeds %d bytes", maxConfigBytes)
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("frank.toml is not valid UTF-8")
	}
	return data, nil
}

func validatePackage(root, value string) error {
	if !utf8.ValidString(value) || strings.IndexFunc(value, unicode.IsSpace) >= 0 || !strings.HasPrefix(value, "./") || value == "./" || strings.ContainsAny(value, "\\@") || strings.HasSuffix(value, ".go") {
		return fmt.Errorf("dev.server_package must be one clean project-relative ./... package")
	}
	relative := strings.TrimPrefix(value, "./")
	if path.Clean(relative) != relative {
		return fmt.Errorf("dev.server_package must be one clean project-relative ./... package")
	}
	for _, element := range strings.Split(relative, "/") {
		if element == "" || element == "." || element == ".." || strings.HasPrefix(element, "-") {
			return fmt.Errorf("dev.server_package has an invalid path element")
		}
	}
	_, err := containedDirectory(root, filepath.Join(root, filepath.FromSlash(relative)))
	if err != nil {
		return fmt.Errorf("validate dev.server_package directory: %w", err)
	}
	return nil
}

func validateDirectory(root, value string) (string, error) {
	if !utf8.ValidString(value) || value == "" || value == "." || path.IsAbs(value) || path.Clean(value) != value || strings.ContainsAny(value, "\\\x00?#") {
		return "", fmt.Errorf("dev.vite.directory must be a clean project-relative directory")
	}
	for _, element := range strings.Split(value, "/") {
		if element == "" || element == "." || element == ".." || strings.HasPrefix(element, "-") {
			return "", fmt.Errorf("dev.vite.directory has an invalid path element")
		}
	}
	resolved, err := containedDirectory(root, filepath.Join(root, filepath.FromSlash(value)))
	if err != nil {
		return "", fmt.Errorf("validate dev.vite.directory: %w", err)
	}
	return resolved, nil
}

func containedDirectory(root, candidate string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("make project root absolute: %w", err)
	}
	candidate, err = filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("make directory absolute: %w", err)
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve project root: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve directory: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("path is not an existing directory")
	}
	relative, err := filepath.Rel(canonicalRoot, resolved)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("directory escapes project root")
	}
	return resolved, nil
}

func validateOrigin(value string) (string, int, error) {
	parsed, err := url.Parse(value)
	if err != nil || !strings.HasPrefix(value, "http://") || parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" || parsed.Opaque != "" || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery {
		return "", 0, fmt.Errorf("origin must be an absolute loopback HTTP URL with an explicit port")
	}
	portText := parsed.Port()
	if portText == "" || parsed.Host != "127.0.0.1:"+portText {
		return "", 0, fmt.Errorf("origin must use host 127.0.0.1 and one explicit decimal port")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portText {
		return "", 0, fmt.Errorf("origin port must be decimal in the range 1-65535")
	}
	return "http://127.0.0.1:" + portText, port, nil
}
