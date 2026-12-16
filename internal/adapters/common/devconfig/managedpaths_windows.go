//go:build windows

package devconfig

import (
	"errors"
	"path/filepath"
	"sync"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Resolve the system interpreter when reading or writing hook registrations.
// The coding session controls its own PATH and SystemRoot.
var windowsHookPowerShell = sync.OnceValue(func() string {
	return filepath.Join(knownFolder(windows.FOLDERID_System, `C:\Windows\System32`),
		"WindowsPowerShell", "v1.0", "powershell.exe")
})

// hereFolders reads Program Files and ProgramData from Windows' known
// folders, never from %ProgramFiles% or %ProgramData%, which an elevated
// process inherits from the developer's environment.
var hereFolders = windowsFolders{
	programFiles:  func() string { return knownFolder(windows.FOLDERID_ProgramFiles, `C:\Program Files`) },
	programData:   func() string { return knownFolder(windows.FOLDERID_ProgramData, `C:\ProgramData`) },
	codexOverride: codexRequirementsOverride,
}

func knownFolder(id *windows.KNOWNFOLDERID, fallback string) string {
	path, err := windows.KnownFolderPath(id, 0)
	if err != nil || path == "" {
		return fallback
	}
	return path
}

// codexRequirementsOverride is the machine policy's RequirementsPath for
// Codex (HKLM\SOFTWARE\Policies\OpenAI\Codex), which Codex reads in place of
// the ProgramData file. HKLM is writable by administrators only, so the path
// it names is an admin's choice. Its %VARIABLES% are expanded with the
// machine's own folders only (machineFolderVars), never this process's
// environment, which an elevated process inherits from the developer. A
// relative or unreadable value, or one naming any other variable, is ignored.
func codexRequirementsOverride() string {
	const key = `SOFTWARE\Policies\OpenAI\Codex`
	for _, view := range []uint32{registry.WOW64_64KEY, registry.WOW64_32KEY} {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, key, registry.QUERY_VALUE|view)
		if err != nil {
			continue
		}
		raw, _, err := k.GetStringValue("RequirementsPath")
		k.Close()
		if err != nil {
			continue
		}
		if path := expandMachinePath(raw, machineFolderVars()); path != "" && filepath.IsAbs(path) {
			return filepath.Clean(path)
		}
	}
	return ""
}

// machineFolderVars are the machine-level variables a policy path may name,
// each read from Windows' known folders.
func machineFolderVars() map[string]string {
	pf := knownFolder(windows.FOLDERID_ProgramFiles, "")
	pd := knownFolder(windows.FOLDERID_ProgramData, "")
	win := knownFolder(windows.FOLDERID_Windows, "")
	return map[string]string{
		"ProgramFiles":      pf,
		"ProgramW6432":      pf,
		"ProgramFiles(x86)": knownFolder(windows.FOLDERID_ProgramFilesX86, ""),
		"ProgramData":       pd,
		"ALLUSERSPROFILE":   pd,
		"SystemRoot":        win,
		"windir":            win,
		"SystemDrive":       filepath.VolumeName(win),
	}
}

// ClaudeRegistryPolicy reports whether HKLM carries a Claude Code machine
// policy (SOFTWARE\Policies\ClaudeCode, value Settings). Claude Code ranks a
// machine policy above the managed-settings file, so doctor names it: IT's
// policy may decide what runs before the file OpenBox writes is read.
func ClaudeRegistryPolicy() (present bool, err error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Policies\ClaudeCode`, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer k.Close()
	_, _, err = k.GetStringValue("Settings")
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
