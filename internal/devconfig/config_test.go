package devconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validConfig = `[dev]
server_package = "./cmd/server"
server_origin = "http://127.0.0.1:8080/"

[dev.vite]
directory = "web"
origin = "http://127.0.0.1:5173"
`

func TestLoadValidConfig(t *testing.T) {
	root := project(t)
	writeConfig(t, root, validConfig)
	config, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	wantDirectory, err := filepath.EvalSymlinks(filepath.Join(root, "web"))
	if err != nil {
		t.Fatal(err)
	}
	if config.ServerPackage != "./cmd/server" || config.ServerOrigin != "http://127.0.0.1:8080" || config.ServerPort != 8080 || config.Vite == nil || config.Vite.Origin != "http://127.0.0.1:5173" || config.Vite.Port != 5173 || config.Vite.Directory != wantDirectory {
		t.Fatalf("config=%#v", config)
	}
	writeConfig(t, root, "[dev]\nserver_package = \"./cmd/server\"\nserver_origin = \"http://127.0.0.1:8080\"\n")
	config, err = Load(root)
	if err != nil || config.Vite != nil {
		t.Fatalf("API-only config=%#v error=%v", config, err)
	}
}

func TestLoadRejectsTOMLShapeAndFileBounds(t *testing.T) {
	tests := map[string]string{
		"unknown key":     validConfig + "extra = true\n",
		"unknown table":   validConfig + "[other]\nkey = 1\n",
		"duplicate key":   "[dev]\nserver_package = \"./cmd/server\"\nserver_package = \"./cmd/server\"\nserver_origin = \"http://127.0.0.1:8080\"\n",
		"duplicate table": validConfig + "\n[dev.vite]\ndirectory = \"web\"\n",
		"wrong type":      "[dev]\nserver_package = 3\nserver_origin = \"http://127.0.0.1:8080\"\n",
		"missing key":     "[dev]\nserver_package = \"./cmd/server\"\n",
		"malformed":       "[dev\n",
		"invalid utf8":    string([]byte{'[', 0xff, ']'}) + "\n",
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			root := project(t)
			writeConfig(t, root, content)
			if _, err := Load(root); err == nil {
				t.Fatal("invalid config accepted")
			}
		})
	}
	t.Run("oversized", func(t *testing.T) {
		root := project(t)
		writeConfig(t, root, strings.Repeat("#", maxConfigBytes+1))
		if _, err := Load(root); err == nil {
			t.Fatal("oversized config accepted")
		}
	})
	t.Run("non-regular", func(t *testing.T) {
		root := project(t)
		if err := os.Mkdir(filepath.Join(root, "frank.toml"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(root); err == nil {
			t.Fatal("directory config accepted")
		}
	})
}

func TestLoadRejectsPathsAndSymlinkEscapes(t *testing.T) {
	root := project(t)
	for _, packagePath := range []string{"cmd/server", "./", "./a/../cmd/server", "./-race", "./cmd\\server", "./cmd/server.go", "./cmd/@server", "./cmd//server", "./cmd/\u00a0server"} {
		writeConfig(t, root, strings.Replace(validConfig, "./cmd/server", packagePath, 1))
		if _, err := Load(root); err == nil {
			t.Errorf("package %q accepted", packagePath)
		}
	}
	for _, directory := range []string{".", "./web", "../web", "/web", "web/", "-web", "web\\x", "web?x", "web#x", "web//x"} {
		writeConfig(t, root, strings.Replace(validConfig, "directory = \"web\"", "directory = \""+directory+"\"", 1))
		if _, err := Load(root); err == nil {
			t.Errorf("directory %q accepted", directory)
		}
	}
	outside := t.TempDir()
	if err := os.RemoveAll(filepath.Join(root, "cmd", "server")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "cmd", "server")); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, root, validConfig)
	if _, err := Load(root); err == nil {
		t.Fatal("package symlink escape accepted")
	}
	if err := os.Remove(filepath.Join(root, "cmd", "server")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "cmd", "server"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, "web")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "web")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root); err == nil {
		t.Fatal("Vite symlink escape accepted")
	}
}

func TestLoadRejectsOrigins(t *testing.T) {
	root := project(t)
	for _, origin := range []string{"https://127.0.0.1:8080", "HTTP://127.0.0.1:8080", "http://localhost:8080", "http://0.0.0.0:8080", "http://[::1]:8080", "http://127.0.0.1", "http://127.0.0.1:0", "http://127.0.0.1:65536", "http://127.0.0.1:08080", "http://user@127.0.0.1:8080", "http://127.0.0.1:8080/x", "http://127.0.0.1:8080?x", "http://127.0.0.1:8080#x", "http://127.0.0.1:8080#", "http://127.0.0.1:8080/#", "http://127.0.0.1:8080?", "http://127.0.0.1:8080evil"} {
		writeConfig(t, root, strings.Replace(validConfig, "http://127.0.0.1:8080/", origin, 1))
		if _, err := Load(root); err == nil {
			t.Errorf("origin %q accepted", origin)
		}
	}
	writeConfig(t, root, strings.Replace(validConfig, "http://127.0.0.1:5173", "http://127.0.0.1:8080", 1))
	if _, err := Load(root); err == nil {
		t.Fatal("equal ports accepted")
	}
}

func project(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, directory := range []string{"cmd/server", "web"} {
		if err := os.MkdirAll(filepath.Join(root, directory), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func writeConfig(t *testing.T, root, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "frank.toml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
