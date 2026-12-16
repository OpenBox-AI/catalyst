package laneservice

import (
	"bytes"
	"debug/pe"
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Go linker places the content-derived build ID at the beginning of .text
// on Windows. Read the ID from the loaded main module, since the reported path
// and its timestamps can refer to a replacement for the running executable.
func windowsTaskImageMatches(pid uint32, path string) (bool, error) {
	image, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer image.Close()
	installed, err := image.Stat()
	if err != nil {
		return false, err
	}
	file, err := pe.NewFile(image)
	if err != nil {
		return false, err
	}
	text := file.Section(".text")
	if text == nil {
		return false, errors.New("the installed executable has no text section")
	}
	var prefix [512]byte
	if _, err := text.ReadAt(prefix[:], 0); err != nil {
		return false, err
	}
	id, err := windowsGoBuildID(prefix[:])
	if err != nil {
		return false, err
	}

	process, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ|windows.SYNCHRONIZE, false, pid)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return false, nil // The observed task process has exited.
	}
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(process)
	var module windows.Handle
	var needed uint32
	err = windows.EnumProcessModules(process, &module, uint32(unsafe.Sizeof(module)), &needed)
	if err != nil {
		return false, err
	}
	if module == 0 {
		return false, errors.New("Windows did not report the running task's main module")
	}
	var processPath [32768]uint16
	length := uint32(len(processPath))
	if err := windows.QueryFullProcessImageName(process, 0, &processPath[0], &length); err != nil {
		return false, err
	}
	if !windowsSamePath(windows.UTF16ToString(processPath[:length]), path) {
		return false, nil
	}
	var loaded [512]byte
	if err := windows.ReadProcessMemory(process, uintptr(module)+uintptr(text.VirtualAddress), &loaded[0], uintptr(len(loaded)), nil); err != nil {
		// An older image can lay out or map its sections differently. These
		// address errors show that the expected bytes are absent at this RVA.
		if errors.Is(err, windows.ERROR_PARTIAL_COPY) || errors.Is(err, windows.ERROR_NOACCESS) ||
			errors.Is(err, windows.ERROR_INVALID_ADDRESS) {
			return false, nil
		}
		return false, err
	}
	loadedID, err := windowsGoBuildID(loaded[:])
	if err != nil || !bytes.Equal(id, loadedID) {
		return false, nil
	}
	current, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	if !os.SameFile(installed, current) {
		return false, errors.New("the installed executable changed during readback")
	}
	state, err := windows.WaitForSingleObject(process, 0)
	return state == uint32(windows.WAIT_TIMEOUT), err
}

func windowsGoBuildID(data []byte) ([]byte, error) {
	value, prefix := bytes.CutPrefix(data, []byte("\xff Go build ID: \""))
	id, _, suffix := bytes.Cut(value, []byte("\"\n \xff"))
	if !prefix || !suffix || len(id) == 0 {
		return nil, errors.New("the Go build identity could not be read from the executable image")
	}
	return id, nil
}
