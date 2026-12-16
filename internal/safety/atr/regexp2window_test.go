package atr

import (
	"strings"
	"testing"
)

// regexp2Whole is the first match of p on the whole of s, in byte offsets:
// what the windowed search must reproduce.
func regexp2Whole(t *testing.T, p *Compiled, s string) (int, int) {
	t.Helper()
	m, err := p.bt.FindStringMatch(s)
	if err != nil {
		t.Fatal(err)
	}
	if m == nil {
		return -1, -1
	}
	start := runeToByte(s, m.Index)
	return start, start + len(m.String())
}

// windowFiller is n runes of text none of the test patterns match, with a
// two-byte rune so rune and byte offsets differ.
func windowFiller(n int) string {
	return string([]rune(strings.Repeat("ab cd é ", n/8+1))[:n])
}

// TestRegexp2Windows_MatchAcrossAnEdgeIsFound: a match that starts in one
// window and ends in the next, or looks behind into the previous one, is
// found at the offsets regexp2 gives on the whole text.
func TestRegexp2Windows_MatchAcrossAnEdgeIsFound(t *testing.T) {
	InitBacktracking()
	cases := []struct {
		name, pattern string
		needle        func(gap int) string
	}{
		{"lookbehind into the previous window", `(?<=marker[\s\S]{0,500})secret`,
			func(gap int) string { return "marker" + strings.Repeat(" ", min(gap, 490)) + "secret" }},
		{"lookahead into the next window", `open\b(?=[\s\S]{0,2000}close)`,
			func(gap int) string { return "open" + strings.Repeat(" ", max(gap, 1)) + "close" }},
		{"consumed text into the next window", `(?<!x)open[\s\S]{20,2000}close`,
			func(gap int) string { return "open" + strings.Repeat(" ", max(gap, 20)) + "close" }},
		{"backreference across the edge", `\b(\w{4,})\s+\1\b`,
			func(gap int) string { return " repeat" + strings.Repeat(" ", max(gap, 1)) + "repeat " }},
	}
	for _, tc := range cases {
		p := Compile(tc.pattern)
		if p.Lane != LaneRegexp2 {
			t.Fatalf("%s: lane %s, want regexp2 (%v)", tc.name, p.Lane, p.err)
		}
		for _, edge := range []int{regexp2Window, 2 * regexp2Window, 3 * regexp2Window} {
			for _, gap := range []int{0, 300, 1000, 1990} {
				needle := tc.needle(gap)
				n := len([]rune(needle))
				// The needle starts this many runes before the window edge.
				for _, before := range []int{1, n / 2, n - 1} {
					s := windowFiller(edge-before) + needle + windowFiller(4*regexp2Window)
					ws, we := p.index(s)
					rs, re := regexp2Whole(t, p, s)
					if rs < 0 {
						t.Fatalf("%s edge %d gap %d: no match on the whole text either", tc.name, edge, gap)
					}
					if ws != rs || we != re {
						t.Errorf("%s edge %d gap %d before %d: windowed [%d,%d), whole text [%d,%d)", tc.name, edge, gap, before, ws, we, rs, re)
					}
				}
			}
		}
	}
}

// TestRegexp2Windows_NoMatchFromTheSliceEnd: regexp2 reads a call's slice
// end as the end of the text. A match whose deciding rune lies at or just
// past that end (an end anchor, a negative lookahead, a trailing \b) is
// found or not exactly as on the whole text, with the same offsets.
func TestRegexp2Windows_NoMatchFromTheSliceEnd(t *testing.T) {
	InitBacktracking()
	hi := regexp2Window + regexp2Reach // the first call's slice end
	start := regexp2Window - 5         // the needle starts in the first window
	cases := []struct {
		name, pattern, needle string
		// deciding flips the verdict and harmless does not; the rune at
		// index lead of either sits at the slice end moved by d.
		deciding, harmless string
		lead               int
	}{
		{"end anchor after a long line", `(?<!x)foo[^\n]*$`, "foo", "\n", "z", 0},
		{"negative lookahead reading past the reach", `(?<!x)secret(?![\s\S]{0,4000}allowed)`, "secret", "allowed", "alloweX", 0},
		{"unbounded negative lookahead on one line", `"items"\s*:\s*[1-9]\d{2,}(?!.*"checked"\s*:\s*true)`, `"items": 500`, `"checked": true`, `"checked": nope`, 0},
		{"word boundary at the slice end", `(?<!x)start[\s\S]{0,4000}?word\b`, "start", "wordy", "word.", 4},
	}
	for _, tc := range cases {
		p := Compile(tc.pattern)
		if p.Lane != LaneRegexp2 {
			t.Fatalf("%s: lane %s, want regexp2 (%v)", tc.name, p.Lane, p.err)
		}
		for _, d := range []int{-1, 0, 1, 2} {
			for _, at := range []string{tc.deciding, tc.harmless} {
				gap := hi + d - tc.lead - start - len([]rune(tc.needle))
				// Nothing after the deciding rune decides the verdict again.
				s := windowFiller(start) + tc.needle + windowFiller(gap) + at + " end." + windowFiller(regexp2Window)
				ws, we := p.index(s)
				rs, re := regexp2Whole(t, p, s)
				if at == tc.deciding && rs >= 0 {
					t.Fatalf("%s, %q at slice end %+d: the whole text matches [%d,%d), want no match", tc.name, at, d, rs, re)
				}
				if at == tc.harmless && rs < 0 {
					t.Fatalf("%s, %q at slice end %+d: no match on the whole text", tc.name, at, d)
				}
				// A match that runs past the first slice is the documented
				// miss of a match longer than the reach, not a false positive.
				missed := ws < 0 && re > hi
				if (ws != rs || we != re) && !missed {
					t.Errorf("%s, %q at slice end %+d: windowed [%d,%d), whole text [%d,%d)", tc.name, at, d, ws, we, rs, re)
				}
			}
		}
	}
}

// TestLookaroundReach: how far a pattern's lookarounds read, the bound the
// windowed search checks a match's reads against.
func TestLookaroundReach(t *testing.T) {
	for _, tc := range []struct {
		pattern string
		want    int
	}{
		{`foo\b$`, 0},
		{`(?=abc)x`, 3},
		{`x(?![\s\S]{0,600}y)`, 601},
		{`(?<!\bthey\s)go`, 5},
		{`a(?!.*b)`, -1},
		{`a(?!\s+b)`, -1},
		{`(?=a(?!bc))`, -1}, // a nested lookaround reads as any text
		{`(x)(?=\1)`, -1},   // so does a backreference
	} {
		if got := lookaroundReach(tc.pattern, false); got != tc.want {
			t.Errorf("%q: reach %d, want %d", tc.pattern, got, tc.want)
		}
	}
}

// TestRegexp2Windows_CorpusMatchesAcrossAnEdge: every regexp2 pattern of the
// bundled corpus, on every true-positive text of its rule that it matches,
// finds the same match with that match straddling a window edge as regexp2
// finds on the whole text.
func TestRegexp2Windows_CorpusMatchesAcrossAnEdge(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles the corpus")
	}
	InitBacktracking()
	c := testCorpus(t)
	lanes, _ := loadLaneTable()
	checked := 0
	for _, r := range c.Rules {
		// Without MatchTimeout: a load-dependent timeout must not decide a row.
		cr := compileRuleOpts(r, lanes.optionsFor(r.ID), false, true)
		var patterns []*Compiled
		for _, cc := range cr.conds {
			patterns = append(patterns, cc.re)
			patterns = append(patterns, cc.patterns...)
		}
		for _, tc := range r.TestCases {
			if !tc.Expected {
				continue
			}
			ev := buildEventFromTestCase(tc.Case, r, false, "")
			for _, text := range ev.Fields {
				for _, p := range patterns {
					if p == nil || p.Lane != LaneRegexp2 {
						continue
					}
					m, err := p.bt.FindStringMatch(text)
					if err != nil || m == nil {
						continue
					}
					for _, into := range []int{1, m.Length/2 + 1, m.Length} {
						// The match starts into runes before a window edge.
						edge := regexp2Window * ((m.Index+into)/regexp2Window + 1)
						s := windowFiller(edge-m.Index-into) + text + windowFiller(regexp2Reach)
						ws, we := p.index(s)
						rs, re := regexp2Whole(t, p, s)
						if ws != rs || we != re {
							t.Errorf("%s %s %q: windowed [%d,%d), whole text [%d,%d)", r.ID, tc.ID, p.Source, ws, we, rs, re)
						}
						checked++
					}
				}
			}
		}
	}
	if checked < 300 {
		t.Fatalf("only %d placements checked: the corpus walk is wrong", checked)
	}
	t.Logf("%d placements checked", checked)
}

// TestRegexp2Windows_EveryMatchInOrder: stepping through matches window by
// window (as findResultEvidence does) visits the matches FindNextMatch
// visits on the whole text, in order, across many window edges.
func TestRegexp2Windows_EveryMatchInOrder(t *testing.T) {
	InitBacktracking()
	p := Compile(`(?<!x)\b(\w{4,})\s+\1\b`)
	if p.Lane != LaneRegexp2 {
		t.Fatalf("lane %s, want regexp2 (%v)", p.Lane, p.err)
	}
	var b strings.Builder
	for b.Len() < 8*regexp2Window {
		b.WriteString(windowFiller(661))
		// Spaces keep the filler's letters out of the repeated word.
		b.WriteString(" again    again ")
	}
	rs := []rune(b.String())

	var want [][2]int
	m, err := p.bt.FindRunesMatch(rs)
	for ; m != nil && err == nil; m, err = p.bt.FindNextMatch(m) {
		want = append(want, [2]int{m.Index, m.Index + m.Length})
	}
	if err != nil {
		t.Fatal(err)
	}
	var got [][2]int
	for from := 0; from <= len(rs); {
		start, end, why := p.nextRegexp2(rs, from, nil)
		if why != "" {
			t.Fatal(why)
		}
		if start < 0 {
			break
		}
		got = append(got, [2]int{start, end})
		from = end
		if end == start {
			from++
		}
	}
	if len(want) < 10 {
		t.Fatalf("only %d matches on the whole text: the test text is wrong", len(want))
	}
	if len(got) != len(want) {
		t.Fatalf("windowed search found %d matches, the whole text %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("match %d: windowed %v, whole text %v", i, got[i], want[i])
		}
	}
}
