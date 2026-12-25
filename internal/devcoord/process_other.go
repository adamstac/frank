//go:build !darwin && !linux

package devcoord

import (
	"os/exec"
)

func platformSupported() bool         { return false }
func configureProcessGroup(*exec.Cmd) {}
func signalGroup(int, bool) error     { return nil }
func isGone(error) bool               { return true }
func groupEnded(int, error) bool      { return true }
func otherSystem(error) bool          { return false }
