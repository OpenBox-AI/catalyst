//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"golang.org/x/sys/windows"
)

type windowsProtectionProcess struct {
	ProcessID      uint32
	ExecutablePath string
	CommandLine    string
}

func windowsProtectionProcessOwner(pid uint32, owner *windows.SID) (bool, error) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return false, err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	return err == nil && user.User.Sid.Equals(owner), err
}

func windowsProtectionListenerOwned(home, label, address string) bool {
	host, value, err := net.SplitHostPort(address)
	ip := net.ParseIP(host)
	port, portErr := strconv.ParseUint(value, 10, 16)
	if err != nil || portErr != nil || port == 0 || !ip.IsLoopback() {
		return false
	}
	// Host and port come from parsed numeric values. Shell code never receives
	// a provider pathname, route string or arbitrary caller-supplied text.
	script := fmt.Sprintf(`
		$rows = @(Get-NetTCPConnection -State Listen -LocalAddress '%s' -LocalPort %d)
		$out = @($rows | ForEach-Object {
			$p = Get-CimInstance Win32_Process -Filter ("ProcessId=" + $_.OwningProcess)
			if ($null -ne $p) { $p | Select-Object ProcessId, ExecutablePath, CommandLine }
		})
		ConvertTo-Json -Compress -InputObject $out
	`, ip.String(), port)
	listeners, err := queryWindowsProtectionProcesses(script)
	if err != nil || len(listeners) != 1 {
		return false
	}
	owner, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	listener := listeners[0]
	if same, err := windowsProtectionProcessOwner(listener.ProcessID, owner.User.Sid); err != nil || !same {
		return false
	}
	bin := filepath.Join(home, ".local", "bin")
	if !slices.ContainsFunc([]string{"openbox-lane.exe", "openbox.exe"}, func(name string) bool {
		return strings.EqualFold(filepath.Clean(listener.ExecutablePath), filepath.Join(bin, name))
	}) {
		return false
	}
	args, err := windows.DecomposeCommandLine(listener.CommandLine)
	return err == nil && len(args) == 4 && args[1] == "lane-run" && args[2] == "--config" &&
		strings.EqualFold(filepath.Clean(args[3]), laneservice.WindowsTaskPath(home, label))
}

func queryWindowsProtectionProcesses(script string) ([]windowsProtectionProcess, error) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const bootstrap = `$ErrorActionPreference = 'Stop'
		[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
	`
	cmd := exec.CommandContext(ctx, filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"),
		"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", bootstrap+script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	raw, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var processes []windowsProtectionProcess
	err = json.Unmarshal(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}), &processes)
	return processes, err
}
