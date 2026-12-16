package shellcmd

import "testing"

func TestScriptFile(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		file string
	}{
		{"bash x.sh", "x.sh"},
		{"sh -e scripts/run.sh arg", "scripts/run.sh"},
		{"python3 tool.py --flag", "tool.py"},
		{"python3 -u tool.py", "tool.py"},
		{"node build.js", "build.js"},
		{"perl x.pl", "x.pl"},
		{"ruby x.rb", "x.rb"},
		{"bash -c 'echo hi'", ""},
		{"bash -lc 'echo hi'", ""},
		{"bash -s arg", ""},
		{"bash", ""},
		{"python3 -c 'print(1)'", ""},
		{"python3 -m pytest tests", ""},
		{"python3 - <<'EOF'\nprint(1)\nEOF", ""},
		{"node -e 'console.log(1)'", ""},
		{"node --eval 'console.log(1)'", ""},
		{"perl -e 'print 1' x", ""},
		{"ruby -e 'p 1'", ""},
		{"cat x.sh | bash", ""},
		{"go run main.go", ""},
	} {
		p := Parse(tc.cmd, testCwd, testHome)
		got := ""
		for _, c := range p.Calls {
			if ScriptFile(c) {
				got = c.Operands[0]
			}
		}
		if got != tc.file {
			t.Errorf("ScriptFile(%q) = %q, want %q", tc.cmd, got, tc.file)
		}
	}
}

func TestHeredocSpan(t *testing.T) {
	for _, tc := range []struct {
		cmd, span string
	}{
		{"cat > f.py <<'EOF'\nroot = 1\nEOF\necho done", "root = 1\nEOF"},
		{"cat <<-EOF > f\n\tindented\n\tEOF", "\tindented\n\tEOF"},
		{"cat > f <<\"EOF\"\nquoted\nEOF", "quoted\nEOF"},
		{"tee a b <<EOF\nplain\nEOF", "plain\nEOF"},
	} {
		p := Parse(tc.cmd, testCwd, testHome)
		if p.Unavailable || len(p.Calls) == 0 {
			t.Fatalf("Parse(%q) unavailable: %s", tc.cmd, p.Reason)
		}
		c := p.Calls[0]
		if c.HeredocEnd == 0 || tc.cmd[c.HeredocStart:c.HeredocEnd] != tc.span {
			t.Errorf("Parse(%q) heredoc span %d:%d, want %q", tc.cmd, c.HeredocStart, c.HeredocEnd, tc.span)
		}
	}
	// A nested script's here-document is not in the outer command's text.
	p := Parse("bash -c 'cat > f <<EOF\nx\nEOF'", testCwd, testHome)
	for _, c := range p.Calls {
		if c.HeredocEnd != 0 {
			t.Errorf("nested call %v has an outer span", c.Argv)
		}
	}
	if p := Parse("cat > f <<EOF\nunterminated", testCwd, testHome); !p.Unavailable {
		t.Error("an unterminated here-document parsed")
	}
}
