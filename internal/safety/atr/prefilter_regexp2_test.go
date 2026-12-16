package atr

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

func TestPrefilter_Regexp2Literals(t *testing.T) {
	cases := []struct {
		pattern string
		want    []string // the primary set
		also    [][]string
	}{
		// A lookahead is dropped, not joined: its body's literals are not
		// required at the match position.
		{`(?=[\s\S]{0,300}?command)foo\s+bar`, []string{"foo"}, [][]string{{"bar"}}},
		{`(?<!foo)bar\s+baz`, []string{"bar"}, [][]string{{"baz"}}},
		// A backreference stands for any text, so "abc" and "def" never join.
		{`(x)abc\1def`, []string{"abc"}, [][]string{{"def"}}},
		// A non-ASCII literal leaves the pattern without a prefilter.
		{`(?=x)café`, nil, nil},
		// A repeat RE2 cannot count still yields the literal after it.
		{`(?=y)a{2000}bcd`, []string{"bcd"}, nil},
	}
	for _, c := range cases {
		got, also := regexp2Literals(c.pattern, false)
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%q: literals %q, want %q", c.pattern, got, c.want)
		}
		if len(also) != len(c.also) {
			t.Errorf("%q: further sets %q, want %q", c.pattern, also, c.also)
			continue
		}
		for i := range also {
			if strings.Join(also[i], "|") != strings.Join(c.also[i], "|") {
				t.Errorf("%q: further set %d %q, want %q", c.pattern, i, also[i], c.also[i])
			}
		}
	}
}

// TestPrefilter_Regexp2DottedCapital: regexp2 lowercases the capital I with
// dot above to i, so a text holding it can match a literal foldRune would not
// find; the prefilter must let the pattern run.
func TestPrefilter_Regexp2DottedCapital(t *testing.T) {
	InitBacktracking()
	p := compileRegexCondition(`(?=\w)index`, OptIgnoreCase)
	if p.Lane != LaneRegexp2 || len(p.literals) == 0 {
		t.Fatalf("lane %s, literals %q: want a prefiltered regexp2 pattern", p.Lane, p.literals)
	}
	text := "İNDEX"
	ok, err := p.match(text)
	if err != nil || !ok {
		t.Fatalf("regexp2 match %t, %v: the premise no longer holds", ok, err)
	}
	if !prefilterPasses(p, foldForPrefilter(text)) {
		t.Error("the prefilter skipped a text regexp2 matches")
	}
	if prefilterPasses(p, foldForPrefilter("no such word here")) {
		t.Error("the prefilter let through a text without the literal")
	}
}

// TestToLowerASCIIIsEveryRune: the constant holds exactly the runes its
// definition describes, derived from the Unicode tables this build links.
func TestToLowerASCIIIsEveryRune(t *testing.T) {
	var b strings.Builder
	for r := rune(utf8.RuneSelf); r <= unicode.MaxRune; r++ {
		if l := unicode.ToLower(r); l < utf8.RuneSelf && foldRune(r) != foldRune(l) {
			b.WriteRune(foldRune(r))
		}
	}
	if b.String() != toLowerASCII {
		t.Fatalf("toLowerASCII is %+q, the Unicode tables give %+q", toLowerASCII, b.String())
	}
}

// TestScanCheckpoint_LargeCodeResultIsCovered: a code-sized tool result full
// of "command" and "args" keys scans to completion. ATR-2026-02300's
// lookaheads ran past regexp2's MatchTimeout on such text and marked every
// tool result of 20 KB or more unavailable.
func TestScanCheckpoint_LargeCodeResultIsCovered(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles the runtime corpus")
	}
	InitBacktracking()
	c, err := LoadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	e := New(c, Options{Workers: 4})
	unit := "func run(name string, args []string) error {\n\tcmd := exec.Command(name, args...)\n\tcfg := map[string]any{\"command\": name, \"args\": args, \"env\": map[string]string{\"PATH\": os.Getenv(\"PATH\")}}\n\t_ = cfg\n\treturn cmd.Run()\n}\n\n"
	text := strings.Repeat(unit, 200_000/len(unit)+1)
	scan := e.ScanCheckpointWithCoverage(WithBudget(context.Background(), NewBudget(30*time.Second)), CheckpointToolResult, "Read", []Block{{Field: "tool_response", Text: text}}, nil)
	for _, m := range scan.Matches {
		if m.Unavailable {
			t.Errorf("%s unavailable (%s) on a %d-byte code result", m.RuleID, m.Reason, len(text))
		}
	}
	if scan.Unavailable || scan.TimedOut {
		t.Errorf("scan unavailable %t, timed out %t: want a complete scan", scan.Unavailable, scan.TimedOut)
	}
}
