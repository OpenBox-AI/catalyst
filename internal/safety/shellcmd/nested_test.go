package shellcmd

import (
	"slices"
	"testing"
)

func TestNestedCommandReadsTheProgramsParseDoesNotOpen(t *testing.T) {
	cases := []struct {
		cmd      string
		ok       bool
		readable bool
		dialect  Dialect
		scripts  []string
	}{
		{`cmd /c git push`, true, true, DialectCmd, []string{"git push"}},
		{`cmd.exe /d /s /c "git push origin main"`, true, true, DialectCmd, []string{"git push origin main"}},
		{`cmd /cgit push`, true, true, DialectCmd, []string{"git push"}},
		{`cmd /c echo %PATH%`, true, false, DialectSh, nil},
		{`cmd /?`, false, false, "", nil},
		{`pwsh -c 'git push'`, true, true, DialectPowerShell, []string{"git push"}},
		{`powershell.exe -NoProfile -ExecutionPolicy Bypass -Command "git status; git push"`, true, true, DialectPowerShell, []string{"git status; git push"}},
		{`pwsh -wd /tmp -c 'git push'`, true, true, DialectPowerShell, []string{"git push"}},
		{`pwsh -EncodedCommand AAAA`, true, false, DialectSh, nil},
		{`pwsh -File x.ps1`, true, false, DialectSh, nil},
		{`pwsh x.ps1`, true, false, DialectSh, nil},
		{`watch -n 5 git push`, true, true, DialectSh, []string{"git push"}},
		{`watch -x git push origin`, true, true, DialectSh, []string{"git push origin"}},
		{`watch 'git status && git push'`, true, true, DialectSh, []string{"git status && git push"}},
		{`watch $c`, true, false, DialectSh, nil},
		{`watch --help`, false, false, "", nil},
		{`parallel -j4 git push ::: a b`, true, true, DialectSh, []string{"git push a", "git push b"}},
		{`parallel ::: 'git push' ls`, true, true, DialectSh, []string{"git push", "ls"}},
		{`parallel {} ::: x`, true, false, DialectSh, nil},
		{`setsid -f git push`, true, true, DialectSh, []string{"git push"}},
		{`ionice -c 3 git push 'a b'`, true, true, DialectSh, []string{"git push 'a b'"}},
		{`ionice -p 3`, false, false, "", nil},
		{`taskset -p 3`, false, false, "", nil},
		{`chrt 10 git push`, true, true, DialectSh, []string{"git push"}},
		{`flock lock -c 'git push'`, true, true, DialectSh, []string{"git push"}},
		{`flock -n lock git push`, true, true, DialectSh, []string{"git push"}},
		// {} stands for each starting directory: what find reaches lies there.
		{`find . -exec git push {} \; -exec ls {} +`, true, true, DialectSh, []string{"git push .", "ls ."}},
		{`find src lib -exec rm -rf {} +`, true, true, DialectSh, []string{"rm -rf src", "rm -rf lib"}},
		{`find -exec rm -rf {}/x \;`, true, true, DialectSh, []string{"rm -rf ./x"}},
		{`find "$D" -exec rm -rf {} \;`, true, true, DialectSh, []string{`rm -rf "$x"`}},
		{`find ~/* -exec rm -rf {} \;`, true, true, DialectSh, []string{"rm -rf /home/u/*"}},
		{`find . -name x -exec rm -rf ~ \;`, true, true, DialectSh, []string{"rm -rf /home/u"}},
		{`find . -exec {} \;`, true, false, DialectSh, nil},
		{`find . -name x`, false, false, "", nil},
		{`su -c 'git push'`, true, true, DialectSh, []string{"git push"}},
		{`su - root -lc 'git push'`, true, true, DialectSh, []string{"git push"}},
		{`su --command='git push' root`, true, true, DialectSh, []string{"git push"}},
		{`su root`, true, false, DialectSh, nil},
		{`su -c "$X"`, true, false, DialectSh, nil},
		{`fish -c 'rm -rf ~'`, true, true, DialectSh, []string{"rm -rf ~"}},
		{`fish script.fish`, false, false, "", nil},
		{`git push`, false, false, "", nil},
		{`ls`, false, false, "", nil},
	}
	for _, c := range cases {
		p := Parse(c.cmd, "/work", "/home/u")
		if p.Unavailable || len(p.Calls) == 0 {
			t.Errorf("%q: parse unavailable: %s", c.cmd, p.Reason)
			continue
		}
		n, ok := NestedCommand(p.Calls[len(p.Calls)-1])
		if ok != c.ok {
			t.Errorf("%q: ok = %v, want %v", c.cmd, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if n.Readable != c.readable || (c.readable && n.Dialect != c.dialect) || !slices.Equal(n.Scripts, c.scripts) || (!n.Readable && n.Reason == "") {
			t.Errorf("%q: = %+v, want readable %v dialect %q scripts %q", c.cmd, n, c.readable, c.dialect, c.scripts)
		}
	}
}

func TestNestedForeignNamesTheConstructsOfAnotherDialect(t *testing.T) {
	for _, c := range []struct {
		d       Dialect
		cmd     string
		foreign bool
	}{
		{DialectCmd, `start git push`, true},
		{DialectCmd, `call x`, true},
		{DialectCmd, `git push`, false},
		{DialectPowerShell, `Invoke-Expression x`, true},
		{DialectPowerShell, `iex x`, true},
		{DialectPowerShell, `Start-Process git`, true},
		{DialectPowerShell, `curl -Method Post x`, true},
		{DialectPowerShell, `Get-ChildItem`, false},
		{DialectPowerShell, `git push`, false},
		{DialectSh, `Invoke-Expression x`, false},
	} {
		call := Parse(c.cmd, "/work", "/home/u").Calls[0]
		if got := (Nested{Dialect: c.d}).Foreign(call); got != c.foreign {
			t.Errorf("%s %q: Foreign = %v, want %v", c.d, c.cmd, got, c.foreign)
		}
	}
}

// The variables a call is given are listed on the call, through the wrappers
// that run it, and the ones a script sets for itself on Parsed.
func TestParseRecordsVariables(t *testing.T) {
	type v = VarAssign
	cases := []struct {
		cmd    string
		call   []v // on the last call
		parsed []v
	}{
		{`A=1 git log`, []v{{"A", "1", true}}, nil},
		{`A=1 B='x y' git log`, []v{{"A", "1", true}, {"B", "x y", true}}, nil},
		{`A=$x git log`, []v{{"A", "$x", false}}, nil},
		{`env A=1 git log`, []v{{"A", "1", true}}, nil},
		{`A=1 time git log`, []v{{"A", "1", true}}, nil},
		{`A=1 sh -c 'git log'`, []v{{"A", "1", true}}, nil},
		{`A=1 env -S 'B=2 git log'`, []v{{"A", "1", true}, {"B", "2", true}}, nil},
		{`A=1; git log`, nil, []v{{"A", "1", true}}},
		{`export A=1 B; git log`, nil, []v{{"A", "1", true}, {"B", "", false}}},
		{`export A=$x; git log`, nil, []v{{"A", "", false}}},
		{`git log`, nil, nil},
	}
	for _, c := range cases {
		p := Parse(c.cmd, "/work", "/home/u")
		if p.Unavailable {
			t.Errorf("%q: unavailable: %s", c.cmd, p.Reason)
			continue
		}
		if got := p.Calls[len(p.Calls)-1].Vars; !slices.Equal(got, c.call) {
			t.Errorf("%q: call vars = %+v, want %+v", c.cmd, got, c.call)
		}
		if !slices.Equal(p.Vars, c.parsed) {
			t.Errorf("%q: parsed vars = %+v, want %+v", c.cmd, p.Vars, c.parsed)
		}
	}
}

func TestGitOptionCommands(t *testing.T) {
	cases := []struct {
		cmd  string
		want []OptionCommand
	}{
		{`git rebase -x 'make test' main`, []OptionCommand{{"-x", "make test", true}}},
		{`git rebase --exec='a b' --exec c main`, []OptionCommand{{"--exec", "a b", true}, {"--exec", "c", true}}},
		{`git rebase -ix cmd main`, []OptionCommand{{"-x", "cmd", true}}},
		{`git rebase -x"$C" main`, []OptionCommand{{"-x", `"$C"`, false}}},
		{`git rebase -x $C main`, []OptionCommand{{"-x", "$C", false}}},
		{`git bisect run sh -c 'git push'`, []OptionCommand{{"bisect run", `sh -c 'git push'`, true}}},
		{`git filter-branch --tree-filter 'rm x' --msg-filter=cat HEAD`, []OptionCommand{{"--tree-filter", "rm x", true}, {"--msg-filter", "cat", true}}},
		{`git clone -u prog url`, []OptionCommand{{"-u", "prog", true}}},
		{`git fetch -u origin`, nil},
		{`git rebase -i main -- -x y`, nil},
		{`git grep -Opager x`, []OptionCommand{{"-O", "pager", true}}},
		{`git grep -O x`, nil},
		{`git log --exec x`, nil},
		{`ls -x y`, nil},
	}
	for _, c := range cases {
		p := Parse(c.cmd, "/work", "/home/u")
		if p.Unavailable {
			t.Errorf("%q: unavailable", c.cmd)
			continue
		}
		got := GitOptionCommands(p.Calls[len(p.Calls)-1])
		if !slices.Equal(got, c.want) {
			t.Errorf("%q: = %+v, want %+v", c.cmd, got, c.want)
		}
	}
}
