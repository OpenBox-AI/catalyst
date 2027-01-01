package atr

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
)

// Engine lanes. A pattern compiles in exactly one: re2 when Go's regexp
// expresses it, else regexp2 (backtracking, time-bounded). never marks a
// pattern the TypeScript engine itself refuses (its ReDoS gate or a JavaScript
// syntax error), which never matches there and so never matches here; gap marks
// a valid JavaScript pattern neither Go engine compiles.
const (
	LaneRE2     = "re2"
	LaneRegexp2 = "regexp2"
	laneNever   = "never"
	laneGap     = "gap"
)

// Regexp2MatchTimeout bounds one backtracking call, which tries the match
// starts of one window (C-06): 50ms, stretched by regexp2TimeoutScale in a
// build with the race detector.
const Regexp2MatchTimeout = 50 * time.Millisecond * regexp2TimeoutScale

// Regexp2 windows, in runes. A backtracking call costs time in proportion to
// the text it is handed, so a 64 KiB chunk handed whole ran past
// MatchTimeout on patterns that are linear but slow (a lookaround tried at
// every position), and more often the slower the machine. A text is instead
// tried one window at a time: a call tries the match starts of
// regexp2Window runes and sees regexp2Reach runes of text on either side, so
// its work is bounded whatever the text's length and a timeout means a
// pattern that backtracks. Each call is charged to the request's Budget,
// which bounds the total.
//
// A match that starts in a window is found exactly as on the whole text when
// it ends, lookaheads and a trailing \b included, within regexp2Reach runes
// past the window, and looks behind at most regexp2Reach runes. The longest
// bounded reach in the bundled corpus is about 2,100 runes forward and 500
// behind. A longer match is found only when it starts early enough in its
// window to end within the reach, as a match longer than ChunkOverlap is
// found only when no chunk cut falls inside it.
//
// No match is found that the whole text does not have. A call reads its
// slice's edges as the text's, so an end anchor, a \b or a negative
// lookaround could hold at a cut edge and not on the text. A match is
// therefore kept only when everything it read lies inside the slice: the
// match itself, its lookarounds' reach either side (Compiled.reach), and one
// rune more for an anchor or a \b. Otherwise the slice is widened and the
// call tried again, to the whole text when a lookaround's reach is
// unbounded.
const (
	regexp2Window = 3 << 10
	regexp2Reach  = 3 << 10
)

// regexp2CheckPeriod is how often regexp2's shared clock ticks. It is a
// package global in regexp2 with no lock, so it is set once, before any
// compile.
const regexp2CheckPeriod = 10 * time.Millisecond

var (
	backtrackingOnce  sync.Once
	backtrackingInits int
)

// InitBacktracking sets regexp2's timeout check period once per process. The
// scanner and the atr CLI call it first; compile calls it too, so no regexp2
// pattern is ever compiled before the period is set.
func InitBacktracking() {
	backtrackingOnce.Do(func() {
		regexp2.SetTimeoutCheckPeriod(regexp2CheckPeriod)
		backtrackingInits++
	})
}

// Regexp2 option sets the harness chooses among, per rule, by oracle parity.
const (
	OptIgnoreCase           = regexp2.IgnoreCase
	OptIgnoreCaseECMAScript = regexp2.IgnoreCase | regexp2.ECMAScript
	OptIgnoreCaseUnicode    = regexp2.IgnoreCase | regexp2.Unicode
)

// OptionCandidates are tried in this order; a tie keeps the first.
var OptionCandidates = []regexp2.RegexOptions{OptIgnoreCase, OptIgnoreCaseECMAScript, OptIgnoreCaseUnicode}

// OptionsName renders an option set for the lane table.
func OptionsName(o regexp2.RegexOptions) string {
	var parts []string
	if o&regexp2.IgnoreCase != 0 {
		parts = append(parts, "IgnoreCase")
	}
	if o&regexp2.ECMAScript != 0 {
		parts = append(parts, "ECMAScript")
	}
	if o&regexp2.Unicode != 0 {
		parts = append(parts, "Unicode")
	}
	if len(parts) == 0 {
		return "None"
	}
	return strings.Join(parts, "|")
}

func parseOptions(s string) (regexp2.RegexOptions, error) {
	var o regexp2.RegexOptions
	if s == "" || s == "None" {
		return 0, nil
	}
	for _, p := range strings.Split(s, "|") {
		switch p {
		case "IgnoreCase":
			o |= regexp2.IgnoreCase
		case "ECMAScript":
			o |= regexp2.ECMAScript
		case "Unicode":
			o |= regexp2.Unicode
		default:
			return 0, fmt.Errorf("unknown regexp2 option %q", p)
		}
	}
	return o, nil
}

// Compiled is one pattern in its lane.
type Compiled struct {
	Lane   string
	Source string // the pattern as written in the rule
	re     *regexp.Regexp
	// reSrc and reOnce compile an RE2 pattern on first use (the synchronous
	// block-list engine, whose lanes the lane table already measured).
	reSrc  string
	reOnce sync.Once
	bt     *regexp2.Regexp
	// literals is the prefilter: the pattern can match a text only when one of
	// these (case-folded) occurs in it. Empty means always run.
	literals []string
	// alsoNeeds are further necessary conditions: for each set, one of its
	// literals must occur too (extraLiteralSets).
	alsoNeeds [][]string
	// reach is how far a regexp2 pattern's lookarounds read
	// (lookaroundReach; -1: unbounded): how much text past a window's match
	// decides it.
	reach int
	err   error // why the pattern is never or a gap
}

// errMatchTimeout is a regexp2 match that ran past its MatchTimeout.
var errMatchTimeout = errors.New("regexp2 match timeout")

// regexp2Call runs one regexp2 call and accepts its timeout only from a call
// that ran for the whole MatchTimeout. regexp2 checks a match's deadline
// against a shared clock that a background goroutine advances every
// regexp2CheckPeriod. On a loaded machine that goroutine can run late: a
// deadline taken from the lagging clock has already passed when the clock
// catches up, and a match that ran for under a millisecond reports a
// timeout. Such a call runs once more, on the clock that has just caught up.
// A second timeout stands, so a pattern that does run long still reads as
// unavailable.
func regexp2Call[T any](call func() (T, error)) (T, error) {
	start := time.Now()
	v, err := call()
	if err != nil && time.Since(start) < Regexp2MatchTimeout {
		v, err = call()
	}
	return v, err
}

// match tests the pattern against s (after the MAX_EVAL_LENGTH check the
// caller made). A regexp2 timeout returns errMatchTimeout, never a match.
func (c *Compiled) match(s string) (bool, error) {
	switch c.Lane {
	case LaneRE2:
		return c.regexp().MatchString(s), nil
	case LaneRegexp2:
		start, _, why := c.findRegexp2(s, nil)
		if why != "" {
			return false, errMatchTimeout
		}
		return start >= 0, nil
	}
	return false, nil
}

// index returns the byte offsets of the first match in s, or -1.
func (c *Compiled) index(s string) (int, int) {
	switch c.Lane {
	case LaneRE2:
		if loc := c.regexp().FindStringIndex(s); loc != nil {
			return loc[0], loc[1]
		}
	case LaneRegexp2:
		start, end, _ := c.findRegexp2(s, nil)
		return start, end
	}
	return -1, -1
}

// findRegexp2 returns the byte offsets of the first regexp2 match in s, -1
// for none, or the reason ("timeout" or "budget") it could not tell.
func (c *Compiled) findRegexp2(s string, budget *Budget) (int, int, string) {
	rs := []rune(s)
	start, end, why := c.nextRegexp2(rs, 0, budget)
	if start < 0 {
		return -1, -1, why
	}
	b := runeToByte(s, start)
	return b, b + runesByteLen(rs[start:end]), ""
}

// nextRegexp2 returns the rune offsets of the first regexp2 match in rs that
// starts at or after from, as FindRunesMatchStartingAt on the whole of rs
// finds it within the reach described at regexp2Window, trying one window
// per call. Each call is charged to budget (nil: none); a call that runs past
// MatchTimeout ends the search with "timeout", a spent budget with "budget".
func (c *Compiled) nextRegexp2(rs []rune, from int, budget *Budget) (int, int, string) {
	for a := from; ; {
		b := min(a+regexp2Window, len(rs))
		lo, hi := max(0, a-regexp2Reach), min(len(rs), b+regexp2Reach)
		for {
			if !budget.available() {
				return -1, -1, "budget"
			}
			started := time.Now()
			m, err := regexp2Call(func() (*regexp2.Match, error) { return c.bt.FindRunesMatchStartingAt(rs[lo:hi], a-lo) })
			if budget != nil {
				budget.spend(time.Since(started))
			}
			if err != nil {
				return -1, -1, "timeout"
			}
			if m == nil {
				break
			}
			s, e := lo+m.Index, lo+m.Index+m.Length
			if s >= b && hi < len(rs) {
				// A match that starts past the window saw less than the
				// reach after it: the next window tries that start again.
				break
			}
			if c.readsWithin(s, e, lo, hi, len(rs)) {
				return s, e, ""
			}
			lo, hi = c.widen(s, e, lo, hi, len(rs))
		}
		if hi == len(rs) {
			return -1, -1, ""
		}
		a = b
	}
}

// readsWithin reports whether every rune regexp2 read to match [s, e) lies
// inside the slice [lo, hi) of a text n runes long, where the slice's edges
// read as the text's: past a cut edge regexp2 sees the end of the text, so
// an end anchor, a word boundary or a negative lookahead there could hold
// on the slice and not on the text. The match reads [s, e); a lookaround
// tried in it reads at most c.reach runes either way (-1: unbounded); an
// anchor or a \b reads one rune more.
func (c *Compiled) readsWithin(s, e, lo, hi, n int) bool {
	if c.reach < 0 {
		return lo == 0 && hi == n
	}
	return (lo == 0 || s-c.reach-1 >= lo) && (hi == n || e+c.reach < hi)
}

// widen grows the slice [lo, hi) of an n-rune text so the reads of a match
// [s, e) fit: to what c.reach needs, and at least double, so a match that
// grows with its slice (a greedy run to the slice's end) takes few steps;
// to the whole text when the reach is unbounded.
func (c *Compiled) widen(s, e, lo, hi, n int) (int, int) {
	if c.reach < 0 {
		return 0, n
	}
	span := hi - lo
	if lo > 0 && s-c.reach-1 < lo {
		lo = max(0, min(s-c.reach-1, lo-span))
	}
	if hi < n && e+c.reach >= hi {
		hi = min(n, max(e+c.reach+1, hi+span))
	}
	return lo, hi
}

// runesByteLen is the length of rs encoded as a Go string, in bytes.
func runesByteLen(rs []rune) int {
	n := 0
	for _, r := range rs {
		n += utf8.RuneLen(r)
	}
	return n
}

// regexp returns the RE2 program, compiling a lazy pattern on first use. A
// lazy pattern was parsed when its lane was chosen, so the compile cannot
// fail; if it ever did, the pattern matches nothing.
func (c *Compiled) regexp() *regexp.Regexp {
	c.reOnce.Do(func() {
		if c.re == nil && c.reSrc != "" {
			re, err := regexp.Compile(c.reSrc)
			if err != nil {
				re = regexp.MustCompile(`[^\x{0}-\x{10FFFF}]`)
				c.err = err
			}
			c.re = re
		}
	})
	return c.re
}

func runeToByte(s string, runeIdx int) int {
	i := 0
	for b := range s {
		if i == runeIdx {
			return b
		}
		i++
	}
	return len(s)
}

// compileOptions controls one compile.
type compileOptions struct {
	unicode       bool // the u flag (needsUnicodeFlag)
	caseSensitive bool // opt-in case sensitivity
	regexp2Opts   regexp2.RegexOptions
	redosGate     bool // apply isReDoSSafe (safeCompile does; the sequence fallback does not)
	// lazyRE2 defers the RE2 compile to first use. The pattern is still
	// parsed at once, so one RE2 refuses takes the other lane as usual.
	lazyRE2 bool
	// noTimeout compiles regexp2 patterns without MatchTimeout: the oracle
	// replay scores pattern semantics, and the TypeScript engine has no
	// timeout, so a load-dependent timeout must not decide a parity row.
	noTimeout bool
}

// compilePattern compiles one JavaScript pattern source (already stripped of a
// leading flag group where the TypeScript engine strips one).
func compilePattern(source string, o compileOptions) *Compiled {
	c := &Compiled{Source: source}
	if o.redosGate && !isReDoSSafe(source) {
		c.Lane, c.err = laneNever, errors.New("rejected by the engine's ReDoS gate")
		return c
	}
	out, err := rewriteJS(source, o.unicode, dialectRE2)
	var jsErr *jsSyntaxError
	switch {
	case errors.As(err, &jsErr):
		c.Lane, c.err = laneNever, err
		return c
	case err == nil:
		prefix := "(?i)"
		if o.caseSensitive {
			prefix = ""
		}
		if o.lazyRE2 {
			// Parsing is the only step of a compile that can fail, so it
			// picks the lane here; the costly rest waits for first use.
			if _, perr := syntax.Parse(prefix+out, syntax.Perl); perr == nil {
				c.Lane, c.reSrc = LaneRE2, prefix+out
				c.literals = requiredLiterals(out)
				c.alsoNeeds = extraLiteralSets(out, c.literals, false)
				return c
			}
		} else if re, cerr := regexp.Compile(prefix + out); cerr == nil {
			c.Lane, c.re = LaneRE2, re
			c.literals = requiredLiterals(out)
			c.alsoNeeds = extraLiteralSets(out, c.literals, false)
			return c
		}
	}
	InitBacktracking()
	netOut, err := rewriteJS(source, o.unicode, dialectNET)
	if err != nil {
		if errors.As(err, &jsErr) {
			c.Lane, c.err = laneNever, err
		} else {
			c.Lane, c.err = laneGap, err
		}
		return c
	}
	opts := o.regexp2Opts
	if o.caseSensitive {
		opts &^= regexp2.IgnoreCase
	}
	bt, err := regexp2.Compile(netOut, opts)
	if err != nil {
		c.Lane, c.err = laneGap, err
		return c
	}
	if !o.noTimeout {
		bt.MatchTimeout = Regexp2MatchTimeout
	}
	c.Lane, c.bt = LaneRegexp2, bt
	c.literals, c.alsoNeeds = regexp2Literals(source, o.unicode)
	c.reach = lookaroundReach(source, o.unicode)
	return c
}

// compileRegexCondition mirrors compileRegexCondition in engine.ts:
// regexConditionSpec (strip the leading flag group, i plus u when needed),
// then safeCompile (the ReDoS gate, then RegExp).
func compileRegexCondition(value string, opts regexp2.RegexOptions) *Compiled {
	source := NormalizeRegex(value)
	return compilePattern(source, compileOptions{unicode: needsUnicodeFlag(source), regexp2Opts: opts, redosGate: true})
}

// Compile compiles one array-format regex condition value with the default
// regexp2 options.
func Compile(p string) *Compiled {
	return compileRegexCondition(p, OptIgnoreCase)
}

// escapeRegex mirrors escapeRegex in engine.ts.
func escapeRegex(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`.*+?^${}()|[]\`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

var (
	redosNested    = regexp.MustCompile(`\((?:\?:)?(?:\\[dDwWsS]|\[[^\]]*\]|\.|[A-Za-z0-9])[*+]\)[*+]`)
	redosWildcards = regexp.MustCompile(`(\.\*){3,}`)
)

// isReDoSSafe mirrors isReDoSSafe in engine.ts: the three structural shapes the
// engine refuses to compile. The second, /\(([^|)]+)\|\1\)[+*]/, needs a
// backreference, so it is checked by hand: at every "(" the longest run of
// non-'|' non-')' characters followed by '|', then the same run, then ')' and
// a quantifier, retrying shorter runs as the backtracking regex would.
func isReDoSSafe(source string) bool {
	if redosNested.MatchString(source) {
		return false
	}
	for i := 0; i < len(source); i++ {
		if source[i] != '(' {
			continue
		}
		end := i + 1
		for end < len(source) && source[end] != '|' && source[end] != ')' {
			end++
		}
		// group 1 is source[i+1:k] for k in (i+1, end]; the regex needs '|'
		// right after it, so only k == end with source[end] == '|' can work.
		if end < len(source) && source[end] == '|' && end > i+1 {
			a := source[i+1 : end]
			if rest := source[end+1:]; strings.HasPrefix(rest, a+")+") || strings.HasPrefix(rest, a+")*") {
				return false
			}
		}
	}
	return !redosWildcards.MatchString(source)
}

// laneEntry is one rule's row of the lane table.
type laneEntry struct {
	Lane         string `json:"lane"`
	Options      string `json:"options"`
	EngineGap    bool   `json:"engine_gap"`
	Promotable   bool   `json:"promotable"`
	SyncEligible bool   `json:"sync_eligible"`
}

// LaneTable is lanes_<tag>.json: per rule, the measured lane, the regexp2
// options chosen by oracle parity, and the flags derived from parity.
type LaneTable struct {
	Tag   string               `json:"tag"`
	Rules map[string]laneEntry `json:"rules"`
}

//go:embed lanes_v4.3.1.json
var embeddedLanes []byte

var (
	laneTableOnce sync.Once
	laneTableVal  *LaneTable
	laneTableErr  error
)

func loadLaneTable() (*LaneTable, error) {
	laneTableOnce.Do(func() {
		var t LaneTable
		if err := json.Unmarshal(embeddedLanes, &t); err != nil {
			laneTableErr = fmt.Errorf("atr: lane table: %w", err)
			return
		}
		laneTableVal = &t
	})
	return laneTableVal, laneTableErr
}

// apply attaches the measured flags to the corpus rules.
func (t *LaneTable) apply(c *Corpus) {
	for _, r := range c.Rules {
		if e, ok := t.Rules[r.ID]; ok {
			r.Lane, r.EngineGap, r.SyncEligible = e.Lane, e.EngineGap, e.SyncEligible
		}
	}
}

// optionsFor returns the regexp2 options the table names for a rule, or the
// default.
func (t *LaneTable) optionsFor(id string) regexp2.RegexOptions {
	if t == nil {
		return OptIgnoreCase
	}
	if e, ok := t.Rules[id]; ok && e.Options != "" {
		if o, err := parseOptions(e.Options); err == nil {
			return o
		}
	}
	return OptIgnoreCase
}

// Marshal renders the table deterministically.
func (t *LaneTable) Marshal() ([]byte, error) {
	ids := make([]string, 0, len(t.Rules))
	for id := range t.Rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var b strings.Builder
	fmt.Fprintf(&b, "{\n  \"tag\": %q,\n  \"rules\": {\n", t.Tag)
	for i, id := range ids {
		row, err := json.Marshal(t.Rules[id])
		if err != nil {
			return nil, err
		}
		sep := ","
		if i == len(ids)-1 {
			sep = ""
		}
		fmt.Fprintf(&b, "    %q: %s%s\n", id, row, sep)
	}
	b.WriteString("  }\n}\n")
	return []byte(b.String()), nil
}

// ruleLane is a rule's lane from its compiled patterns: regexp2 when any
// pattern needs the backtracking engine, else re2.
func ruleLane(patterns []*Compiled) (lane string, gap bool) {
	lane = LaneRE2
	for _, p := range patterns {
		switch p.Lane {
		case LaneRegexp2:
			lane = LaneRegexp2
		case laneGap:
			gap = true
		}
	}
	return lane, gap
}
