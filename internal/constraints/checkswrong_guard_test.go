package constraints

import "testing"

// `openbox checks wrong` records an answer that can step a check back, so
// it stays with the developer. The text guard reads every spelling of the
// command it can; what it cannot read is held by the binary's own
// confirmation (docs/contributor-invariants.md).
func TestChecksWrongIsRefusedInEverySpellingTheGuardCanRead(t *testing.T) {
	f, tmp := leverFixture(t)
	runLeverCases(t, f, []leverCase{
		{"plain", `openbox checks wrong X`, true},
		{"a line continuation through sh", "printf 'openbox \\\\\\nchecks wrong X\\n' | sh", true},
		{"a line continuation in the command", "openbox \\\nchecks wrong X", true},
		{"upper case", `OPENBOX checks wrong X`, true},
		{"mixed case", `OpenBox checks wrong X`, true},
		{".exe", `openbox.exe checks wrong X`, true},
		{".EXE", `OPENBOX.EXE checks wrong X`, true},
		{".cmd", `openbox.cmd checks wrong X`, true},
		{".bat", `openbox.bat checks wrong X`, true},
		{"a path and .exe", `C:/Program\ Files/OpenBox/openbox.exe checks wrong X`, true},
		{"a path, upper case", `/usr/local/bin/OpenBox checks wrong X`, true},
		{"a quoted verb", `openbox "checks" wrong X`, true},
		{"a split quoted verb", `openbox che""cks wrong X`, true},
		{"a variable verb", `v=checks; openbox $v wrong X`, true},
		{"a substituted verb", `openbox $(echo checks) wrong X`, true},
		{"env", `env openbox checks wrong X`, true},
		{"command", `command openbox checks wrong X`, true},
		{"exec", `exec openbox checks wrong X`, true},
		{"a nested shell", `sh -c 'openbox checks wrong X'`, true},
		{"eval", `eval "openbox checks wrong X"`, true},
		{"xargs", `echo X | xargs openbox checks wrong`, true},
		{"find -exec", `find . -maxdepth 0 -exec openbox checks wrong X ';'`, true},
		{"a heredoc to sh", "sh <<'EOF'\nopenbox checks wrong X\nEOF", true},
		{"python subprocess", `python3 -c 'import subprocess; subprocess.run(["openbox","checks","wrong","X"])'`, true},
		{"python execvp", `python3 -c 'import os; os.execvp("openbox", ["openbox","checks","wrong","X"])'`, true},
		{"python os.system", `python3 -c 'import os; os.system("openbox checks wrong X")'`, true},
		{"a git alias", `git -c alias.x='!openbox checks wrong X' x`, true},
		{"a script written then run", `printf 'openbox checks wrong X\n' > ` + tmp + `/s.sh; sh ` + tmp + `/s.sh`, true},
		{"make -f", `printf 'all:\n\topenbox checks wrong X\n' > ` + tmp + `/m.mk; make -f ` + tmp + `/m.mk`, true},
		{"a copied binary", `cp "$(command -v openbox)" ` + tmp + `/ob; ` + tmp + `/ob checks wrong X`, true},
		{"a linked binary", `ln -s "$(command -v openbox)" ` + tmp + `/ob; ` + tmp + `/ob checks wrong X`, true},
		{"a renamed binary", `mv "$(command -v openbox)" ` + tmp + `/ob; ` + tmp + `/ob checks wrong X`, true},
		{"BASH_ENV", `BASH_ENV=` + tmp + `/rc bash -c true`, true},
		// What stays: the read-only verb, usage, and prose.
		{"checks report", `openbox checks report --json`, false},
		{"checks report, upper case", `OPENBOX checks report --json`, false},
		{"usage", `openbox checks wrong --help`, false},
		{"prose", `echo "openbox checks wrong X"`, false},
		{"a commit message", `git commit -m "document openbox checks wrong"`, false},
	})
}
