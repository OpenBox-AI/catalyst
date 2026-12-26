package main

import "golang.org/x/sys/windows"

var createStorageMemoryNotification = windows.NewLazySystemDLL("kernel32.dll").NewProc("CreateMemoryResourceNotification")

// Poll the system's low-memory notification only when a batch is due.
func storageUnderPressure() bool {
	const lowMemoryResourceNotification = 0
	handle, _, _ := createStorageMemoryNotification.Call(lowMemoryResourceNotification)
	if handle == 0 {
		return true
	}
	h := windows.Handle(handle)
	defer windows.CloseHandle(h)
	state, err := windows.WaitForSingleObject(h, 0)
	return err != nil || state != uint32(windows.WAIT_TIMEOUT)
}
