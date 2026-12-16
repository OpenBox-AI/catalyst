package shellcmd

import (
	"slices"
	"strings"
	"testing"
)

// zsh replaces an unquoted word that starts with = by the path of the
// command it names (=openbox is the first openbox on PATH). Where the
// command may run in zsh such a word is not the text it spells; a script
// bash or sh runs keeps it as written.
func TestZshEqualsWordIsNotLiteral(t *testing.T) {
	for _, tc := range []struct {
		command string
		literal bool
	}{
		{"echo x > =openbox", false},
		{"echo x >> =open'box'", false},
		{"cp /tmp/x =openbox", false},
		{"rm =openbox", false},
		{"=git push", false},
		{"test a == b", false},
		{"zsh -c 'echo x > =openbox'", false},
		{"zsh <<'EOF'\necho x > =openbox\nEOF", false},
		{"eval 'echo x > =openbox'", false},
		{"echo x > '=openbox'", true},
		{`echo x > "=openbox"`, true},
		{`echo x > \=openbox`, true},
		{"echo x > a=b", true},
		{"test a = b", true},
		{"bash -c 'echo x > =openbox'", true},
		{"sh -c 'rm =openbox'", true},
		{"sh <<'EOF'\ncp /tmp/x =openbox\nEOF", true},
	} {
		p := Parse(tc.command, testCwd, testHome)
		if p.Unavailable || len(p.Calls) == 0 {
			t.Fatalf("%q did not parse: %+v", tc.command, p)
		}
		c := p.Calls[len(p.Calls)-1]
		literal := c.Literal
		for _, r := range c.Redirects {
			literal = literal && (r.Literal || !r.Output())
		}
		if literal != tc.literal {
			t.Errorf("%q: literal = %t, want %t (%+v)", tc.command, literal, tc.literal, c)
		}
	}
}

// A zsh =name word writes where the command's path is, which the effect
// model cannot read.
func TestZshEqualsWriteIsUnreadable(t *testing.T) {
	for _, command := range []string{"echo x > =openbox", "cp /tmp/x =openbox", "rm =openbox", "touch =openbox", "mv /tmp/x =openbox"} {
		if e := Effect(Parse(command, testCwd, testHome)); !e.Unreadable() {
			t.Errorf("%q: effect %+v is readable", command, e)
		}
	}
	if e := Effect(Parse("bash -c 'rm =openbox'", testCwd, testHome)); e.Unreadable() {
		t.Errorf("bash -c 'rm =openbox' is a literal path: %+v", e)
	}
}

// A for loop over a zsh =name word gives the variable a command's path: it
// is not a loop target, and the word is recorded as a value the variable
// may hold.
func TestZshEqualsLoopWord(t *testing.T) {
	p := Parse(`for f in a =tgt; do echo x > "$f"; done`, testCwd, testHome)
	c := p.Calls[len(p.Calls)-1]
	if len(c.Redirects) != 1 || c.Redirects[0].LoopTargets != nil {
		t.Fatalf("loop over =tgt has loop targets: %+v", c.Redirects)
	}
	if !slices.Contains(p.Vars, VarAssign{Name: "f", Value: "=tgt"}) {
		t.Fatalf("loop value not recorded: %+v", p.Vars)
	}
	p = Parse(`bash -c 'for f in a =tgt; do echo x > "$f"; done'`, testCwd, testHome)
	c = p.Calls[len(p.Calls)-1]
	if len(c.Redirects) != 1 || !slices.Equal(c.Redirects[0].LoopTargets, []string{"a", "=tgt"}) {
		t.Fatalf("a bash loop over =tgt: %+v", c.Redirects)
	}
}

// WordPatterns reads =name as name in each directory of PATH, the process's
// and one the command assigns, and in a directory it does not know.
func TestWordPatternsZshEquals(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/opt/tools/bin")
	vars := []VarAssign{{Name: "PATH", Value: "$HOME/.local/bin:$PATH"}}
	got := WordPatterns("=openbox", vars, "/home/u")
	for _, want := range []string{Wildcard + "/openbox", "/usr/bin/openbox", "/opt/tools/bin/openbox", "/home/u/.local/bin/openbox"} {
		if !slices.Contains(got, want) {
			t.Errorf("WordPatterns(=openbox) = %q, missing %q", got, want)
		}
	}
	if got := WordPatterns(`"$f"`, []VarAssign{{Name: "f", Value: "=openbox"}}, "/home/u"); !slices.Contains(got, "/usr/bin/openbox") {
		t.Errorf("a loop value =openbox: %q", got)
	}
	if got := WordPatterns(`'=openbox'`, nil, "/home/u"); !slices.Equal(got, []string{"=openbox"}) {
		t.Errorf("a quoted =openbox: %q", got)
	}
}

// zsh replaces the =name value of a declaration, and the =name default of
// an unquoted ${NAME:-word}, with a command's path. The forms Bash cannot
// parse at all are unavailable.
func TestZshEqualsInDeclarationsAndDefaults(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/opt/tools/bin")
	for _, cmd := range []string{`export x==openbox; rm $x`, `typeset x==openbox; rm $x`, `local x==openbox; rm $x`, `readonly x==openbox; rm $x`} {
		p := Parse(cmd, testCwd, testHome)
		if p.Unavailable {
			t.Fatalf("Parse(%q) unavailable: %s", cmd, p.Reason)
		}
		if !slices.Contains(p.Vars, VarAssign{Name: "x", Value: "=openbox"}) {
			t.Errorf("%q: the value of x is read as literal: %+v", cmd, p.Vars)
		}
		if got := WordPatterns("$x", p.Vars, testHome); !slices.Contains(got, "/opt/tools/bin/openbox") {
			t.Errorf("%q: WordPatterns($x) = %q", cmd, got)
		}
	}
	if p := Parse(`bash -c 'export x==openbox'`, testCwd, testHome); !slices.Contains(p.Vars, VarAssign{Name: "x", Value: "=openbox", Literal: true}) {
		t.Errorf("a bash script's declaration is not the literal text: %+v", p.Vars)
	}
	if h := Parse(`export HOME==openbox`, testCwd, testHome).Homes; len(h) != 1 || h[0].Literal {
		t.Errorf("HOME==openbox is read as a literal home: %+v", h)
	}
	for _, word := range []string{`${x:-=openbox}`, `${x-=openbox}`, `${x:==openbox}`, `${x:+=openbox}`} {
		if got := WordPatterns(word, nil, testHome); !slices.Contains(got, "/usr/bin/openbox") {
			t.Errorf("WordPatterns(%s) = %q", word, got)
		}
	}
	if got := WordPatterns(`"${x:-=openbox}"`, nil, testHome); slices.Contains(got, "/usr/bin/openbox") {
		t.Errorf("a quoted default is the literal text: %q", got)
	}
	if got := WordPatterns(`${x:-y}`, []VarAssign{{Name: "x", Value: "a", Literal: true}}, testHome); !slices.Contains(got, "a") || !slices.Contains(got, "y") {
		t.Errorf("WordPatterns(${x:-y}) = %q", got)
	}
	for _, cmd := range []string{`x=(=openbox); rm $x`, `rm ${:-=openbox}`, `cat /tmp/x > ${:-=openbox}`, `rm =openbox(N)`} {
		if p := Parse(cmd, testCwd, testHome); !p.Unavailable {
			t.Errorf("Parse(%q) = %+v, want unavailable", cmd, p.Calls)
		}
	}
}

// zsh replaces the =name that starts a pattern replacement's word
// (${x/a/=ls} is /bin/ls when x is a) with a command's path, which may land
// anywhere in the value. It does not in the pattern, in a quoted
// replacement, or past the word's start.
func TestWordPatternsZshEqualsReplacement(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/opt/tools/bin")
	for _, word := range []string{`${x/a/=openbox}`, `${x//a/=openbox}`, `${x/#a/=openbox}`, `${x/%a/=openbox}`} {
		got := WordPatterns(word, nil, testHome)
		if !slices.Contains(got, Wildcard+"/opt/tools/bin/openbox"+Wildcard) || !slices.Contains(got, Wildcard) {
			t.Errorf("WordPatterns(%s) = %q", word, got)
		}
	}
	for _, word := range []string{`"${x/a/=openbox}"`, `${x/a/"=openbox"}`, `${x/=openbox/a}`, `${x/a/b=openbox}`} {
		if got := WordPatterns(word, nil, testHome); !slices.Equal(got, []string{Wildcard}) {
			t.Errorf("WordPatterns(%s) = %q, want only the unknown value", word, got)
		}
	}
}

// ${x:==name} and ${x==name} give x the path of the command, as x==name
// does, so a later $x is that path. A script bash runs takes the word as
// written.
func TestZshEqualsDefaultAssignmentSetsTheName(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/opt/tools/bin")
	for _, cmd := range []string{`: ${x:==openbox}; rm $x`, `: ${x==openbox}; rm $x`} {
		p := Parse(cmd, testCwd, testHome)
		if p.Unavailable {
			t.Fatalf("Parse(%q) unavailable: %s", cmd, p.Reason)
		}
		if got := WordPatterns("$x", p.Vars, testHome); !slices.Contains(got, "/opt/tools/bin/openbox") {
			t.Errorf("%q: WordPatterns($x) = %q", cmd, got)
		}
	}
	if p := Parse(`bash -c ': ${x:==openbox}; rm $x'`, testCwd, testHome); slices.ContainsFunc(p.Vars, func(v VarAssign) bool { return v.Name == "x" }) {
		t.Errorf("a bash script's default assignment is read as zsh's: %+v", p.Vars)
	}
	if p := Parse(`: ${x:=openbox}; rm $x`, testCwd, testHome); slices.ContainsFunc(p.Vars, func(v VarAssign) bool { return v.Name == "x" }) {
		t.Errorf("a plain default assignment is read as an =name: %+v", p.Vars)
	}
}

// Every PATH folder stays a pattern of an =name, however long PATH is, in
// a variable's value or a default as in a bare word: the folder that holds
// the program may come last.
func TestWordPatternsZshEqualsLongPath(t *testing.T) {
	var dirs []string
	for i := range 40 {
		dirs = append(dirs, "/opt/d"+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	dirs = append(dirs, "/opt/tools/bin")
	t.Setenv("PATH", strings.Join(dirs, ":"))
	vars := []VarAssign{{Name: "x", Value: "=openbox"}}
	for _, word := range []string{`=openbox`, `$x`, `"$x"`, `${y:-=openbox}`, `${y:==openbox}`, `${y/a/=openbox}`} {
		got := WordPatterns(word, vars, testHome)
		if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, "/opt/tools/bin/openbox") }) {
			t.Errorf("WordPatterns(%s) with %d PATH folders lost the last one: %d patterns", word, len(dirs), len(got))
		}
	}
}

// A variable that holds the path an =name stands for keeps it through any
// operator, subscript, slice, replacement or modifier on it: the result is
// unknown, but the path may come through whole. A variable that holds no
// such path is only unknown.
func TestWordPatternsZshEqualsKeptThroughOperators(t *testing.T) {
	var dirs []string
	for i := range 40 {
		dirs = append(dirs, "/opt/d"+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	dirs = append(dirs, "/opt/tools/bin")
	t.Setenv("PATH", strings.Join(dirs, ":"))
	kept := Wildcard + "/opt/tools/bin/openbox" + Wildcard
	tainted := []VarAssign{{Name: "x", Value: "=openbox"}, {Name: "y", Value: "${x%.z}"}, {Name: "z", Value: "${w/a/=openbox}"}}
	for _, word := range []string{`${x%.z}`, `${x##nothing}`, `${x:0}`, `${x:0:99}`, `${x/zzz/q}`, `${x//zzz/q}`, `"${x^^}"`, `${x,,}`,
		`${x[0]}`, `${x/zzz/=ls}`, `${y%.q}`, `${z#q}`, `a${x%.z}b`} {
		got := WordPatterns(word, tainted, testHome)
		unknown := slices.ContainsFunc(got, func(p string) bool { return !strings.Contains(p, "openbox") })
		if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, kept) }) || !unknown {
			t.Errorf("WordPatterns(%s) = %d patterns without %q", word, len(got), kept)
		}
		if slices.ContainsFunc(got, func(p string) bool { return strings.ContainsAny(p, pathStart+pathEnd) }) {
			t.Errorf("WordPatterns(%s) kept its marks: %q", word, got)
		}
	}
	plain := []VarAssign{{Name: "x", Value: "/srv/.openbox-cache/x", Literal: true}}
	for _, word := range []string{`${x%.z}`, `${x:0}`, `${#x}`, `${!x}`} {
		if got := WordPatterns(word, append(plain, tainted[1:]...), testHome); !slices.Equal(got, []string{Wildcard}) {
			t.Errorf("WordPatterns(%s) of a plain value = %q, want only the unknown value", word, got)
		}
	}
	if got := WordPatterns(`${#x}`, tainted, testHome); !slices.Equal(got, []string{Wildcard}) {
		t.Errorf("the length of a path is a number: %q", got)
	}
	// zsh reads an =name after a : in an assignment's value, and a default
	// inside a replacement.
	for _, cmd := range []string{`x=a:=openbox; rm ${x#a:}`, `export x=a:=openbox; rm ${x#a:}`, `typeset x=b:a:=openbox; rm ${x##*:}`,
		`x=b; x+=:=openbox; rm ${x#b:}`, `x=a:=openbox; rm $x`, `w=a; x=${w/a/${y:-=openbox}}; rm ${x%q}`} {
		p := Parse(cmd, testCwd, testHome)
		if p.Unavailable {
			t.Fatalf("Parse(%q) unavailable: %s", cmd, p.Reason)
		}
		rm := p.Calls[len(p.Calls)-1]
		if len(rm.NonLiteral) == 0 {
			t.Errorf("%q: the operand is read as literal: %q", cmd, rm.Argv)
			continue
		}
		got := WordPatterns(rm.Argv[1], slices.Concat(p.Vars, rm.Vars), testHome)
		if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, kept) }) {
			t.Errorf("%q: WordPatterns(%s) = %d patterns without %q", cmd, rm.Argv[1], len(got), kept)
		}
	}
	if p := Parse(`bash -c 'x=a:=openbox; rm ${x#a:}'`, testCwd, testHome); len(p.Calls) == 0 || len(p.Calls[len(p.Calls)-1].NonLiteral) > 0 {
		t.Errorf("a bash script's value is read as zsh's: %+v", p.Calls)
	}
}
