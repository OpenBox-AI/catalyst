//go:build !darwin && !linux

package main

import (
	"errors"
	"os/exec"
)

func launchPlatformSupported() error {
	return errors.New("scoped Codex launch is supported on macOS and Linux")
}

func superviseLaunch(*exec.Cmd, func() error, func() error) (int, bool, error) {
	return 1, false, launchPlatformSupported()
}
