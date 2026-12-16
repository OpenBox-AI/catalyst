package shellcmd

import "testing"

// Flat holds only for simple commands joined by ;, &&, || and pipes, where a
// call reads another's output through PipeFrom alone; any other construct,
// and a parse that could not tell, is not flat.
func TestParseFlat(t *testing.T) {
	flat := []string{
		`ls`,
		`P=/x; $P/bin/tool --version; grep -c a f | sort | uniq -c`,
		`a && b || c; d |& e`,
		`grep a f 2>/dev/null > /dev/null`,
		`F=1 cmd arg`,
		`exec 3>/tmp/p; trap x DEBUG; a >&3`,
		`cat <<'EOF'
text
EOF`,
	}
	for _, cmd := range flat {
		if p := Parse(cmd, "/w", "/h"); !p.Flat {
			t.Errorf("%q: not flat (unavailable=%v %s)", cmd, p.Unavailable, p.Reason)
		}
	}
	nested := []string{
		`x $(y)`,
		"x `y`",
		`F=$(y)`,
		`x < <(y)`,
		`F=$(< f)`,
		`echo "${F:-$(y)}"`,
		`(a; b)`,
		`{ a; b; } | c`,
		`a | while read l; do b; done`,
		`for f in a; do b; done`,
		`if a; then b; fi`,
		`case a in b) c;; esac`,
		`f() { a; }; f`,
		`export F=1`,
		`[[ -f a ]]`,
		`(( x = 1 ))`,
		`a & b`,
		`coproc a`,
		`time a`,
		`sh -c 'a; b'`,
		`eval a b`,
		`bash <<'EOF'
a
EOF`,
		`env -S 'a b'`,
		`a 'unterminated`,
	}
	for _, cmd := range nested {
		if p := Parse(cmd, "/w", "/h"); p.Flat {
			t.Errorf("%q: flat", cmd)
		}
	}
}
