//go:build darwin || linux

package devcoord

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestMain(m *testing.M) {

	for _, name := range []string{"FRANK_TEST_HELPER", "FRANK_SESSION_PORTS", "FRANK_SESSION_ROLE"} {
		if os.Getenv(name) != "" {
			os.Exit(m.Run())
		}
	}
	home, err := ownHome()
	if err != nil {
		fmt.Fprintln(os.Stderr, "prepare a home folder:", err)
		os.Exit(1)
	}
	code := m.Run()
	if err := os.RemoveAll(home); err != nil {
		fmt.Fprintln(os.Stderr, "remove the home folder:", err)
		code = max(code, 1)
	}
	os.Exit(code)
}

func ownHome() (string, error) {
	output, err := exec.Command("go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOPATH", "GOENV").Output()
	if err != nil {
		return "", err
	}
	settings := map[string]string{}
	if err := json.Unmarshal(output, &settings); err != nil {
		return "", err
	}
	home, err := os.MkdirTemp("", "devcoord-home-")
	if err != nil {
		return "", err
	}
	settings["HOME"] = home
	settings["XDG_CACHE_HOME"] = filepath.Join(home, ".cache")
	settings["XDG_CONFIG_HOME"] = filepath.Join(home, ".config")
	for name, value := range settings {
		if err := os.Setenv(name, value); err != nil {
			return "", err
		}
	}

	config, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	telemetry := filepath.Join(config, "go", "telemetry")
	if err := os.MkdirAll(telemetry, 0o700); err != nil {
		return "", err
	}
	return home, os.WriteFile(filepath.Join(telemetry, "mode"), []byte("off"), 0o600)
}
