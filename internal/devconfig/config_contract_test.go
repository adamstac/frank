package devconfig

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type settings struct {
	serverPackage, serverOrigin, directory, viteOrigin string
}

func validSettings() settings {
	return settings{"./cmd/server", "http://127.0.0.1:8080", "web", "http://127.0.0.1:5173"}
}

func (s settings) text() string {
	return "[dev]\nserver_package = " + strconv.Quote(s.serverPackage) +
		"\nserver_origin = " + strconv.Quote(s.serverOrigin) +
		"\n\n[dev.vite]\ndirectory = " + strconv.Quote(s.directory) +
		"\norigin = " + strconv.Quote(s.viteOrigin) + "\n"
}

func resolvedProject(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(project(t))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func requireAccepted(t *testing.T, root, content string) Config {
	t.Helper()
	writeConfig(t, root, content)
	config, err := Load(root)
	if err != nil {
		t.Fatalf("refused: %v\n%s", err, content)
	}
	if config.Vite == nil {
		t.Fatalf("no Vite configuration from\n%s", content)
	}
	return config
}

func requireRefused(t *testing.T, root, content string) {
	t.Helper()
	writeConfig(t, root, content)
	if config, err := Load(root); err == nil {
		t.Fatalf("accepted as %+v:\n%s", config, content)
	}
}

func TestEachDocumentFaultIsRefused(t *testing.T) {
	const (
		dev  = "[dev]\nserver_package = \"./cmd/server\"\nserver_origin = \"http://127.0.0.1:8080\"\n"
		vite = "[dev.vite]\ndirectory = \"web\"\norigin = \"http://127.0.0.1:5173\"\n"
	)
	root := resolvedProject(t)
	requireAccepted(t, root, dev+vite)
	for name, content := range map[string]string{
		"empty file":                "",
		"no server_package":         strings.Replace(dev, "server_package = \"./cmd/server\"\n", "", 1) + vite,
		"no server_origin":          strings.Replace(dev, "server_origin = \"http://127.0.0.1:8080\"\n", "", 1) + vite,
		"no directory":              dev + strings.Replace(vite, "directory = \"web\"\n", "", 1),
		"no Vite origin":            dev + strings.Replace(vite, "origin = \"http://127.0.0.1:5173\"\n", "", 1),
		"empty server_origin":       strings.Replace(dev, "http://127.0.0.1:8080", "", 1),
		"number for server_package": strings.Replace(dev, "\"./cmd/server\"", "3", 1),
		"number for server_origin":  strings.Replace(dev, "\"http://127.0.0.1:8080\"", "8080", 1),
		"list for directory":        dev + strings.Replace(vite, "\"web\"", "[\"web\"]", 1),
		"number for Vite origin":    dev + strings.Replace(vite, "\"http://127.0.0.1:5173\"", "5173", 1),
		"text for vite":             dev + "vite = \"web\"\n",
		"list of vite tables":       dev + strings.Replace(vite, "[dev.vite]", "[[dev.vite]]", 1),
		"unknown top-level key":     "version = 1\n" + dev + vite,
		"unknown dev key":           dev + "watch = true\n" + vite,
		"unknown vite key":          dev + vite + "port = 5173\n",
		"repeated key":              dev + "server_package = \"./cmd/server\"\n" + vite,
		"repeated vite table":       dev + vite + vite,
		"invalid UTF-8":             dev + vite + "# \xff\n",
	} {
		t.Run(name, func(t *testing.T) { requireRefused(t, root, content) })
	}
}

func TestEachOriginRuleAppliesToBothServers(t *testing.T) {
	root := resolvedProject(t)
	for name, set := range map[string]func(*settings, string){
		"server": func(s *settings, origin string) { s.serverOrigin = origin },
		"vite":   func(s *settings, origin string) { s.viteOrigin = origin },
	} {
		content := func(origin string) string {
			values := validSettings()
			set(&values, origin)
			return values.text()
		}
		for _, port := range []int{1, 80, 65535} {
			for _, slash := range []string{"", "/"} {
				want := "http://127.0.0.1:" + strconv.Itoa(port)
				t.Run(name+" accepts "+want+slash, func(t *testing.T) {
					config := requireAccepted(t, root, content(want+slash))
					gotOrigin, gotPort := config.ServerOrigin, config.ServerPort
					if name == "vite" {
						gotOrigin, gotPort = config.Vite.Origin, config.Vite.Port
					}
					if gotOrigin != want || gotPort != port {
						t.Fatalf("origin=%q port=%d", gotOrigin, gotPort)
					}
				})
			}
		}
		for _, origin := range []string{
			"https://127.0.0.1:8443", "//127.0.0.1:8443", "127.0.0.1:8443", "http:127.0.0.1:8443",
			"http://localhost:8443", "http://0.0.0.0:8443", "http://127.0.0.2:8443", "http://127.1:8443", "http://[::1]:8443", "http://[::ffff:127.0.0.1]:8443",
			"http://127.0.0.1", "http://127.0.0.1:", "http://127.0.0.1/", "http://127.0.0.1:0", "http://127.0.0.1:65536", "http://127.0.0.1:+8443", "http://127.0.0.1:08443", "http://127.0.0.1:http",
			"http://127.0.0.1:8443/app", "http://127.0.0.1:8443//", "http://127.0.0.1:8443/?a=b", "http://127.0.0.1:8443?", "http://127.0.0.1:8443/#top",
			"http://user@127.0.0.1:8443", "http://@127.0.0.1:8443",
			" http://127.0.0.1:8443", "http://127.0.0.1:8443 ",
		} {
			t.Run(name+" refuses "+origin, func(t *testing.T) { requireRefused(t, root, content(origin)) })
		}
	}
	t.Run("equal ports", func(t *testing.T) {
		values := validSettings()
		values.viteOrigin = values.serverOrigin + "/"
		requireRefused(t, root, values.text())
	})
}

func TestEachPathRuleIsRefusedAlone(t *testing.T) {
	root := resolvedProject(t)
	folders := []string{"cmd/-server", "cmd/my server", "cmd/server.go", "cmd/server@v1", `cmd\server`, "cmd/sub/server", "-web", `web\app`, "web?app", "web#app"}
	for _, folder := range folders {
		if err := os.MkdirAll(filepath.Join(root, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "cmd", "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{
		"cmd/server", ".", "./", "..", "./..", "../" + filepath.Base(root) + "/cmd/server", filepath.Join(root, "cmd/server"),
		"./cmd/../cmd/server", "./cmd/./server", "./cmd//server", "./cmd/server/", "././cmd/server",
		"./cmd/-server", "./cmd/my server", "./cmd/server.go", "./cmd/server@v1", `./cmd\server`, "./cmd/server\n",
		"./cmd/missing", "./cmd/file",
	} {
		t.Run("package "+value, func(t *testing.T) {
			values := validSettings()
			values.serverPackage = value
			requireRefused(t, root, values.text())
		})
	}
	for _, value := range []string{
		".", "./", "..", "./web", "../" + filepath.Base(root) + "/web", filepath.Join(root, "web"),
		"cmd/../web", "cmd/./server", "cmd//server", "web/", "-web", `web\app`, "web?app", "web#app",
		"missing", "cmd/file",
	} {
		t.Run("directory "+value, func(t *testing.T) {
			values := validSettings()
			values.directory = value
			requireRefused(t, root, values.text())
		})
	}
	t.Run("nested folders", func(t *testing.T) {
		values := validSettings()
		values.serverPackage, values.directory = "./cmd/sub/server", "cmd/sub"
		config := requireAccepted(t, root, values.text())
		if config.ServerPackage != "./cmd/sub/server" || config.Vite.Directory != filepath.Join(root, "cmd", "sub") {
			t.Fatalf("config=%+v vite=%+v", config, config.Vite)
		}
	})
}

func TestSymlinkedFolders(t *testing.T) {
	parent := resolvedProject(t)
	root := filepath.Join(parent, "app")
	for _, folder := range []string{"app/cmd/server", "app/web", "app-other"} {
		if err := os.MkdirAll(filepath.Join(parent, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"inside":  filepath.Join(root, "web"),
		"outside": filepath.Join(parent, "web"),
		"sibling": filepath.Join(parent, "app-other"),
		"above":   parent,
		"itself":  root,
		"nowhere": filepath.Join(root, "missing"),
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range []string{"inside", "outside", "sibling", "above", "above/web", "itself", "nowhere"} {
		for name, set := range map[string]func(*settings){
			"package":   func(s *settings) { s.serverPackage = "./" + link },
			"directory": func(s *settings) { s.directory = link },
		} {
			t.Run(name+" "+link, func(t *testing.T) {
				values := validSettings()
				set(&values)
				if link != "inside" {
					requireRefused(t, root, values.text())
					return
				}
				config := requireAccepted(t, root, values.text())
				if config.Vite.Directory != filepath.Join(root, "web") || config.ServerPackage != values.serverPackage {
					t.Fatalf("config=%+v vite=%+v", config, config.Vite)
				}
			})
		}
	}
	t.Run("project root", func(t *testing.T) {
		link := filepath.Join(parent, "link")
		if err := os.Symlink(root, link); err != nil {
			t.Fatal(err)
		}
		if config := requireAccepted(t, link, validSettings().text()); config.Vite.Directory != filepath.Join(root, "web") {
			t.Fatalf("vite=%+v", config.Vite)
		}
	})
}

func TestSymlinkedConfigIsRefused(t *testing.T) {
	root, elsewhere := resolvedProject(t), t.TempDir()
	writeConfig(t, elsewhere, validSettings().text())
	link := filepath.Join(root, "frank.toml")
	if err := os.Symlink(filepath.Join(elsewhere, "frank.toml"), link); err != nil {
		t.Fatal(err)
	}
	if config, err := Load(root); err == nil {
		t.Errorf("accepted as %+v", config)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	requireAccepted(t, root, validSettings().text())
}

func TestFileSizeLimit(t *testing.T) {
	root := resolvedProject(t)
	padded := func(size int) string {
		content := validSettings().text() + "#"
		return content + strings.Repeat("x", size-len(content))
	}
	requireAccepted(t, root, padded(16<<10))
	requireAccepted(t, root, padded(maxConfigBytes))
	requireRefused(t, root, padded(maxConfigBytes+1))
}
