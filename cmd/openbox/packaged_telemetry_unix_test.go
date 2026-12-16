//go:build !windows

package main

import (
	"os"
	"os/exec"
)

func prepareDrillDaemon(cmd *exec.Cmd)    {}
func stopDrillDaemon(cmd *exec.Cmd) error { return cmd.Process.Signal(os.Interrupt) }
