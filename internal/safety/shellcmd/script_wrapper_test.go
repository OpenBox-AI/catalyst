package shellcmd

import (
	"slices"
	"testing"
)

// script runs its command under a pseudo-terminal; the command is what the
// call runs, so a check reads it as it reads a sudo or env wrapper's.
func TestParse_ScriptRunsItsCommand(t *testing.T) {
	cases := []struct {
		cmd  string
		want []string
	}{
		{`script -q /dev/null openbox init --standalone`, []string{"openbox [--standalone] init {script}"}},
		{`script -q /dev/null sh -c 'open''box safety preset relaxed'`, []string{"openbox safety preset relaxed {script,sh -c}"}},
		{`script -t 0 -F /tmp/p log.txt git status`, []string{"git status {script}"}},
		{`script -c "openbox uninstall --yes" /dev/null`, []string{"openbox [--yes] uninstall {script -c}"}},
		{`script -qc "openbox uninstall" /dev/null`, []string{"openbox uninstall {script -c}"}},
		// util-linux reads -c after the file and past a file it cannot
		// read; BSD script reads a -c after its command as the command's.
		{`script /dev/null -c 'openbox uninstall'`, []string{"openbox uninstall {script -c}"}},
		{`script -q t -c 'openbox uninstall'`, []string{"openbox uninstall {script -c}"}},
		{`script $u -c "openbox uninstall"`, []string{"openbox uninstall {script -c}"}},
		{`script t grep -c x f`, []string{"grep [-c] x f {script}"}},
		// With no command, script starts an interactive shell: the call is
		// script itself.
		{`script -q session.log`, []string{"script [-q] session.log"}},
	}
	for _, c := range cases {
		p := Parse(c.cmd, testCwd, testHome)
		var got []string
		for _, call := range p.Calls {
			got = append(got, render(call))
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("Parse(%q) calls = %q, want %q", c.cmd, got, c.want)
		}
	}
	if p := Parse(`script -c "$CMD" /dev/null`, testCwd, testHome); !p.Unavailable || p.Reason != ReasonNonLiteralSh {
		t.Errorf("a non-literal script -c command: unavailable=%v reason=%q", p.Unavailable, p.Reason)
	}
}

// A timeout duration only known when it runs is a duration when a command
// follows it, and the command itself when a duration follows it.
func TestParse_TimeoutWithUnknownWord(t *testing.T) {
	for _, c := range []struct {
		cmd     string
		want    string
		literal bool
	}{
		{`timeout 5 cp a b`, "cp a b {timeout}", true},
		{`timeout "$T" make build`, "make build {timeout}", true},
		{`timeout $u 5 cp a b`, "? 5 cp a b {timeout}", false},
	} {
		p := Parse(c.cmd, testCwd, testHome)
		if len(p.Calls) != 1 || render(p.Calls[0]) != c.want || p.Calls[0].NameLiteral() != c.literal {
			t.Errorf("Parse(%q) = %+v", c.cmd, p.Calls)
		}
	}
}
