package devconfig

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestWindowsHookUpgradeFromSignedInternalBuild(t *testing.T) {
	const engine = `C:\Program Files\OpenBox\openbox.exe`
	const event = "SessionStart"
	old := windowsCodexCommand(engine, event, previousCmdHookPrefix, previousWindowsHookLaunch)
	// Pin the actual command from ff99af9a, with the default system directory.
	canonical := strings.Replace(old, windowsHookPowerShell(), `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, 1)
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(canonical))); got != "9e3533feb5c71d7e8818d18c17b8bd16991ed2b7f3875cafa8ba98ebbe6c777f" {
		t.Fatalf("changed the prior registration: %s", got)
	}
	current, ok := WindowsCodexHookCommand(engine, event)
	if !ok || current == old || !PreviousWindowsCodexHookMatches(old, engine, event) {
		t.Fatal("setup must recognize and replace the previous registration")
	}
	if path, args, ok := SplitWindowsCodexHookCommand(old); !ok || path != engine || args != "hook codex --managed "+event {
		t.Fatalf("previous registration reads back as %q %q, %v", path, args, ok)
	}
	if PreviousWindowsCodexHookMatches(old+"; exit 0", engine, event) {
		t.Fatal("accepted an edited previous registration")
	}
}

func TestWindowsHookUpgradeFromFullLanguageOnlyLauncher(t *testing.T) {
	const engine = `C:\Program Files\OpenBox $dir\openbox.exe`
	const event = "PreToolUse"
	old := windowsCodexCommand(engine, event, cmdHookPrefix, previousWindowsHookLaunch)
	current, ok := WindowsCodexHookCommand(engine, event)
	if !ok || current == old {
		t.Fatal("the current command must replace the launcher that fails in Constrained Language mode")
	}
	if !strings.Contains(current, "\nif ($ExecutionContext.SessionState.LanguageMode -ne 'FullLanguage') {\n") ||
		!strings.Contains(current, "Microsoft.PowerShell.Management\\Start-Process -FilePath \"C:\\Program Files\\OpenBox `$dir\\openbox.exe\"") {
		t.Fatalf("the current command has no Constrained Language path:\n%s", current)
	}
	if !PreviousWindowsCodexHookMatches(old, engine, event) {
		t.Fatal("setup must recognize the previous registration to replace it")
	}
	if PreviousWindowsCodexHookMatches(current, engine, event) {
		t.Fatal("the current command is not a previous registration")
	}
	for name, command := range map[string]string{"previous": old, "current": current} {
		if path, args, ok := SplitWindowsCodexHookCommand(command); !ok || path != engine || args != "hook codex --managed "+event {
			t.Fatalf("%s registration reads back as %q %q, %v", name, path, args, ok)
		}
	}
	edited := map[string]string{
		"appended":         old + "; exit 0",
		"fail-open":        strings.Replace(old, "    exit 2\n}", "    exit 0\n}", 1),
		"current appended": current + "\nexit 0",
		"other event":      strings.Replace(current, "--managed PreToolUse'", "--managed SessionStart'", 1),
	}
	for name, command := range edited {
		if command == old || command == current {
			t.Fatalf("%s: the edit did not change the command", name)
		}
		if PreviousWindowsCodexHookMatches(command, engine, event) {
			t.Fatalf("%s: accepted an edited registration", name)
		}
		if _, _, ok := SplitWindowsCodexHookCommand(command); ok {
			t.Fatalf("%s: read back an edited registration", name)
		}
	}
}

func TestConstrainedHookCommandOnlyAddsTheLanguageSwitch(t *testing.T) {
	const engine = `C:\Program Files\OpenBox\openbox.exe`
	current, _ := WindowsCodexHookCommand(engine, "PreToolUse")
	constrained, ok := ConstrainedWindowsCodexHookCommandForTest(engine, "PreToolUse")
	_, script, _ := strings.Cut(current, "\n")
	want := windowsScriptCommand(cmdHookPrefix, "$ExecutionContext.SessionState.LanguageMode = 'ConstrainedLanguage'\n"+script)
	if !ok || constrained != want {
		t.Fatalf("the test command differs from the installed one by more than the language switch:\n%s", constrained)
	}
}
