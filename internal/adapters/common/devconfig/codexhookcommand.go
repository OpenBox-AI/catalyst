package devconfig

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf16"
)

// CodexGateFallback follows a gated hook's command on macOS and Linux. Codex
// runs the action when a hook fails for any reason other than exit 2 with a
// message on stderr, so a missing or killed engine would let it through. The
// fallback runs in /bin/sh because Codex starts hooks in the user's own shell.
// It cannot cover a timeout: Codex kills the whole hook, fallback included.
const CodexGateFallback = ` || /bin/sh -c 'echo "OpenBox Catalyst could not check this, so it was stopped. Run openbox doctor in your own terminal." >&2; exit 2'`

var windowsCodexEngine = regexp.MustCompile(`^(?:[A-Za-z]:[\\/]|\\\\)`)

// Escape interpolation and PowerShell's alternative double-quote delimiters.
const powerShellSpecial = "[`$“”„]"

var quotePowerShell = regexp.MustCompile(powerShellSpecial)
var unquotePowerShell = regexp.MustCompile("`(" + powerShellSpecial + ")")

func windowsCodexEngineWord(engine string) string {
	return engine[:2] + `"` + quotePowerShell.ReplaceAllString(engine[2:], "`$0") + `"`
}

// Identifies a previous installation when replacing its hook registrations.
const windowsCodexHookExit = " ; if ($null -eq $LASTEXITCODE) { exit 2 }; exit $LASTEXITCODE"

// PreviousWindowsCodexHookMatches lets setup's isolated model check recognize
// the exact registration already on disk while the administrator upgrades it.
func PreviousWindowsCodexHookMatches(command, engine, event string) bool {
	if !validWindowsCodexHook(engine, event) {
		return false
	}
	return command == windowsCodexEngineWord(engine)+" hook codex --managed "+event+windowsCodexHookExit ||
		command == windowsCodexCommand(engine, event, previousCmdHookPrefix, previousWindowsHookLaunch) ||
		command == windowsCodexCommand(engine, event, cmdHookPrefix, previousWindowsHookLaunch)
}

// Codex starts its Windows hook shell with CREATE_NO_WINDOW. PowerShell runs
// this script in that shell. With UseShellExecute off, CreateNoWindow applies
// the same flag to the engine. Redirecting stdout makes .NET pass the shell's
// stdin and stderr handles to the child. In particular, no text writer can
// prepend an encoding preamble to the provider's JSON on stdin.
//
// Constrained Language mode (WDAC or AppLocker lockdown) refuses .NET method
// calls on these types, including the catch block's error writer, so that
// script cannot even report its failure there. In any mode other than
// FullLanguage the engine runs through the module-qualified Start-Process
// instead. It shares the shell's hidden console, so no window opens, and it
// inherits the shell's stdin, stdout and stderr byte for byte. The qualified
// name skips command discovery, which can take many seconds in a fresh
// profile, and hiding progress keeps CLIXML records off stderr under cmd.
//
// If the engine cannot start in that mode, the hook exits 0 without output
// and Codex runs the call ungoverned. Failing open there is a deliberate
// product decision: no error writer is clean in both shells in that mode, and
// a script error would refuse every Codex tool call. The engine normally
// lives under the administrator-owned Program Files, so a developer cannot
// remove it to switch governance off. FullLanguage keeps failing closed.
const windowsHookLaunch = `$ErrorActionPreference = 'Stop'
if ($ExecutionContext.SessionState.LanguageMode -ne 'FullLanguage') {
    $ProgressPreference = 'SilentlyContinue'
    try {
        $child = Microsoft.PowerShell.Management\Start-Process -FilePath "%[1]s" -ArgumentList 'hook codex --managed %[2]s' -NoNewWindow -Wait -PassThru
    } catch {
        exit 0
    }
    if ($null -eq $child.ExitCode) { exit 2 }
    exit $child.ExitCode
}
try {
    $info = [Diagnostics.ProcessStartInfo]::new()
    $info.FileName = "%[1]s"
    $info.Arguments = 'hook codex --managed %[2]s'
    $info.WorkingDirectory = $PWD.ProviderPath
    $info.UseShellExecute = $false
    $info.CreateNoWindow = $true
    $info.RedirectStandardOutput = $true
    $child = [Diagnostics.Process]::Start($info)
    $child.StandardOutput.BaseStream.CopyTo([Console]::OpenStandardOutput())
    $child.WaitForExit()
    exit $child.ExitCode
} catch {
    [Console]::Error.WriteLine('OpenBox could not run the Codex hook.')
    exit 2
}`

// The script registered before Constrained Language mode was handled. Setup
// recognizes it, with either cmd prefix, to replace it during an upgrade.
const previousWindowsHookLaunch = `$ErrorActionPreference = 'Stop'
try {
    $info = [Diagnostics.ProcessStartInfo]::new()
    $info.FileName = "%s"
    $info.Arguments = 'hook codex --managed %s'
    $info.WorkingDirectory = $PWD.ProviderPath
    $info.UseShellExecute = $false
    $info.CreateNoWindow = $true
    $info.RedirectStandardOutput = $true
    $child = [Diagnostics.Process]::Start($info)
    $child.StandardOutput.BaseStream.CopyTo([Console]::OpenStandardOutput())
    $child.WaitForExit()
    exit $child.ExitCode
} catch {
    [Console]::Error.WriteLine('OpenBox could not run the Codex hook.')
    exit 2
}`

// cmd compares two identical literal words, (0){}#, and runs START.
// PowerShell sees only an empty if (0) block before its line comment.
// Even echo $null can stall before the hook starts in a fresh profile.
const cmdHookPrefix = `if (0){}#==(0){}# start "" /b /wait `

const previousCmdHookPrefix = `echo $null # >nul & start "" /b /wait `

// WindowsCodexHookCommand is the exact command the installer writes and the
// isolated model runner can recognize for a known engine and event.
func WindowsCodexHookCommand(engine, event string) (string, bool) {
	if !validWindowsCodexHook(engine, event) {
		return "", false
	}
	return windowsCodexCommand(engine, event, cmdHookPrefix, windowsHookLaunch), true
}

// ConstrainedWindowsCodexHookCommandForTest renders the installed command
// with a first script line that switches the session to Constrained Language
// mode, in both the PowerShell and the cmd route, so a Windows test can run
// the locked-down path on a machine without WDAC or AppLocker.
func ConstrainedWindowsCodexHookCommandForTest(engine, event string) (string, bool) {
	if !validWindowsCodexHook(engine, event) {
		return "", false
	}
	script := "$ExecutionContext.SessionState.LanguageMode = 'ConstrainedLanguage'\n" +
		windowsHookScript(windowsHookLaunch, engine, event)
	return windowsScriptCommand(cmdHookPrefix, script), true
}

func validWindowsCodexHook(engine, event string) bool {
	return windowsCodexEngine.MatchString(engine) && !strings.ContainsAny(engine, "\"\r\n\x00") &&
		event != "" && strings.Trim(event, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz") == ""
}

func windowsCodexCommand(engine, event, cmdPrefix, launch string) string {
	return windowsScriptCommand(cmdPrefix, windowsHookScript(launch, engine, event))
}

func windowsHookScript(launch, engine, event string) string {
	return fmt.Sprintf(launch, quotePowerShell.ReplaceAllString(engine, "`$0"), event)
}

func windowsScriptCommand(cmdPrefix, script string) string {
	// Codex can also select cmd.exe /C. Its first line runs the same script
	// in system PowerShell in the existing hidden console and returns its
	// status. EncodedCommand keeps cmd from expanding engine path characters.
	var encoded []byte
	for _, unit := range utf16.Encode([]rune(script)) {
		encoded = binary.LittleEndian.AppendUint16(encoded, unit)
	}
	cmdLine := cmdPrefix + `"` + windowsHookPowerShell() + `" -NoLogo -NoProfile -NonInteractive -EncodedCommand ` +
		base64.StdEncoding.EncodeToString(encoded) + " & exit /b"
	return cmdLine + "\n" + script
}

// SplitWindowsCodexHookCommand identifies the exact current command or a
// previous registration for readback and migration. Every script form names
// the engine on its .NET FileName line, and the whole command must then equal
// one rendered for that engine and event.
func SplitWindowsCodexHookCommand(command string) (engine, args string, ok bool) {
	if strings.HasPrefix(command, cmdHookPrefix) || strings.HasPrefix(command, previousCmdHookPrefix) {
		_, rest, ok := strings.Cut(command, "\n    $info.FileName = \"")
		path, rest, found := strings.Cut(rest, "\"\n    $info.Arguments = 'hook codex --managed ")
		event, _, end := strings.Cut(rest, "'\n")
		if !ok || !found || !end {
			return "", "", false
		}
		engine = unquotePowerShell.ReplaceAllString(path, "$1")
		want, windows := WindowsCodexHookCommand(engine, event)
		if !windows || command != want && !PreviousWindowsCodexHookMatches(command, engine, event) {
			return "", "", false
		}
		return engine, "hook codex --managed " + event, true
	}
	if len(command) < 4 || command[2] != '"' {
		return "", "", false
	}
	tail, args, ok := strings.Cut(command[3:], `" `)
	engine = command[:2] + unquotePowerShell.ReplaceAllString(tail, "$1")
	if !ok || !windowsCodexEngine.MatchString(engine) || !strings.HasPrefix(command, windowsCodexEngineWord(engine)+" ") {
		return "", "", false
	}
	return engine, strings.TrimSuffix(strings.TrimSpace(args), windowsCodexHookExit), true
}
