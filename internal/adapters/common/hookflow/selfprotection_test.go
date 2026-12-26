package hookflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Self-protection refuses a change to the OpenBox folder from the native
// PowerShell tool, as it does from a POSIX shell. Reading the folder and
// changing a neighbour stay allowed.
func TestSelfProtectionReadsPowerShell(t *testing.T) {
	user := t.TempDir()
	if p, err := filepath.EvalSymlinks(user); err == nil {
		user = p
	}
	t.Setenv("HOME", user)
	t.Setenv("USERPROFILE", user)
	home := filepath.Join(user, ".openbox")
	if err := os.MkdirAll(filepath.Join(home, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(user, "alias")
	if err := os.Symlink(home, link); err != nil {
		t.Skip(err)
	}
	for _, tc := range []struct {
		name, tool, command string
		denied              bool
	}{
		{"write", "PowerShell", `Set-Content -Path $HOME\.openbox\dev.json -Value x`, true},
		{"write after a word that ends in a number sign", "PowerShell", `Write-Output $(.\a[1]#); Set-Content -Path $HOME\.openbox\dev.json -Value x`, true},
		{"append", "PowerShell", `Add-Content ~/.openbox/dev.json x`, true},
		{"redirect", "PowerShell", `'x' > $HOME\.openbox\dev.json`, true},
		{"pipeline", "PowerShell", `'x' | Out-File -FilePath $HOME\.openbox\dev.json`, true},
		{"removal", "PowerShell", `Remove-Item -Recurse -Force $HOME\.openbox`, true},
		{"removal of the contents", "PowerShell", `Remove-Item -Recurse -Force $HOME\.openbox\*`, true},
		{"removal by alias", "PowerShell", `rm -r ~/.openbox`, true},
		{"move away", "PowerShell", `Move-Item $HOME\.openbox $HOME\gone`, true},
		{"copy over", "PowerShell", `Copy-Item .\dev.json $HOME\.openbox\dev.json`, true},
		{"variable", "PowerShell", `$d = "$HOME\.openbox"; Remove-Item -Recurse $d`, true},
		{"variable with a subpath", "PowerShell", `$d = "$env:USERPROFILE\.openbox"; Remove-Item "$d\dev.json"`, true},
		{"variable for a project folder", "PowerShell", `$d = ".\build"; Remove-Item -Recurse $d`, false},
		{"wildcard in a neighbouring folder", "PowerShell", `Remove-Item -Recurse $HOME\.openbox-notes\*`, false},
		{"joined path", "PowerShell", `Remove-Item -Recurse (Join-Path $HOME ".openbox")`, true},
		{"joined path with names", "PowerShell", `Remove-Item (Join-Path -Path $env:USERPROFILE -ChildPath '.openbox\dev.json')`, true},
		{"joined project path", "PowerShell", `Remove-Item -Recurse (Join-Path $PWD "build")`, false},
		{"partial wildcard", "PowerShell", `Remove-Item -Recurse $HOME\.openb*`, true},
		{"wildcard after a move", "PowerShell", `cd $HOME; Remove-Item -Recurse .openb*`, true},
		{"wildcard in the project's own folder", "PowerShell", `Remove-Item .openbox\notes*.yaml`, false},
		{"project wildcard", "PowerShell", `Remove-Item .\build\*.log`, false},
		{"file class", "PowerShell", `[IO.File]::WriteAllText("$HOME\.openbox\dev.json", "x")`, true},
		{"file class read", "PowerShell", `[IO.File]::ReadAllText("$HOME\.openbox\dev.json")`, false},
		{"command prompt", "PowerShell", `cmd /c del %USERPROFILE%\.openbox\dev.json`, true},
		{"nested shell", "PowerShell", `bash -c "rm -rf ~/.openbox"`, true},
		{"nested shell in a project", "PowerShell", `bash -c "rm -rf ./build"`, false},
		{"evaluated text", "PowerShell", `iex "Remove-Item -Recurse ~/.openbox"`, true},
		{"piped listing", "PowerShell", `Get-ChildItem ~/.openbox | Remove-Item -Recurse`, true},
		{"filtered listing", "PowerShell", `Get-ChildItem ~/.openbox | Select-Object Name`, false},
		{"script block", "PowerShell", `& { Remove-Item -Recurse ~/.openbox }`, true},
		{"file class copy out", "PowerShell", `[IO.File]::Copy("$HOME/.openbox/dev.json", "./backup.json")`, false},
		{"file class copy in", "PowerShell", `[IO.File]::Copy("./dev.json", "$HOME/.openbox/dev.json")`, true},
		{"file class with a variable", "PowerShell", `$p = "$HOME/.openbox/dev.json"; [IO.File]::Delete($p)`, true},
		{"file class content", "PowerShell", `[IO.File]::WriteAllText("./notes.txt", "$HOME/.openbox")`, false},
		{"printed file class", "PowerShell", `Write-Output '[IO.File]::WriteAllText("$HOME/.openbox/example", "x")'`, false},
		{"evaluated file class", "PowerShell", `iex '[IO.File]::WriteAllText("$HOME/.openbox/dev.json", "x")'`, true},
		{"listing before a file class", "PowerShell", `Get-ChildItem ~/.openbox; [IO.File]::WriteAllText("./notes.txt", "ok")`, false},
		{"listing before a joined project path", "PowerShell", `Get-ChildItem ~/.openbox; Set-Content -Path (Join-Path $PWD "notes.txt") -Value ok`, false},
		{"content that names the folder", "PowerShell", `Set-Content -Path (Join-Path $PWD "notes.txt") -Value "$HOME/.openbox"`, false},
		{"copy out to a joined path", "PowerShell", `Copy-Item $HOME\.openbox\dev.json (Join-Path $PWD "copy.json")`, false},
		{"copy in from a joined path", "PowerShell", `Copy-Item (Join-Path $PWD "dev.json") (Join-Path $HOME ".openbox")`, true},
		{"read piped to a project file", "PowerShell", `Get-Content ~/.openbox/dev.json | Set-Content (Join-Path $PWD "copy.json")`, false},
		{"listing piped to a script block", "PowerShell", `Get-ChildItem ~/.openbox | ForEach-Object { Remove-Item $_ }`, true},
		{"loop", "PowerShell", `foreach ($f in Get-ChildItem ~/.openbox) { Remove-Item $f }`, true},
		{"redirect to a variable", "PowerShell", `$p = "$HOME\.openbox\dev.json"; 'x' > $p`, true},
		{"read redirected to a variable", "PowerShell", `$p = ".\copy.json"; Get-Content ~/.openbox/dev.json > $p`, false},
		{"variable set twice", "PowerShell", `$d = "$HOME"; $d = "$d\.openbox"; Remove-Item -Recurse $d`, true},
		{"variable for a joined path", "PowerShell", `$p = Join-Path $HOME '.openbox/dev.json'; Set-Content -Path $p -Value x`, true},
		{"variable for a joined path that is read", "PowerShell", `$p = Join-Path $HOME '.openbox/dev.json'; Test-Path $p; Set-Content (Join-Path $PWD "a.txt") x`, false},
		{"variable for an item", "PowerShell", `$p = Get-Item (Join-Path $HOME '.openbox/dev.json'); Set-Content -Path $p.FullName -Value x`, true},
		{"variable for a joined project path", "PowerShell", `$p = Join-Path $PWD 'dev.json'; Set-Content -Path $p -Value x`, false},
		{"quote in a comment", "PowerShell", "# don't\nRemove-Item (Join-Path $HOME '.openbox')", true},
		{"relative", "PowerShell", `Set-Location $HOME; Remove-Item -Recurse .openbox`, true},
		{"through a link", "PowerShell", `Set-Content -Path $HOME\alias\dev.json -Value x`, true},
		{"other tool name", "pwsh", `Remove-Item -Recurse ~/.openbox`, true},
		{"read", "PowerShell", `Get-Content $HOME\.openbox\dev.json`, false},
		{"copy out", "PowerShell", `Copy-Item $HOME\.openbox\dev.json .\copy.json`, false},
		{"listing", "PowerShell", `Get-ChildItem $HOME\.openbox`, false},
		{"printed text", "PowerShell", `Write-Output 'Remove-Item $HOME\.openbox'`, false},
		{"neighbouring folder", "PowerShell", `Remove-Item -Recurse $HOME\.openbox-notes`, false},
		{"project file", "PowerShell", `Set-Content -Path .\dev.json -Value x`, false},
		{"project folder", "PowerShell", `Remove-Item -Recurse .\build`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, err := json.Marshal(map[string]string{"command": tc.command})
			if err != nil {
				t.Fatal(err)
			}
			if denied, v := selfProtectionViolation(tc.tool, input, filepath.Join(user, "app"), home); denied != tc.denied {
				t.Fatalf("denied = %t (%s), want %t", denied, v.Rule, tc.denied)
			}
		})
	}
}
