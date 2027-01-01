package shellcmd

import (
	"slices"
	"testing"
)

// A variable kept past set, a test, a pipe or an exit places files, but a
// program named through it stays unread.
func TestCarriedLocalNeverNamesTheProgram(t *testing.T) {
	for _, tc := range []struct {
		script string
		read   bool
	}{
		{"b=/x; \"$b/run\" a", true},
		{"b=/x; ls | head; c=/x; \"$c/run\" a", true},

		{"set -e; b=/x; \"$b/run\" a", false},
		{"b=/x; set -o pipefail; \"$b/run\" a", false},
		{"b=/x; [ -d q ]; \"$b/run\" a", false},
		{"b=/x; ls | head; \"$b/run\" a", false},
		{"b=/x; ls || exit 1; \"$b/run\" a", false},
		{"b=/x; ls | head; timeout 5 \"$b/run\" a", false},
		{"b=/x; ls | head; (\"$b/run\" a)", false},
	} {
		p := Parse(tc.script, "/p", "/home/u")
		last := p.Calls[len(p.Calls)-1]
		if p.Unavailable || last.NameLiteral() != tc.read {
			t.Errorf("%q: unavailable %t, name literal %t (%q), want %t", tc.script, p.Unavailable, last.NameLiteral(), last.Argv, tc.read)
		}
	}
	unread := Parse("b=/x; ls | head; \"$b/run\" \"$b/f\" a", "/p", "/home/u")
	if last := unread.Calls[len(unread.Calls)-1]; !slices.Equal(last.NonLiteral, []int{0, 1}) {
		t.Errorf("an unread program's carried operand was read: %+v", last)
	}
	p := Parse("b=/x; ls | head; cp a \"$b/f\"", "/p", "/home/u")
	if last := p.Calls[len(p.Calls)-1]; !last.Literal || last.Argv[2] != "/x/f" {
		t.Errorf("operand not carried: %+v", last)
	}
}
