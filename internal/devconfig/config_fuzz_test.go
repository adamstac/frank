package devconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func FuzzLoad(f *testing.F) {
	for _, seed := range []string{
		"[dev]\nserver_package = \"./server\"\nserver_origin = \"http://127.0.0.1:8080\"\n",
		"[dev]\nserver_package = \"./server\"\nserver_origin = \"http://127.0.0.1:8080/\"\n[dev.vite]\ndirectory = \"web\"\norigin = \"http://127.0.0.1:5173\"\n",
		"[dev]\nserver_package = \"../server\"\nserver_origin = \"http://localhost:8080\"\n",
		"[dev]\nunknown = 1\n",
	} {
		f.Add([]byte(seed))
	}
	root, err := filepath.EvalSymlinks(f.TempDir())
	if err != nil {
		f.Fatal(err)
	}
	for _, dir := range []string{"server", "web"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			f.Fatal(err)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if err := os.WriteFile(filepath.Join(root, "frank.toml"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		config, err := Load(root)
		if err != nil {
			return
		}
		origin, port, err := validateOrigin("server", config.ServerOrigin, "")
		if err != nil || origin != config.ServerOrigin || port != config.ServerPort {
			t.Fatalf("server origin %q is not canonical: %v", config.ServerOrigin, err)
		}
		if config.Vite == nil {
			return
		}
		origin, port, err = validateOrigin("vite", config.Vite.Origin, "")
		if err != nil || origin != config.Vite.Origin || port != config.Vite.Port || port == config.ServerPort {
			t.Fatalf("vite origin %q is not canonical or shares the server port: %v", config.Vite.Origin, err)
		}
		if !strings.HasPrefix(config.Vite.Directory, root+string(filepath.Separator)) {
			t.Fatalf("vite directory %q escapes %q", config.Vite.Directory, root)
		}
	})
}
