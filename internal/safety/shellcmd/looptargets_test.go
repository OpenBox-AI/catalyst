package shellcmd

import (
	"slices"
	"testing"
)

func TestRedirectLoopTargets(t *testing.T) {
	for _, tc := range []struct {
		cmd     string
		targets []string // nil: the target stays unknown
	}{
		{`for f in a b; do python3 scripts/$f.py > "out-$f.txt"; done`, []string{"out-a.txt", "out-b.txt"}},
		{`for f in a b; do echo hi > out-$f.txt; done`, []string{"out-a.txt", "out-b.txt"}},
		{`for f in 'a b' c; do echo hi >> "logs/run-${f}"; done`, []string{"logs/run-a b", "logs/run-c"}},
		{`for d in gen docs; do echo hi > "$d/out.txt"; done`, []string{"gen/out.txt", "docs/out.txt"}},
		{`for d in x y; do for f in a b; do echo hi > "$d-$f"; done; done`, []string{"x-a", "y-a", "x-b", "y-b"}},
		{`cd sub && for f in a; do echo hi > "/tmp/$f.log"; done`, []string{"/tmp/a.log"}},
		// A quoted * names itself.
		{`for f in a b; do echo hi > "o*t-$f.txt"; done`, []string{"o*t-a.txt", "o*t-b.txt"}},

		// A variable that is not a loop's, or a loop that may not give it
		// one of its words.
		{`echo hi > "out-$NAME.txt"`, nil},
		{`f=a; for g in b; do echo hi > "out-$f.txt"; done`, nil},
		{`for f in a b; do :; done; echo hi > "out-$f.txt"`, nil},
		{`for f; do echo hi > "out-$f.txt"; done`, nil},
		{`for f in $LIST; do echo hi > "out-$f.txt"; done`, nil},
		{`for f in a/b c; do echo hi > "out-$f.txt"; done`, nil},
		{`for f in a* b; do echo hi > "out-$f.txt"; done`, nil},
		{`for f in {a,b}; do echo hi > "out-$f.txt"; done`, nil},
		{`for f in ~ b; do echo hi > "out-$f.txt"; done`, nil},
		{`for f in "$(ls)"; do echo hi > "out-$f.txt"; done`, nil},
		{`for f in a b; do f=x; echo hi > "out-$f.txt"; done`, nil},
		{`for f in a b; do f=x true; echo hi > "out-$f.txt"; done`, nil},
		{`for f in a b; do read -r f; echo hi > "out-$f.txt"; done`, nil},
		{`for f in a b; do printf -v f x; echo hi > "out-$f.txt"; done`, nil},
		{`for f in a b; do echo $((f=1)) > "out-$f.txt"; done`, nil},
		{`for f in a b; do ((f=2)); echo hi > "out-$f.txt"; done`, nil},
		{`for f in a b; do for ((i=0; 0; i=1)); do :; done; echo hi > "out-$f.txt"; done`, nil},
		{`for f in a b; do for f in c; do :; done; echo hi > "out-$f.txt"; done`, nil},
		{`for f in a b; do cd sub; echo hi > "out-$f.txt"; done`, nil},
		{`for f in a b; do exec {f}>&-; echo hi > "out-$f.txt"; done`, nil},
		{`declare -u f; for f in a b; do echo hi > "out-$f.txt"; done`, nil},
		{`g() { f=x; }; for f in a b; do g; echo hi > "out-$f.txt"; done`, nil},
		{`trap 'f=x' DEBUG; for f in a b; do echo hi > "out-$f.txt"; done`, nil},
		{`for f in a b; do sh -c 'echo hi > "out-$f.txt"'; done`, nil},
		{`select f in a b; do echo hi > "out-$f.txt"; done`, nil},
		// A word read with anything else that is not a loop's literal.
		{`for f in a b; do echo hi > "out-$f-$(date).txt"; done`, nil},
		{`for f in a b; do echo hi > "out-$f-$X.txt"; done`, nil},
		{`for f in a b; do echo hi > out-$f*.txt; done`, nil},
		// Input is not a write.
		{`for f in a b; do cat < "in-$f.txt"; done`, nil},
	} {
		p := Parse(tc.cmd, testCwd, testHome)
		if p.Unavailable {
			t.Fatalf("Parse(%q) unavailable: %s", tc.cmd, p.Reason)
		}
		var got []string
		n := 0
		for _, c := range p.Calls {
			for _, r := range c.Redirects {
				if r.Op == ">" || r.Op == ">>" || r.Op == "<" {
					n++
					got = r.LoopTargets
					if r.Literal {
						t.Errorf("Parse(%q) redirect %q is literal", tc.cmd, r.Target)
					}
				}
			}
		}
		if n != 1 {
			t.Fatalf("Parse(%q) has %d file redirects, want 1", tc.cmd, n)
		}
		if !slices.Equal(got, tc.targets) {
			t.Errorf("Parse(%q) loop targets = %q, want %q", tc.cmd, got, tc.targets)
		}
	}
}
