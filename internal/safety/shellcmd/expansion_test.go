package shellcmd

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// Brace expansion is read as bash reads it: the parser's words for each
// argument are the words bash prints for it, with ~ the same home.
func TestParse_BraceExpansionMatchesBash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if _, statErr := os.Stat("/bin/bash"); statErr == nil {
		bash, err = "/bin/bash", nil
	}
	if err != nil {
		t.Skip("bash is not installed")
	}
	// Padded and stepped sequences ({01..03}, {1..9..4}) are left out: bash
	// 3.2, macOS's /bin/bash, does not expand them and bash 4 and later do;
	// the parser reads them as the later versions do.
	for _, word := range []string{
		`{~,x}`, `{..,x}`, `~/.open{box,x}/safety`, `a{b,c}d`, `{1..3}`, `{a..c}`, `x{a,b}{1,2}`,
		`{openbox,uninstall}`, `pre{,x}`, `'{a,b}'`, `{a}`, `{a,b`, `"x"{a,b}`, `{a,'b c'}`, `{3..1}`,
	} {
		cmd := exec.Command(bash, "--norc", "--noprofile", "-c", `printf '%s\n' `+word)
		cmd.Env = []string{"HOME=" + testHome, "PATH=/usr/bin:/bin"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: bash: %v", word, err)
		}
		want := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		p := Parse("printf '%s\\n' "+word, testCwd, testHome)
		if p.Unavailable || len(p.Calls) != 1 {
			t.Fatalf("%s: parse %+v", word, p)
		}
		got := p.Calls[0].Argv[2:]
		if !slices.Equal(got, want) {
			t.Errorf("%s: parser %q, bash %q", word, got, want)
		}
		for k := range got {
			if !p.Calls[0].OperandLiteral(k + 1) {
				t.Errorf("%s: word %d not literal", word, k)
			}
		}
	}
}

func TestParse_BraceExpansion(t *testing.T) {
	// More than maxBraceWords words is not read.
	p := Parse(`rm -rf x{1..65}`, testCwd, testHome)
	if c := p.Calls[0]; len(c.Operands) != 1 || c.OperandLiteral(0) {
		t.Errorf("over the cap: %q literal=%v, want one non-literal word", c.Operands, c.OperandLiteral(0))
	}
	p = Parse(`rm -rf x{1..64}`, testCwd, testHome)
	if c := p.Calls[0]; len(c.Operands) != 64 || !c.Literal {
		t.Errorf("at the cap: %d words literal=%v, want 64 literal", len(c.Operands), c.Literal)
	}
	// A brace in the command's name runs the first word.
	p = Parse(`{openbox,uninstall} --provider claude-code`, testCwd, testHome)
	if c := p.Calls[0]; c.Name != "openbox" || !slices.Equal(c.Argv, []string{"openbox", "uninstall", "--provider", "claude-code"}) || c.DirectNameEnd != 0 {
		t.Errorf("command name: %q %q span %d", c.Name, c.Argv, c.DirectNameEnd)
	}
	// A substitution is walked once and the word stays non-literal.
	p = Parse(`rm -rf {a,$(echo b)}`, testCwd, testHome)
	if len(p.Calls) != 2 || p.Calls[1].OperandLiteral(0) {
		t.Errorf("substitution: %d calls, want echo then rm with a non-literal word", len(p.Calls))
	}
	// A redirect that expands to two words is the shell's error; one is the word.
	p = Parse(`echo x > ~/.open{box,x}/dev.json`, testCwd, testHome)
	if r := p.Calls[0].Redirects[0]; r.Literal {
		t.Errorf("ambiguous redirect read as %q", r.Target)
	}
	// The placeholder find and xargs use is not a brace expansion.
	p = Parse(`find . -exec rm {} \;`, testCwd, testHome)
	if !slices.Contains(p.Calls[0].Argv, "{}") {
		t.Errorf("find placeholder: %q", p.Calls[0].Argv)
	}
}

func TestParse_Globs(t *testing.T) {
	cases := []struct {
		cmd, dir string
		glob     bool
	}{
		{`rm -rf build/*`, "build", true},
		{`rm -rf *.o`, ".", true},
		{`rm -rf /*`, "/", true},
		{`rm -rf ~/.openbo?/dev.json`, testHome, true},
		{`rm -rf ~/.openbo[x]/drift.json`, testHome, true},
		{`rm -rf */../../x`, "../x", true},
		{`rm -rf a/b*/c/*`, "a", true},
		{`rm -rf '*'`, "", false},
		{`rm -rf \*`, "", false},
		{`rm -rf "a*"`, "", false},
		{`rm -rf a[b`, "", false},
	}
	for _, c := range cases {
		call := Parse(c.cmd, testCwd, testHome).Calls[0]
		dir, glob := call.OperandGlob(0)
		if glob != c.glob || dir != c.dir {
			t.Errorf("%s: glob %v dir %q, want %v %q", c.cmd, glob, dir, c.glob, c.dir)
		}
		if !call.OperandLiteral(0) {
			t.Errorf("%s: a glob is literal text", c.cmd)
		}
	}
	// A glob is a Possible change at its directory, never its text.
	got, ok := Writes(Parse(`rm -f ~/.openbo?/dev.json; echo x > logs/*.txt`, testCwd, testHome))
	if !ok || len(got) != 2 || got[0].Path != testHome || !got[0].Possible || got[1].Path != testCwd+"/logs" || !got[1].Possible {
		t.Errorf("glob writes %+v ok=%v", got, ok)
	}
	// A program named by a pattern is not known.
	if c := Parse(`/bin/r? -rf /`, testCwd, testHome).Calls[0]; c.NameLiteral() {
		t.Errorf("glob command name read as %q", c.Name)
	}
}

func TestParse_TildeUser(t *testing.T) {
	prev := lookupHome
	defer func() { lookupHome = prev }()
	lookupHome = func(name string) (string, bool) {
		if name == "alice" {
			return "/Users/alice", true
		}
		return "", false
	}
	for _, c := range []struct {
		word, want string
		lit        bool
	}{
		{`~alice/.openbox/dev.json`, "/Users/alice/.openbox/dev.json", true},
		{`~alice`, "/Users/alice", true},
		{`~nobody/x`, `~nobody/x`, false},
		{`~+/x`, `~+/x`, false},
		{`~/x`, testHome + "/x", true},
	} {
		call := Parse("cat "+c.word, testCwd, testHome).Calls[0]
		if call.Operands[0] != c.want || call.OperandLiteral(0) != c.lit {
			t.Errorf("%s: %q literal=%v, want %q %v", c.word, call.Operands[0], call.OperandLiteral(0), c.want, c.lit)
		}
	}
}

// An abbreviated long option is the option it abbreviates, for the
// programs whose parsers take one; an ambiguous one stays unknown.
func TestParse_LongOptionPrefixes(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		flag string
		want bool
	}{
		{`rm --recur --force /`, "r", true},
		{`rm --recur --force /`, "f", true},
		{`git reset --har`, "hard", true},
		{`git clean --f -d`, "force", true},
		{`git checkout --forc main`, "force", true},
		{`git switch --discard old`, "discard-changes", true},
		{`git push --force-w origin main`, "force-with-lease", true},
		{`git push --forc origin main`, "force", false}, // force, force-with-lease, force-if-includes
		{`git reset --m`, "mixed", false},               // mixed or merge
		{`uv run --extra dev ruff`, "extra-index-url", false},
	} {
		got := Parse(c.cmd, testCwd, testHome).Calls[0].Flags[c.flag]
		if got != c.want {
			t.Errorf("%s: flag %s = %v, want %v", c.cmd, c.flag, got, c.want)
		}
	}
	// sort's own table, applied where its writes are read.
	if got, ok := Writes(Parse(`sort --out=x f`, testCwd, testHome)); !ok || len(got) != 1 || got[0].Path != testCwd+"/x" {
		t.Errorf("sort --out: %+v", got)
	}
	// git's global options and the options that carry a command.
	if c := Parse(`git --git-d /x status`, testCwd, testHome).Calls[0]; c.Operands[0] != "status" {
		t.Errorf("git global prefix took the subcommand: %q", c.Operands)
	}
	if got := GitOptionCommands(Parse(`git rebase --exe 'rm -rf ~' main`, testCwd, testHome).Calls[0]); len(got) != 1 || got[0].Script != "rm -rf ~" {
		t.Errorf("rebase --exe: %+v", got)
	}
}
