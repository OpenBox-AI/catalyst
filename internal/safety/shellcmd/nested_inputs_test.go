package shellcmd

import (
	"slices"
	"testing"
)

// GNU parallel appends each argument after ::: (or --) to the command that
// has no {}, and puts it in place of {} when it has.
func TestNestedParallelBuildsTheCommandsItRuns(t *testing.T) {
	cases := []struct {
		cmd      string
		readable bool
		scripts  []string
	}{
		{`parallel git ::: push`, true, []string{"git push"}},
		{`parallel -j1 git ::: push`, true, []string{"git push"}},
		{`parallel git -- push`, true, []string{"git push"}},
		{`parallel sh -c ::: 'git push'`, true, []string{"sh -c 'git push'"}},
		{`parallel git ::: status push`, true, []string{"git status", "git push"}},
		{`parallel -j4 go test ::: ./a ./b`, true, []string{"go test ./a", "go test ./b"}},
		{`parallel echo ::: 'a b'`, true, []string{"echo 'a b'"}},
		{`parallel git {} ::: push`, true, []string{"git push"}},
		{`parallel echo {} {} ::: a b`, true, []string{"echo a a", "echo b b"}},
		{`parallel ::: 'git push' ls`, true, []string{"git push", "ls"}},
		{`echo push | parallel git`, true, []string{`git "$x"`}},
		{`parallel git ::: $x`, false, nil},
		{`parallel git ::: a ::: b`, false, nil},
		{`parallel git ::: a :::+ b`, false, nil},
		{`parallel git :::: f`, false, nil},
		{`parallel -a f git`, false, nil},
		{`parallel --arg-file=f git`, false, nil},
		{`parallel git {.} ::: a.txt`, false, nil},
		{`parallel git {= s/a/b/ =} ::: a`, false, nil},
		{`parallel {} ::: x`, false, nil},
	}
	for _, c := range cases {
		p := Parse(c.cmd, "/work", "/home/u")
		if p.Unavailable || len(p.Calls) == 0 {
			t.Errorf("%q: parse unavailable: %s", c.cmd, p.Reason)
			continue
		}
		n, ok := NestedCommand(p.Calls[len(p.Calls)-1])
		if !ok {
			t.Errorf("%q: not read as a nested command", c.cmd)
			continue
		}
		if n.Readable != c.readable || !slices.Equal(n.Scripts, c.scripts) || (!n.Readable && n.Reason == "") {
			t.Errorf("%q: = %+v, want readable %v scripts %q", c.cmd, n, c.readable, c.scripts)
		}
	}
}

// A shell xargs runs with a script that is built from its input is marked on
// the calls read out of it; a literal script that never takes the input is not.
func TestParseMarksScriptsXargsBuildsFromItsInput(t *testing.T) {
	cases := []struct {
		cmd  string
		from bool
	}{
		{`xargs -0 sh -c`, true},
		{`xargs -I{} bash -c '{}'`, true},
		{`xargs -I@ sh -c @`, true},
		{`xargs -I＠ sh -c ＠`, true},
		{`xargs -0I {} sh -c '{}'`, true},
		{`xargs --replace sh -c '{}'`, true},
		{`xargs -i sh -c '{}'`, true},
		{`xargs sh`, true},
		{`xargs -I{} env -S {}`, true},
		{`xargs env -S 'git'`, true},
		{`xargs -I{} cmd /c {}`, true},
		{`xargs -I{} pwsh -Command {}`, true},
		{`xargs sh -c 'echo "$0"'`, false},
		{`xargs -I{} sh -c 'echo hi' {}`, false},
		{`xargs -n1 echo`, false},
		{`xargs -I{} echo {}`, false},
		{`xargs rm`, false},
		{`xargs wc -l`, false},
		{`sh -c 'git push'`, false},
	}
	for _, c := range cases {
		p := Parse(c.cmd, "/work", "/home/u")
		if p.Unavailable {
			t.Errorf("%q: parse unavailable: %s", c.cmd, p.Reason)
			continue
		}
		got := slices.ContainsFunc(p.Calls, func(call Call) bool { return call.InputScript })
		if got != c.from {
			t.Errorf("%q: InputScript = %v, want %v (calls %+v)", c.cmd, got, c.from, p.Calls)
		}
	}
}

// env reads its split string attached to -S, in a cluster of options, or
// after a long name and =.
func TestParseReadsEnvSplitStringSpellings(t *testing.T) {
	for _, cmd := range []string{
		`env -S"git push"`, `env -S 'git push'`, `env --split-string='git push'`, `env --split-string 'git push'`,
		`env -vS 'git push'`, `env -iS"git push"`, `env -uX -S 'git push'`, `env -vS"git push"`, `env FOO=1 -S 'git push'`,
	} {
		p := Parse(cmd, "/work", "/home/u")
		if p.Unavailable || len(p.Calls) != 1 || p.Calls[0].Name != "git" || !slices.Equal(p.Calls[0].Operands, []string{"push"}) {
			t.Errorf("%q: calls = %+v (unavailable %v), want one git push", cmd, p.Calls, p.Unavailable)
		}
	}
}

// -- ends a wrapper's options: the word after it is the command.
func TestParseOpensWrappersAfterDoubleDash(t *testing.T) {
	for _, cmd := range []string{
		`nohup -- git push`, `time -- git push`, `timeout 5 -- git push`, `timeout -- 5 git push`, `nice -- git push`,
		`command -- git push`, `env -- git push`, `sudo -- git push`, `exec -- git push`, `stdbuf -oL -- git push`, `builtin -- git push`,
	} {
		p := Parse(cmd, "/work", "/home/u")
		if p.Unavailable || len(p.Calls) != 1 || p.Calls[0].Name != "git" || !slices.Equal(p.Calls[0].Operands, []string{"push"}) {
			t.Errorf("%q: calls = %+v (unavailable %v), want one git push", cmd, p.Calls, p.Unavailable)
		}
	}
}
