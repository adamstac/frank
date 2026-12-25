package devconfig

import (
	"strings"
	"testing"
)

func TestLoadRefusesTheWrongLetterCase(t *testing.T) {
	wrong := func(written, right string) string {
		return "unknown setting " + written + "; it must be written " + right
	}
	const dotted = "dev.server_package = \"./cmd/server\"\ndev.server_origin = \"http://127.0.0.1:8080\"\ndev.vite.directory = \"web\"\ndev.vite.origin = \"http://127.0.0.1:5173\"\n"
	const inline = "dev = { server_package = \"./cmd/server\", server_origin = \"http://127.0.0.1:8080\", vite = { directory = \"web\", origin = \"http://127.0.0.1:5173\" } }\n"
	for _, form := range []struct{ name, content string }{{"tables", validConfig}, {"dotted", dotted}, {"inline", inline}} {
		for _, setting := range []struct{ old, new, written, right string }{
			{"server_package", "Server_Package", "dev.Server_Package", "dev.server_package"},
			{"server_origin", "SERVER_ORIGIN", "dev.SERVER_ORIGIN", "dev.server_origin"},
			{"directory", "Directory", "dev.vite.Directory", "dev.vite.directory"},
			{"\"web\"\norigin", "\"web\"\nOrigin", "dev.vite.Origin", "dev.vite.origin"},
			{"dev.vite.origin", "dev.vite.Origin", "dev.vite.Origin", "dev.vite.origin"},
			{", origin", ", Origin", "dev.vite.Origin", "dev.vite.origin"},
			{"[dev.vite]", "[dev.Vite]", "dev.Vite", "dev.vite"},
			{" vite =", " Vite =", "dev.Vite", "dev.vite"},
			{"[dev]", "[DEV]", "DEV", "dev"},
			{"dev =", "Dev =", "Dev", "dev"},
		} {
			content := strings.Replace(form.content, setting.old, setting.new, 1)
			if content == form.content {
				continue
			}
			t.Run(form.name+" "+setting.written, func(t *testing.T) {
				assertRefused(t, content, wrong(setting.written, setting.right))
			})
		}
	}
	dev := "[dev]\nserver_package = \"./cmd/server\"\nserver_origin = \"http://127.0.0.1:8080\"\n"
	for _, test := range []struct{ name, content, want string }{
		{"second setting", dev + "Server_Package = \"./web\"\n", wrong("dev.Server_Package", "dev.server_package")},
		{"second table", dev + "[DEV]\nserver_package = \"./web\"\n", wrong("DEV", "dev")},
		{"second Vite table", validConfig + "[dev.VITE]\norigin = \"http://127.0.0.1:9\"\n", wrong("dev.VITE", "dev.vite")},
		{"dotted Vite table", strings.ReplaceAll(dotted, "vite", "Vite"), wrong("dev.Vite", "dev.vite")},
		{"dotted dev table", strings.ReplaceAll(dotted, "dev.", "Dev."), wrong("Dev", "dev")},
		{"table and setting", strings.NewReplacer("[dev]", "[Dev]", "server_package", "Server_Package").Replace(dev), wrong("Dev", "dev") + "; " + wrong("Dev.Server_Package", "dev.server_package")},
		{"with other mistakes", "[dev]\nServer_Package = \"./cmd/server\"\nserver_origin = \"x\"\nreload = true\n", "line 4: unknown setting dev.reload; " + wrong("dev.Server_Package", "dev.server_package") + `; dev.server_origin must be http://127.0.0.1 with a port, such as "http://127.0.0.1:8080"`},
		{"invalid value", strings.Replace(dev, "server_origin = \"http:", "Server_Origin = \"ftp:", 1), wrong("dev.Server_Origin", "dev.server_origin") + `; dev.server_origin must be http://127.0.0.1 with a port, such as "http://127.0.0.1:8080"`},
		{"wrong type", "[dev]\nServer_Package = 3\n", "line 2: dev.server_package must be a quoted string"},
		{"value for table", "Dev = 3\n", "line 1: dev must be a table, written [dev]"},
	} {
		t.Run(test.name, func(t *testing.T) { assertRefused(t, test.content, test.want) })
	}
}

func assertRefused(t *testing.T, content, want string) {
	t.Helper()
	root := project(t)
	writeConfig(t, root, content)
	if _, err := Load(root); err == nil || err.Error() != want {
		t.Fatalf("error=%v\n want=%s\n%s", err, want, content)
	}
}
