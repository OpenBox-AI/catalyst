package shellcmd

import (
	"slices"
	"testing"
)

func TestZshGlobQualifiedListing(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		argv [][]string
	}{
		{"ls -d ~/models(N) ~/Models(N) | head -5", [][]string{{"ls", "-d", testHome + "/models", testHome + "/Models"}, {"head", "-5"}}},
		{"ls -t *.log(.om) | head -1", [][]string{{"ls", "-t", "*.log"}, {"head", "-1"}}},
		{"ls -d build(/N) && cat notes.txt(.)", [][]string{{"ls", "-d", "build"}, {"cat", "notes.txt"}}},
		{"wc -l 'my file'(N)", [][]string{{"wc", "-l", "my file"}}},
	} {
		p := Parse(tc.cmd, testCwd, testHome)
		if p.Unavailable {
			t.Fatalf("Parse(%q) unavailable: %s", tc.cmd, p.Reason)
		}
		if Effect(p).Kind != EffectReadsOnly {
			t.Errorf("Effect(%q) = %v, want reads-only", tc.cmd, Effect(p).Kind)
		}
		var argv [][]string
		for _, c := range p.Calls {
			argv = append(argv, c.Argv)
		}
		if !slices.EqualFunc(argv, tc.argv, slices.Equal[[]string]) {
			t.Errorf("Parse(%q) argv = %q, want %q", tc.cmd, argv, tc.argv)
		}
	}
}

func TestZshGlobQualifierStaysUnreadable(t *testing.T) {
	for _, cmd := range []string{
		// A call that writes: dropping a word that matched nothing shifts
		// the words after it.
		"rm -f build(N)",
		"cp notes(N) backup",
		"ls x(N) > listing.txt",
		// A qualifier that runs code, rewrites the name or selects by
		// something other than type, permission or order.
		"ls x(e:'rm -rf ~':)",
		"ls x(+pick)",
		"ls x(:a)",
		"ls x(om[1,3])",
		"ls x(Lk+10)",
		// Not a qualifier closing a word.
		"ls (N)",
		"ls x(N)(.)",
		"ls x(N)y",
		// A nested shell is Bash, never the user's zsh.
		"bash -c 'ls x(N)'",
		// Any other parse failure.
		"ls x(N) )",
	} {
		if p := Parse(cmd, testCwd, testHome); !p.Unavailable {
			t.Errorf("Parse(%q) = %+v, want unavailable", cmd, p.Calls)
		}
	}
}

func TestZshGlobQualifiedKeepsOffsets(t *testing.T) {
	cmd := "ls x(N) | grep -c y && cat <<'EOF'\nbody\nEOF"
	p := Parse(cmd, testCwd, testHome)
	if p.Unavailable || len(p.Calls) != 3 {
		t.Fatalf("Parse(%q) = %+v %s", cmd, p.Calls, p.Reason)
	}
	if c := p.Calls[1]; c.DirectNameEnd == 0 || cmd[c.DirectNameStart:c.DirectNameEnd] != "grep" {
		t.Errorf("grep spans %d:%d in %q", c.DirectNameStart, c.DirectNameEnd, cmd)
	}
	if c := p.Calls[2]; c.HeredocEnd == 0 || cmd[c.HeredocStart:c.HeredocEnd] != "body\nEOF" {
		t.Errorf("here-document spans %d:%d in %q", c.HeredocStart, c.HeredocEnd, cmd)
	}
}
