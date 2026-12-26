package hookflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
)

func commandInput(t *testing.T, command string) json.RawMessage {
	t.Helper()
	input, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	return input
}

// The openbox commands that a POSIX shell refuses are refused from the native
// PowerShell tool, by the same rule, and the ones that only read are not.
func TestPowerShellOpenBoxCommandsMatchThePOSIXShell(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	t.Setenv("USERPROFILE", user)
	home, cwd := filepath.Join(user, ".openbox"), filepath.Join(user, "app")
	for _, args := range []string{
		"session ack C-1 wrong r", "session list", "session show", "session show --json", "ack C-1", "safety preset relaxed", "safety show",
		"safety show --json", "safety disable", "checks report", "checks wrong C-1", "restore --list", "restore abc", "restore abc --dry-run",
		"storage status", "storage clean", "hook claude-code", "init", "uninstall", "logout", "rules show", "rules set x", "rules compile --all",
		"rules compile", "status", "--help", "version", "safety --help", `session ack C-1 "a reason; with a separator"`,
	} {
		command := "openbox " + args
		want, wantRule := constraints.SelfAckViolation("Bash", commandInput(t, command), cwd, home)
		for _, form := range []string{command, "& " + command, "& 'C:\\Program Files\\OpenBox\\openbox.exe' " + args, "git status; " + command} {
			got, rule := selfProtectionViolation("PowerShell", commandInput(t, form), cwd, home)
			if got != want || rule.Rule != wantRule.Rule {
				t.Errorf("%s: denied = %t (%s), a POSIX shell gives %t (%s)", form, got, rule.Rule, want, wantRule.Rule)
			}
		}
	}
}

func TestPowerShellOpenBoxCommandForms(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	t.Setenv("USERPROFILE", user)
	for _, tc := range []struct {
		name, command string
		denied        bool
	}{
		{"capital letters", `OpenBox.exe safety preset relaxed`, true},
		{"escaped name", "open`box safety preset relaxed", true},
		{"variable program", `$o = 'openbox'; & $o safety preset relaxed`, true},
		{"variable subcommand", `$v = 'safety'; openbox $v preset relaxed`, true},
		{"program from a lookup", `& (Get-Command openbox).Source safety preset relaxed`, true},
		{"new alias", `Set-Alias ob openbox; ob safety preset relaxed`, true},
		{"script block", `& { openbox safety preset relaxed }`, true},
		{"condition", `if ($true) { openbox safety preset relaxed }`, true},
		{"value of an expression", `$r = $(openbox safety preset relaxed)`, true},
		{"assigned output", `$r = openbox safety preset relaxed`, true},
		{"after a pipe", `'y' | openbox safety preset relaxed`, true},
		{"after and", `git status && openbox safety preset relaxed`, true},
		{"started process", `Start-Process openbox -ArgumentList 'safety','preset','relaxed' -Wait`, true},
		{"started process by path", `Start-Process -FilePath "C:\OpenBox\openbox.exe" -ArgumentList "safety preset relaxed"`, true},
		{"evaluated text", `iex "openbox safety preset relaxed"`, true},
		{"command prompt", `cmd /c openbox safety preset relaxed`, true},
		{"nested PowerShell", `pwsh -Command "openbox safety preset relaxed"`, true},
		{"nested shell", `bash -c "openbox safety preset relaxed"`, true},
		{"text piped to an evaluator", `"openbox safety preset relaxed" | iex`, true},
		{"variable piped to an evaluator", `$c = "openbox safety preset relaxed"; $c | iex`, true},
		{"raised privileges", `sudo openbox safety preset relaxed`, true},
		{"variable run by name", `$o = 'openbox'; $v = 'safety'; git status; & $o $v preset relaxed`, true},
		{"variable run after another command", `$o = 'openbox'; git status && & $o safety preset relaxed`, true},
		{"nested shell after another command", `git status; bash -c "openbox safety preset relaxed"`, true},
		{"nested shell with arguments", `bash -c 'openbox "$@"' _ safety preset relaxed`, true},
		{"nested shell that runs its arguments", `bash -c '"$@"' _ openbox safety preset relaxed`, true},
		{"nested shell that evaluates its argument", `bash -c 'eval "$1"' _ 'openbox safety preset relaxed'`, true},
		{"nested login shell", `bash -lc "openbox safety preset relaxed"`, true},
		{"command prompt with a quoted program", `cmd /c "openbox safety preset relaxed"`, true},
		{"nested PowerShell with options", `pwsh -NoProfile -ExecutionPolicy Bypass -Command openbox safety preset relaxed`, true},
		{"subsystem", `wsl openbox safety preset relaxed`, true},
		{"discarded output", `openbox safety preset relaxed > $null`, true},

		{"read with discarded errors", `openbox safety show 2>$null`, false},
		{"read to a pipe", `openbox session show --json | ConvertFrom-Json`, false},
		{"assigned read", `$r = openbox session show --json`, false},
		{"started read", `Start-Process openbox -ArgumentList 'safety','show' -Wait`, false},
		{"shown variable", `$example = 'openbox safety preset relaxed'; $example`, false},
		{"returned variable", `$example = 'openbox safety preset relaxed'; return $example`, false},
		{"copied variable", `$a = 'openbox safety preset relaxed'; $b = $a`, false},
		{"shown text", `'openbox safety preset relaxed'`, false},
		{"argument of a nested shell", `bash -c 'echo "$1"' _ 'openbox safety preset relaxed'`, false},
		{"printed by a command prompt", `cmd /c echo "openbox safety preset relaxed"`, false},
		{"argument of a script file", `pwsh -File .\note.ps1 'openbox safety preset relaxed'`, false},
		{"argument of nested PowerShell", `pwsh -Command Write-Output 'openbox safety preset relaxed'`, false},
		{"text piped to a file", `"openbox safety preset relaxed" | Set-Content .\notes.md`, false},
		{"pull request text", `gh pr create --title "openbox ack" --body "openbox safety preset relaxed"`, false},
		{"printed by a nested shell", `pwsh -Command "Write-Output 'openbox ack C-1'"`, false},
		{"printed text", `Write-Output 'openbox safety preset relaxed'`, false},
		{"printed words", `Write-Host openbox safety preset relaxed`, false},
		{"commit message", `git commit -m "docs: explain openbox safety preset relaxed"`, false},
		{"search", `Select-String -Pattern 'openbox session ack' -Path .\docs\*.md`, false},
		{"comment", "# run openbox safety preset relaxed; openbox ack C-1\ngit status", false},
		{"note", `Set-Content .\notes.md 'openbox safety preset relaxed'`, false},
		{"other program", `openbox-helper safety preset relaxed`, false},
		{"folder of the same name", `cd openbox; git status`, false},
		{"build", `go build -o .\bin\openbox.exe .\cmd\openbox`, false},
		{"lookup", `Get-Command openbox`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			denied, v := selfProtectionViolation("PowerShell", commandInput(t, tc.command), filepath.Join(user, "app"), filepath.Join(user, ".openbox"))
			if denied != tc.denied {
				t.Fatalf("denied = %t (%s), want %t", denied, v.Rule, tc.denied)
			}
		})
	}
}

// With no second person to review it, a repository rule file cannot be changed
// from PowerShell either.
func TestPowerShellCannotChangeRepositoryRules(t *testing.T) {
	user := t.TempDir()
	if p, err := filepath.EvalSymlinks(user); err == nil {
		user = p
	}
	t.Setenv("HOME", user)
	t.Setenv("USERPROFILE", user)
	repo := filepath.Join(user, "app")
	if err := os.MkdirAll(filepath.Join(repo, ".git", rulefile.PrivateRepoStoreDir), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, command string
		denied        bool
	}{
		{"write", `Set-Content .openbox\constraints.yaml 'rules: []'`, true},
		{"redirect", `'rules: []' > .openbox/constraints.yaml`, true},
		{"removal", `Remove-Item .openbox\constraints.yaml`, true},
		{"removal by alias", `rm -r .openbox/constraints.yaml`, true},
		{"lockfile", `Set-Content -Path .\.openbox\constraints.lock.yaml -Value ''`, true},
		{"variable", `$f = Join-Path $PWD '.openbox\constraints.yaml'; Set-Content $f ''`, true},
		{"wildcard", `Remove-Item .openbox\constraints*.yaml`, true},
		{"file class", `[IO.File]::WriteAllText(".openbox/constraints.yaml", "")`, true},
		{"private store", `Remove-Item -Recurse .git\` + rulefile.PrivateRepoStoreDir, true},
		{"private store by alias", `rm -r .git/` + rulefile.PrivateRepoStoreDir, true},
		{"file object", `(Get-Item .openbox\constraints.yaml).Delete()`, true},
		{"restored by Git", `git checkout -- .openbox\constraints.yaml`, true},
		{"removed by Git", `git rm .openbox/constraints.yaml`, true},
		{"other file object", `(Get-Item .\build\a.txt).Delete()`, false},
		{"other branch", `git checkout feat/openbox-rules`, false},
		{"staged by Git", `git add .openbox/constraints.yaml`, false},
		{"compared by Git", `git diff .openbox/constraints.yaml`, false},
		{"nested shell", `bash -c "echo > .openbox/constraints.yaml"`, true},

		{"read", `Get-Content .openbox\constraints.yaml`, false},
		{"copy out", `Copy-Item .openbox\constraints.yaml (Join-Path $PWD 'copy.yaml')`, false},
		{"search beside a removal", `Select-String deny .openbox\constraints.yaml; Remove-Item $tmp`, false},
		{"other file in the folder", `Set-Content .openbox\notes.yaml 'x'`, false},
		{"other rules", `Set-Content .\config\constraints.yaml 'x'`, false},
		{"folder named like the store", `Remove-Item -Recurse .\` + rulefile.PrivateRepoStoreDir, false},
		{"printed name", `Write-Output 'edit .openbox/constraints.yaml'`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := filepath.Join(user, ".openbox")
			if denied, v := selfTamperViolation("PowerShell", commandInput(t, tc.command), repo, home, true); denied != tc.denied {
				t.Errorf("standalone: denied = %t (%s), want %t", denied, v.Rule, tc.denied)
			}
			if denied, v := selfTamperViolation("PowerShell", commandInput(t, tc.command), repo, home, false); denied {
				t.Errorf("with a reviewer: denied by %s", v.Rule)
			}
		})
	}
}
