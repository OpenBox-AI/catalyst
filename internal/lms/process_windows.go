//go:build windows

package lms

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

func platformCheckerTempRoot(dir string) bool {
	// Muse's hook can lack TMP, TEMP and USERPROFILE. Windows then resolves
	// os.TempDir using the system directory instead of the user's temp root.
	local, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return false
	}
	temp, err := os.Stat(filepath.Join(local, "Temp"))
	if err != nil || !temp.IsDir() {
		return false
	}
	actual, err := os.Stat(dir)
	return err == nil && os.SameFile(temp, actual)
}

func processParent(pid int) int {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(h)
	var info windows.PROCESS_BASIC_INFORMATION
	if windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&info), uint32(unsafe.Sizeof(info)), nil) != nil {
		return 0
	}
	return int(info.InheritedFromUniqueProcessId)
}

func processExecutable(pid int) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &size) != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

func prepareProcess(cmd *exec.Cmd) {
	cmd.Cancel = func() error { killTree(cmd.Process.Pid); return nil }
}

// ownPrivateDir reports whether fi (from Lstat) is a real directory, not a
// link or junction to one. The per-user temp folder it sits in is already
// private to this user on Windows.
func ownPrivateDir(fi os.FileInfo) bool {
	return fi.IsDir() && fi.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0
}

func killTree(pid int) {
	if pid > 0 {
		_ = exec.Command(filepath.Join(os.Getenv("SYSTEMROOT"), "System32", "taskkill.exe"), "/T", "/F", "/PID", strconv.Itoa(pid)).Run()
	}
}

func processBirth(pid int) uint64 {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return 0
	}
	return uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime)
}
