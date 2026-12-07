//go:build !darwin && !linux

package devconfig

import (
	"fmt"
	"os"
)

func openConfig(name string) (*os.File, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("frank.toml is not a regular file")
	}
	return os.Open(name)
}
