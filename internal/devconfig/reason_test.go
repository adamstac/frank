package devconfig

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

func TestLoadNamesTheCause(t *testing.T) {
	dev := "[dev]\nserver_package = \"./cmd/server\"\nserver_origin = \"http://127.0.0.1:8080\"\n"
	for _, test := range []struct{ name, content, want string }{
		{"unknown setting", dev + "port = 1\n", "line 4: unknown setting dev.port"},
		{"unknown table", dev + "[other]\n", "line 4: unknown setting other"},
		{"unprintable setting", dev + "\"a\\nb\\u001b\" = 1\n", `line 4: unknown setting dev."a\nb\x1b"`},
		{"wrong type", "[dev]\nserver_package = 3\n", "line 2: dev.server_package must be a quoted string"},
		{"table for string", "[dev.server_package]\n", "line 1: dev.server_package must be a quoted string"},
		{"value for table", dev + "vite = true\n", "line 4: dev.vite must be a table, written [dev.vite]"},
		{"array table", "[[dev]]\n", "line 1: dev must be a table, written [dev]"},
		{"duplicate", "[dev]\nserver_package = \"a\"\nserver_package = \"b\"\n", "line 3: key server_package is already defined"},
		{"unprintable duplicate", "\"a\\nb\" = 1\n\"a\\nb\" = 1\n", `line 2: key a\nb is already defined`},
		{"malformed", "[dev\n", "line 1: expected ']' to close table name"},
		{"missing setting", "[dev]\nserver_package = \"./cmd/server\"\n", "dev.server_origin is missing or empty"},
		{"root package", strings.Replace(dev, "./cmd/server", ".", 1), `dev.server_package must be a directory inside the project, written like "./cmd/server"`},
		{"missing package", strings.Replace(dev, "./cmd/server", "./cmd/\\u0007web", 1), `dev.server_package "./cmd/\\aweb" cannot be used: no such file or directory`},
		{"localhost", strings.Replace(dev, "127.0.0.1", "localhost", 1), `dev.server_origin must be http://127.0.0.1 with a port, such as "http://127.0.0.1:8080"`},
		{"Vite on localhost", dev + "[dev.vite]\ndirectory = \"web\"\norigin = \"http://localhost:5173\"\n", `dev.vite.origin must be http://127.0.0.1 with a port, such as "http://127.0.0.1:5173"`},
		{"lone fragment mark", strings.Replace(dev, "8080", "8080/#", 1), `dev.server_origin must be http://127.0.0.1 with a port, such as "http://127.0.0.1:8080"`},
		{"unknown and invalid", strings.Replace(dev, "http:", "https:", 1) + "reload = true\n", `line 4: unknown setting dev.reload; dev.server_origin must be http://127.0.0.1 with a port, such as "http://127.0.0.1:8080"`},
		{"every value", "[dev]\nserver_package = \".\"\n[dev.vite]\ndirectory = \"..\"\norigin = \"http://127.0.0.1:0\"\n", `dev.server_package must be a directory inside the project, written like "./cmd/server"; dev.server_origin is missing or empty; dev.vite.directory must be a directory inside the project, written like "web"; dev.vite.origin must have a port from 1 to 65535, without leading zeros`},
		{"equal ports", dev + "[dev.vite]\ndirectory = \"web\"\norigin = \"http://127.0.0.1:8080\"\n", "dev.server_origin and dev.vite.origin must use different ports"},
		{"ports of invalid origins", strings.Replace(dev, "8080", "0", 1) + "[dev.vite]\ndirectory = \"web\"\norigin = \"http://127.0.0.1:0\"\n", "dev.server_origin must have a port from 1 to 65535, without leading zeros; dev.vite.origin must have a port from 1 to 65535, without leading zeros"},
		{"inside an unknown table", dev + "[other]\na = 1\n[other.sub]\nb = 1\n[[list]]\n[[list]]\n", "line 4: unknown setting other; line 8: unknown setting list"},
		{"more than are listed", dev + "a=1\nb=1\nc=1\nd=1\ne=1\nf=1\ng=1\n", "line 4: unknown setting dev.a; line 5: unknown setting dev.b; line 6: unknown setting dev.c; line 7: unknown setting dev.d; line 8: unknown setting dev.e; and 2 more"},
		{"longer than is listed", dev + strings.Repeat("a", 190) + "=1\n" + strings.Repeat("b", 190) + "=1\nc=1\n", "line 4: unknown setting dev." + strings.Repeat("a", 190) + "; and 2 more"},
		{"invalid UTF-8", "\xff", "it is not valid UTF-8"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := project(t)
			writeConfig(t, root, test.content)
			_, err := Load(root)
			if err == nil || strings.ReplaceAll(err.Error(), `\\`, `\`) != strings.ReplaceAll(test.want, `\\`, `\`) {
				t.Fatalf("error=%v\n want=%s", err, test.want)
			}
			assertPlain(t, err.Error())
		})
	}
	root := project(t)
	if _, err := Load(root); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file error=%v", err)
	}
	if err := os.Symlink("elsewhere", filepath.Join(root, "frank.toml")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("dangling link error=%v", err)
	}
}

func FuzzLoadErrorText(f *testing.F) {
	for _, seed := range []string{"\"\x1b\" = 1", "[dev]\nserver_package = \"./\\u001b\"\nserver_origin = \"x\"", "[dev]\nserver_package = 1979-05-27", "a.b = 1\na.b.c = 2", "[dev]\nvite = [{x = 1}]", "\"\x1b\" = 1\n\"\n\" = 1\n[dev]\nserver_origin = \"\x1b\""} {
		f.Add(seed)
	}
	root := f.TempDir()
	f.Fuzz(func(t *testing.T, content string) {
		writeConfig(t, root, content)
		if _, err := Load(root); err != nil {
			assertPlain(t, err.Error())
		}
	})
}

func assertPlain(t *testing.T, text string) {
	t.Helper()
	if strings.IndexFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 || len([]rune(text)) > 400 {
		t.Fatalf("error text is not one short printable line: %q", text)
	}
	for _, internal := range []string{"struct", "devconfig", "Document", "strict", "toml:"} {
		if strings.Contains(text, internal) && !strings.Contains(text, "unknown setting") && !strings.Contains(text, "already") {
			t.Fatalf("error text shows internals: %q", text)
		}
	}
}
