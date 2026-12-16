package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	codexPackageRoots = registeredCodexPackageRoots
	appModelKernel    = windows.NewLazySystemDLL("kernel32.dll")
	packagesByFamily  = appModelKernel.NewProc("GetPackagesByPackageFamily")
	pathByPackageName = appModelKernel.NewProc("GetPackagePathByFullName")
)

func platformCodexPaths(_ string) []string {
	var paths []string
	if local := os.Getenv("LOCALAPPDATA"); filepath.IsAbs(local) {
		paths = append(paths, filepath.Join(local, "Programs", "OpenAI", "Codex", "bin", "codex.exe"))
	}
	for _, root := range codexPackageRoots() {
		paths = append(paths, filepath.Join(root, "app", "resources", "codex.exe"))
	}
	return paths
}

// Windows registers the desktop package for the current user. Its installation
// volume and versioned directory can both change on update.
func registeredCodexPackageRoots() []string {
	family, _ := windows.UTF16PtrFromString("OpenAI.Codex_2p2nqsd0c76g0")
	var count, chars uint32
	status, _, _ := packagesByFamily.Call(uintptr(unsafe.Pointer(family)), uintptr(unsafe.Pointer(&count)), 0, uintptr(unsafe.Pointer(&chars)), 0)
	if status != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) || count == 0 || chars == 0 {
		return nil
	}
	names := make([]*uint16, count)
	buffer := make([]uint16, chars)
	status, _, _ = packagesByFamily.Call(uintptr(unsafe.Pointer(family)), uintptr(unsafe.Pointer(&count)),
		uintptr(unsafe.Pointer(&names[0])), uintptr(unsafe.Pointer(&chars)), uintptr(unsafe.Pointer(&buffer[0])))
	if status != 0 {
		return nil
	}
	var roots []string
	path := make([]uint16, windows.MAX_LONG_PATH)
	for _, name := range names[:count] {
		length := uint32(len(path))
		status, _, _ = pathByPackageName.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&length)), uintptr(unsafe.Pointer(&path[0])))
		if status == 0 {
			roots = append(roots, windows.UTF16ToString(path[:length]))
		}
	}
	runtime.KeepAlive(buffer) // Each name points into this backing buffer.
	return roots
}

func hideCodexProbeWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}
