//go:build !windows

package main

import (
	"os/exec"
	"path/filepath"
	"runtime"
)

func platformCodexPaths(home string) []string {
	if runtime.GOOS != "darwin" {
		return nil
	}
	const bundled = "ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex"
	paths := []string{filepath.Join("/Applications", bundled)}
	if home != "" {
		paths = append(paths, filepath.Join(home, "Applications", bundled))
	}
	return paths
}

func hideCodexProbeWindow(*exec.Cmd) {}
