//go:build windows

package hookflow

import "syscall"

// detachAttr starts a worker in its own process group with its own hidden
// console, so it outlives the caller's console. CREATE_NO_WINDOW, not
// DETACHED_PROCESS: a worker without any console would give each console
// child it runs (git, the CLI) a new visible console window.
func detachAttr() *syscall.SysProcAttr {
	const createNewProcessGroup = 0x00000200
	const createNoWindow = 0x08000000
	return &syscall.SysProcAttr{CreationFlags: createNewProcessGroup | createNoWindow}
}
