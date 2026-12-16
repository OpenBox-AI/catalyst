package atr

import (
	"errors"
	"testing"
)

func TestDialect_StripsFlagGroupAndUnicodeEscapes(t *testing.T) {
	if got := NormalizeRegex(`(?is)ignore\s+all`); got != `ignore\s+all` {
		t.Errorf("NormalizeRegex = %q", got)
	}
	if got := NormalizeRegex(`a(?i)b`); got != `a(?i)b` {
		t.Errorf("a mid-pattern flag group was stripped: %q", got)
	}
	// A mid-pattern flag group is a SyntaxError in the pinned Node, so the
	// TypeScript engine never matches it; neither does the port.
	if p := Compile(`a(?i)b`); p.Lane != laneNever {
		t.Errorf("a(?i)b: lane %s, want never", p.Lane)
	}
	out, err := rewriteJS(`A\x42é`, false, dialectRE2)
	if err != nil || out != `AB\x{E9}` {
		t.Errorf("rewrite = %q, %v", out, err)
	}
	if p := Compile(`\u0430dmin`); p.Lane != LaneRE2 || !mustMatch(t, p, "\u0430DMIN") {
		t.Errorf(`\u escape did not compile to a matching RE2 pattern`)
	}
	// Non-unicode mode: \A and \z are identity escapes (the letters), not anchors.
	if p := Compile(`x\Ay`); !mustMatch(t, p, "xAy") || mustMatch(t, p, "xy") {
		t.Errorf(`\A is not the literal A`)
	}
	// Unicode mode (an astral literal sets u): \- outside a class is a SyntaxError.
	if p := Compile("\U0001f600\\-"); p.Lane != laneNever {
		t.Errorf("unicode-mode identity escape: lane %s, want never", p.Lane)
	}
}

func TestDialect_RewriteRespectsClassesAndEscapes(t *testing.T) {
	cases := []struct {
		pattern string
		yes, no []string
	}{
		{`a[\s\S]b`, []string{"a\nb", "a\u00a0b", "axb"}, []string{"ab"}},
		{`a\\s`, []string{`a\s`}, []string{"a "}},
		{`a[.]b`, []string{"a.b"}, []string{"axb"}},
		{`a\.b`, []string{"a.b"}, []string{"axb"}},
		{`a.b`, []string{"axb", "a\tb"}, []string{"a\nb", "a\rb", "a\u2028b"}},
		{`a\sb`, []string{"a\u00a0b", "a\vb", "a\ufeffb"}, []string{"axb"}},
		{`a[^\S\n]b`, []string{"a b", "a\tb"}, []string{"a\nb", "axb"}},
		{`x{2}y`, []string{"xxy"}, []string{"xy"}},
		{`(?:a)\1{3,}`, []string{"a\x01\x01\x01"}, []string{"aaaa"}},
		{`\400\89`, []string{" 089"}, []string{" 89"}},
		{`[\141]\011`, []string{"a\t"}, []string{"a "}},
		{`a{,5}`, []string{"a{,5}"}, []string{"aaaaa"}},
		{`[]a`, nil, []string{"a", "]a"}},
		{`[^]a`, []string{"\na"}, []string{"a"}},
	}
	for _, c := range cases {
		p := Compile(c.pattern)
		if p.Lane != LaneRE2 {
			t.Errorf("%q: lane %s (%v), want re2", c.pattern, p.Lane, p.err)
			continue
		}
		for _, s := range c.yes {
			if !mustMatch(t, p, s) {
				t.Errorf("%q should match %q", c.pattern, s)
			}
		}
		for _, s := range c.no {
			if mustMatch(t, p, s) {
				t.Errorf("%q should not match %q", c.pattern, s)
			}
		}
	}
	if _, err := rewriteJS(`(?<=a)b`, false, dialectRE2); !errors.Is(err, errNotRE2) {
		t.Errorf("lookbehind: %v, want errNotRE2", err)
	}
	for _, bad := range []string{`a**`, `(?P<n>a)`, `[z-a]`, `(a`, `a)`} {
		if p := Compile(bad); p.Lane != laneNever {
			t.Errorf("%q: lane %s, want never (JavaScript rejects it)", bad, p.Lane)
		}
	}
	if !isReDoSSafe(`a+b`) || isReDoSSafe(`(a+)+`) || isReDoSSafe(`(ab|ab)*`) || isReDoSSafe(`.*.*.*`) {
		t.Error("isReDoSSafe disagrees with the engine's three shapes")
	}
}

func mustMatch(t *testing.T, p *Compiled, s string) bool {
	t.Helper()
	ok, err := p.match(s)
	if err != nil {
		t.Fatalf("%q on %q: %v", p.Source, s, err)
	}
	return ok
}
