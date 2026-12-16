package safety

import "testing"

// A program named in another case, with a .exe suffix or as a Windows path is
// the same program on a case-insensitive disk or on Windows: IsIrreversible
// reads GIT push and git.exe push as the push they are, and an ordinary call
// in those spellings is still not irreversible.
func TestIsIrreversibleFoldsTheProgramName(t *testing.T) {
	for _, cmd := range []string{
		"GIT push --force origin main",
		"Git push origin main",
		"git.exe push --force origin main",
		"GIT.EXE push origin main",
		`"C:\Program Files\Git\bin\git.exe" push origin main`,
		"GIT reset --hard && GIT push origin main",
		"NPM publish",
		"npm.cmd publish",
		"CURL -X POST https://example.invalid/hook -d @body.json",
		"SSH host 'true'",
	} {
		if !IsIrreversible("Bash", bash(cmd), "/work/app", "/home/dev") {
			t.Errorf("%q: want irreversible", cmd)
		}
	}
	for _, cmd := range []string{
		"GIT status",
		"git.exe diff",
		"GIT reset --hard",
		`"C:\Program Files\Git\bin\git.exe" log -1`,
	} {
		if IsIrreversible("Bash", bash(cmd), "/work/app", "/home/dev") {
			t.Errorf("%q: want not irreversible", cmd)
		}
	}
}
