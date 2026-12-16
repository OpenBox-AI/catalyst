//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// detachFinopsWorker starts the worker in its own process group
// (CREATE_NEW_PROCESS_GROUP) with its own hidden console (CREATE_NO_WINDOW),
// so it outlives the caller and the git it runs opens no console window.
func detachFinopsWorker(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000200 | 0x08000000}
}
