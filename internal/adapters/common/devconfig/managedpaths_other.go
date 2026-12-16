//go:build !windows

package devconfig

// Default interpreter when rendering a Windows registration on another OS.
func windowsHookPowerShell() string {
	return `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
}

// hereFolders is unused off Windows: ManagedHooksFileHere never takes the
// Windows branch on another system.
var hereFolders = windowsDefaultFolders

// ClaudeRegistryPolicy is Windows-only; no other system has the policy.
func ClaudeRegistryPolicy() (bool, error) { return false, nil }
