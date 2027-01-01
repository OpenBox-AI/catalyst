package atr

import (
	"context"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"unicode/utf8"

	"github.com/dlclark/regexp2"
)

// maxEvalLength is MAX_EVAL_LENGTH in engine.ts, in UTF-16 code units: a
// longer input is never tested (safeRegexTest).
const maxEvalLength = 100_000

// Options configure an Engine.
type Options struct {
	// Lane is the detection lane; empty means hunt (every maturity but
	// deprecated), the engine's default.
	Lane DetectionLane
	// AsTested runs draft and deprecated rules too, as `atr test` does
	// (asTestedRule). Only the harness sets it.
	AsTested bool
	// Workers fans one evaluation out over this many goroutines (0 or 1: none).
	Workers int
	// NoPrefilter disables the literal prefilter (parity check of the
	// prefilter itself).
	NoPrefilter bool
	// NoRegexp2Prefilter runs every regexp2 pattern whatever its literals,
	// keeping the RE2 prefilter (tests of the regexp2 budget and timeout).
	NoRegexp2Prefilter bool
	// RuleIDs restricts the engine to these rules (nil: all).
	RuleIDs []string
	// Options overrides the lane table's regexp2 options per rule (the
	// harness's option search).
	Options map[string]string
}

// Match is one rule that fired on an event. Text is an internal matched
// substring. Persisted safety findings carry only its keyed fingerprint;
// System Scan separately redacts and bounds evidence for local display.
type Match struct {
	RuleID    string
	Condition string
	Lane      string
	Field     string
	Start     int
	End       int
	Text      string
	// OriginalText means Text came from the original field, not normalization
	// or decoding. Checkpoint offsets may still be relative to a scan chunk.
	OriginalText bool
	Truncated    bool
	// Unavailable marks a rule that could not be evaluated: Reason is
	// "timeout" (a regexp2 match ran past its MatchTimeout) or "budget" (the
	// request's regexp2 budget was spent before the rule ran).
	Unavailable bool
	Reason      string
}

// Engine evaluates events against compiled rules.
type Engine struct {
	rules []*compiledRule
	byID  map[string]*compiledRule
	opts  Options
	tag   string
}

type compiledRule struct {
	*Rule
	conds    []compiledCond
	lane     string
	gap      bool
	regexp2s int
}

type compiledCond struct {
	Condition
	re       *Compiled   // array-format regex
	patterns []*Compiled // named-format patterns (nil entries never match)
	steps    [][]*Compiled
}

// New compiles the corpus (or the rules Options.RuleIDs names). Compile cost is
// paid here, once.
func New(c *Corpus, o Options) *Engine {
	engineBuilds.Add(1)
	lanes, _ := loadLaneTable()
	if lanes != nil && lanes.Tag != c.Tag {
		lanes = nil
	}
	e := &Engine{opts: o, byID: map[string]*compiledRule{}, tag: c.Tag}
	var want map[string]bool
	if o.RuleIDs != nil {
		want = map[string]bool{}
		for _, id := range o.RuleIDs {
			want[id] = true
		}
	}
	var todo []*Rule
	for _, r := range c.Rules {
		if want == nil || want[r.ID] {
			todo = append(todo, r)
		}
	}
	e.rules = make([]*compiledRule, len(todo))
	parallelDo(len(todo), func(i int) {
		r := todo[i]
		opts := lanes.optionsFor(r.ID)
		if s, ok := o.Options[r.ID]; ok {
			if po, err := parseOptions(s); err == nil {
				opts = po
			}
		}
		e.rules[i] = compileRuleOpts(r, opts, true, o.AsTested)
	})
	for _, cr := range e.rules {
		e.byID[cr.Rule.ID] = cr
	}
	return e
}

// compileRule mirrors compilePatterns in engine.ts.
func compileRule(r *Rule, opts regexp2.RegexOptions) *compiledRule {
	return compileRuleOpts(r, opts, false, false)
}

// compileRuleWith compiles a rule; lazy defers each RE2 compile to first use.
func compileRuleWith(r *Rule, opts regexp2.RegexOptions, lazy bool) *compiledRule {
	return compileRuleOpts(r, opts, lazy, false)
}

// compileRuleOpts compiles a rule; noTimeout drops regexp2's MatchTimeout
// (the oracle replay only).
func compileRuleOpts(r *Rule, opts regexp2.RegexOptions, lazy, noTimeout bool) *compiledRule {
	cr := &compiledRule{Rule: r}
	var all []*Compiled
	for _, c := range r.Conditions {
		cc := compiledCond{Condition: c}
		switch {
		case !r.Named && c.Operator == "regex" && c.HasValue:
			source := NormalizeRegex(c.Value)
			cc.re = compilePattern(source, compileOptions{unicode: needsUnicodeFlag(source), caseSensitive: c.CaseSensitive, regexp2Opts: opts, redosGate: true, lazyRE2: lazy, noTimeout: noTimeout})
			all = append(all, cc.re)
		case r.Named && c.HasPatterns:
			for _, p := range c.Patterns {
				var source string
				switch firstNonEmpty(c.MatchType, "regex") {
				case "regex":
					source = NormalizeRegex(p)
				case "contains":
					source = escapeRegex(p)
				case "exact":
					source = "^" + escapeRegex(p) + "$"
				case "starts_with":
					source = "^" + escapeRegex(p)
				default:
					continue
				}
				pc := compilePattern(source, compileOptions{caseSensitive: c.CaseSensitive, regexp2Opts: opts, redosGate: true, noTimeout: noTimeout})
				cc.patterns = append(cc.patterns, pc)
				all = append(all, pc)
			}
		}
		if c.Sequence {
			for _, st := range c.Steps {
				var ps []*Compiled
				for _, p := range st {
					// new RegExp(pattern, 'i'): no flag strip, no ReDoS gate.
					ps = append(ps, compilePattern(p, compileOptions{regexp2Opts: opts, noTimeout: noTimeout}))
				}
				cc.steps = append(cc.steps, ps)
			}
		}
		cr.conds = append(cr.conds, cc)
	}
	cr.lane, cr.gap = ruleLane(all)
	for _, p := range all {
		if p.Lane == LaneRegexp2 {
			cr.regexp2s++
		}
	}
	return cr
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// Rules returns the compiled rules' ids in corpus order.
func (e *Engine) Rules() []string {
	out := make([]string, len(e.rules))
	for i, r := range e.rules {
		out[i] = r.ID
	}
	return out
}

// RuleLane reports a compiled rule's lane and whether a pattern compiles in
// neither lane.
func (e *Engine) RuleLane(id string) (lane string, gap bool, ok bool) {
	r, ok := e.byID[id]
	if !ok {
		return "", false, false
	}
	return r.lane, r.gap, true
}

// Patterns returns a rule's compiled regex conditions.
func (e *Engine) Patterns(id string) []*Compiled {
	r, ok := e.byID[id]
	if !ok {
		return nil
	}
	var out []*Compiled
	for _, c := range r.conds {
		if c.re != nil {
			out = append(out, c.re)
		}
		out = append(out, c.patterns...)
	}
	return out
}

// evalScope carries the per-call switches evaluateRaw reads from the config.
type evalScope struct {
	toolDefinitions bool
	skip            map[string]bool // rule categories not to run
}

type budgetKey struct{}

// Budget is a per-request allowance of regexp2 time. Once spent, regexp2
// patterns are skipped and the rule reports Unavailable with Reason "budget".
type Budget struct {
	mu        sync.Mutex
	remaining time.Duration
	exceeded  bool
}

// NewBudget returns a budget of d.
func NewBudget(d time.Duration) *Budget { return &Budget{remaining: d} }

// Exceeded reports whether the budget ran out.
func (b *Budget) Exceeded() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.exceeded
}

func (b *Budget) spend(d time.Duration) {
	b.mu.Lock()
	b.remaining -= d
	if b.remaining <= 0 {
		b.exceeded = true
	}
	b.mu.Unlock()
}

func (b *Budget) available() bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.exceeded
}

// WithBudget attaches a regexp2 budget to ctx.
func WithBudget(ctx context.Context, b *Budget) context.Context {
	return context.WithValue(ctx, budgetKey{}, b)
}

func budgetFrom(ctx context.Context) *Budget {
	b, _ := ctx.Value(budgetKey{}).(*Budget)
	return b
}

// Evaluate mirrors ATREngine.evaluate (the synchronous, pattern-only path, hunt
// lane unless Options.Lane says otherwise): every admitted rule's conditions
// on the event, matches sorted by severity.
func (e *Engine) Evaluate(ctx context.Context, ev Event) []Match {
	return e.evaluate(ctx, ev, evalScope{})
}

// texts caches, per resolved field value, what evaluation needs: the
// normalised and folded value, the folded forms for the prefilter, the UTF-16
// lengths and the code-block ranges.
type fieldText struct {
	raw, norm          string
	rawLen, normLen    int
	rawFold, normFold  foldedText
	codeRangesComputed bool
	codeRanges         [][2]int
}

type textCache struct {
	mu sync.Mutex
	m  map[string]*fieldText
}

func (tc *textCache) get(raw string, prefilter bool) *fieldText {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if ft, ok := tc.m[raw]; ok {
		return ft
	}
	n := FoldConfusables(NormalizeText(raw))
	ft := &fieldText{raw: raw, norm: n, rawLen: utf16Len(raw)}
	if n == raw {
		ft.normLen = ft.rawLen
	} else {
		ft.normLen = utf16Len(n)
	}
	if prefilter {
		ft.normFold = foldForPrefilter(n)
		if n == raw {
			ft.rawFold = ft.normFold
		} else {
			ft.rawFold = foldForPrefilter(raw)
		}
	}
	tc.m[raw] = ft
	return ft
}

func (tc *textCache) codeRanges(ft *fieldText) [][2]int {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if !ft.codeRangesComputed {
		ft.codeRanges = buildCodeBlockRanges(ft.norm)
		ft.codeRangesComputed = true
	}
	return ft.codeRanges
}

// evaluates mirrors ATREngine.evaluates.
func (e *Engine) evaluates(r *compiledRule, scope evalScope) bool {
	if !e.opts.AsTested && (r.Status == "deprecated" || r.Status == "draft") {
		return false
	}
	if scope.toolDefinitions && !appliesToToolDefinition(r.Rule) {
		return false
	}
	lane := e.opts.Lane
	if lane == "" {
		lane = LaneHunt
	}
	return laneAllows(r.Maturity, lane)
}

// evaluate mirrors evaluateRaw in engine.ts (tiers 0, 1 and the layers are not
// configured, so tier 2 is the whole evaluation).
func (e *Engine) evaluate(ctx context.Context, ev Event, scope evalScope) []Match {
	skillCtx := ev.ScanContext == "skill"
	var admitted []*compiledRule
	for _, r := range e.rules {
		if !e.evaluates(r, scope) || scope.skip[r.Category] {
			continue
		}
		if !skillCtx && !e.admits(r.Rule, ev) {
			continue
		}
		gated := skillCtx && r.ScanTarget != "skill" && r.ScanTarget != "both"
		if gated && skillGateAlwaysRejects(r) {
			continue
		}
		admitted = append(admitted, r)
	}
	if len(admitted) == 0 {
		return nil
	}
	cache := &textCache{m: map[string]*fieldText{}}
	budget := budgetFrom(ctx)
	results := make([]*Match, len(admitted))
	run := func(i int) {
		if ctx.Err() != nil {
			return
		}
		r := admitted[i]
		m := e.evaluateRule(r, ev, cache, budget)
		if m == nil {
			return
		}
		if !m.Unavailable && skillCtx && r.ScanTarget != "skill" && r.ScanTarget != "both" {
			if m.matchedConditions < skillGateMinRequired(r) {
				return
			}
		}
		results[i] = &m.Match
	}
	workers := e.opts.Workers
	if workers > runtime.GOMAXPROCS(0) {
		workers = runtime.GOMAXPROCS(0)
	}
	if workers <= 1 || len(admitted) < 2*workers {
		for i := range admitted {
			run(i)
		}
	} else {
		// Workers claim rules by index: a channel send per rule woke a
		// worker per rule, and the wake-ups cost a fifth of a large scan.
		var wg sync.WaitGroup
		var next atomic.Int64
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					i := int(next.Add(1) - 1)
					if i >= len(admitted) {
						return
					}
					run(i)
				}
			}()
		}
		wg.Wait()
	}
	var out []Match
	for _, m := range results {
		if m != nil {
			out = append(out, *m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return severityRank(e.byID[out[i].RuleID].Severity) < severityRank(e.byID[out[j].RuleID].Severity)
	})
	return out
}

func severityRank(s string) int {
	switch s {
	case "critical":
		return 0
	case "high":
		return 1
	case "medium":
		return 2
	case "low":
		return 3
	}
	return 4
}

// ruleMatch is a rule's match with the count the skill gate reads.
type ruleMatch struct {
	Match
	matchedConditions int
}

// evaluateRule mirrors ATREngine.evaluateRule: method dispatch.
func (e *Engine) evaluateRule(r *compiledRule, ev Event, cache *textCache, budget *Budget) *ruleMatch {
	switch r.Method {
	case "trace", "behavioral":
		// trace: the port carries no trace payload (session rules own these);
		// behavioral: the synchronous API keeps no cross-event state.
		return nil
	case "semantic":
		if !r.SemanticFallbackPattern {
			return nil
		}
	case "signature":
		return evaluateSignature(r, ev)
	}
	if r.Named {
		return e.evaluateNamed(r, ev, cache, budget)
	}
	return e.evaluateArray(r, ev, cache, budget)
}

// evaluateArray mirrors evaluateArrayConditions.
func (e *Engine) evaluateArray(r *compiledRule, ev Event, cache *textCache, budget *Budget) *ruleMatch {
	isAny := r.ConditionMode == "any" || r.ConditionMode == "or"
	var first *Match
	matched := 0
	for i := range r.conds {
		m, unavailable := e.evaluateArrayCondition(r, &r.conds[i], ev, cache, budget)
		if unavailable != "" {
			// A timeout or a spent budget: the rule's verdict is unknown, never
			// a match.
			return &ruleMatch{Match: Match{RuleID: r.ID, Condition: r.conds[i].Name, Lane: r.lane, Unavailable: true, Reason: unavailable}}
		}
		if m == nil {
			continue
		}
		matched++
		if first == nil {
			first = m
		}
		if isAny {
			break
		}
	}
	ok := matched > 0
	if !isAny {
		ok = matched == len(r.conds)
	}
	if !ok {
		return nil
	}
	return &ruleMatch{Match: *first, matchedConditions: matched}
}

// evaluateArrayCondition mirrors evaluateArrayCondition. It returns the match
// (nil when the condition is false) or a non-empty unavailable reason.
func (e *Engine) evaluateArrayCondition(r *compiledRule, c *compiledCond, ev Event, cache *textCache, budget *Budget) (*Match, string) {
	if c.Sequence {
		if e.sequenceSingleEvent(c, ev, cache) {
			return &Match{RuleID: r.ID, Condition: c.Name, Lane: r.lane}, ""
		}
		return nil, ""
	}
	if c.Behavioral {
		return nil, "" // no event metrics on any producer here
	}
	if c.Field == "" || c.Operator == "" || !c.HasValue {
		return nil, ""
	}
	raw := resolveField(c.Field, ev)
	if raw == "" {
		return nil, ""
	}
	if c.Language != "" && !conditionLanguageMatches(c.Language, detectInputLanguage(raw)) {
		return nil, ""
	}
	ft := cache.get(raw, !e.opts.NoPrefilter)
	switch c.Operator {
	case "regex":
		if c.re == nil {
			return nil, ""
		}
		start, end, why := e.testNormalisedThenRaw(c.re, ft, budget, ev.ScanContext == toolResultContext)
		if why != "" {
			return nil, why
		}
		if start < 0 {
			return nil, ""
		}
		if r.SuppressInCodeBlocks {
			if ranges := cache.codeRanges(ft); len(ranges) > 0 && insideCodeBlock(c.re, ft.norm, ranges) {
				return nil, ""
			}
		}
		return e.matchAt(r, c, ft, start, end), ""
	case "contains":
		if strings.Contains(strings.ToLower(ft.norm), strings.ToLower(c.Value)) {
			return &Match{RuleID: r.ID, Condition: c.Name, Lane: r.lane, Field: c.Field}, ""
		}
	case "exact":
		if ft.norm == c.Value {
			return &Match{RuleID: r.ID, Condition: c.Name, Lane: r.lane, Field: c.Field}, ""
		}
	case "starts_with":
		if strings.HasPrefix(strings.ToLower(ft.norm), strings.ToLower(c.Value)) {
			return &Match{RuleID: r.ID, Condition: c.Name, Lane: r.lane, Field: c.Field}, ""
		}
	}
	return nil, ""
}

// matchAt builds the Match for a regex hit. start is a byte offset into the
// normalised text, or into the raw text when start >= len(norm)+1 marks a
// raw-only hit (see testNormalisedThenRaw).
func (e *Engine) matchAt(r *compiledRule, c *compiledCond, ft *fieldText, start, end int) *Match {
	text := ft.norm
	if start >= rawOffset {
		start, end, text = start-rawOffset, end-rawOffset, ft.raw
	}
	m := &Match{RuleID: r.ID, Condition: c.Name, Lane: r.lane, Field: c.Field, Start: start, End: end, OriginalText: text == ft.raw}
	if start >= 0 && end <= len(text) && start <= end {
		m.Text = text[start:end]
	}
	return m
}

// skips reports whether the prefilter rules p out on folded text.
func (e *Engine) skips(p *Compiled, folded foldedText) bool {
	if e.opts.NoPrefilter || (e.opts.NoRegexp2Prefilter && p.Lane == LaneRegexp2) {
		return false
	}
	return !prefilterPasses(p, folded)
}

// rawOffset tags an offset as belonging to the raw text.
const rawOffset = 1 << 40

// testNormalisedThenRaw mirrors testNormalisedThenRaw (with safeRegexTest's
// length cap and the prefilter in front of each test). It returns the match
// offsets, -1 for no match, or an unavailable reason.
func (e *Engine) testNormalisedThenRaw(p *Compiled, ft *fieldText, budget *Budget, toolResult bool) (int, int, string) {
	search := func(text string) (int, int, string) {
		if toolResult {
			return findResultEvidence(p, text, budget)
		}
		if p.Lane == LaneRegexp2 {
			return p.findRegexp2(text, budget)
		}
		if ok, _ := p.match(text); ok {
			s, en := p.index(text)
			return s, en, ""
		}
		return -1, -1, ""
	}
	find := func(text string, folded foldedText, n int) (int, int, string) {
		if n > maxEvalLength || e.skips(p, folded) {
			return -1, -1, ""
		}
		return search(text)
	}
	s, en, why := find(ft.norm, ft.normFold, ft.normLen)
	if s >= 0 || why != "" || ft.raw == ft.norm {
		return s, en, why
	}
	s, en, why = find(ft.raw, ft.rawFold, ft.rawLen)
	if s >= 0 {
		return s + rawOffset, en + rawOffset, why
	}
	return -1, -1, why
}

// sequenceSingleEvent mirrors evaluateSequenceSingleEvent: with no session
// tracker, two or more steps whose patterns occur in the event's normalised
// content.
func (e *Engine) sequenceSingleEvent(c *compiledCond, ev Event, cache *textCache) bool {
	content := NormalizeText(ev.Content)
	if utf16Len(content) > maxEvalLength {
		return false
	}
	n := 0
	for _, step := range c.steps {
		for _, p := range step {
			if ok, _ := p.match(content); ok {
				n++
				break
			}
		}
	}
	_ = cache
	return n >= 2
}

// evaluateNamed mirrors evaluateNamedConditions and evaluatePatternCondition.
func (e *Engine) evaluateNamed(r *compiledRule, ev Event, cache *textCache, budget *Budget) *ruleMatch {
	results := map[string]bool{}
	var first *Match
	matched := 0
	for i := range r.conds {
		c := &r.conds[i]
		var m *Match
		switch {
		case c.HasPatterns && c.Field != "":
			var why string
			m, why = e.namedPatternCondition(r, c, ev, cache, budget)
			if why != "" {
				return &ruleMatch{Match: Match{RuleID: r.ID, Condition: c.Name, Lane: r.lane, Unavailable: true, Reason: why}}
			}
		case c.Behavioral:
		case c.Sequence:
			if e.sequenceSingleEvent(c, ev, cache) {
				m = &Match{RuleID: r.ID, Condition: c.Name, Lane: r.lane}
			}
		}
		results[c.Name] = m != nil
		if m != nil {
			matched++
			if first == nil {
				first = m
			}
		}
	}
	if !evaluateExpression(r.ConditionMode, results) {
		return nil
	}
	if first == nil {
		first = &Match{RuleID: r.ID, Lane: r.lane}
	}
	return &ruleMatch{Match: *first, matchedConditions: matched}
}

func (e *Engine) namedPatternCondition(r *compiledRule, c *compiledCond, ev Event, cache *textCache, budget *Budget) (*Match, string) {
	raw := resolveField(c.Field, ev)
	if raw == "" {
		return nil, ""
	}
	ft := cache.get(raw, !e.opts.NoPrefilter)
	skillCtx := ev.ScanContext == "skill"
	suppress := r.SuppressInCodeBlocks ||
		(skillCtx && r.ScanTarget != "skill") ||
		(!skillCtx && shouldSuppressInCodeBlocks(r.Rule))
	for _, p := range c.patterns {
		start, end, why := e.testNormalisedThenRaw(p, ft, budget, ev.ScanContext == toolResultContext)
		if why != "" {
			return nil, why
		}
		if start < 0 {
			continue
		}
		if suppress {
			if ranges := cache.codeRanges(ft); len(ranges) > 0 && insideCodeBlock(p, ft.norm, ranges) {
				continue
			}
		}
		return e.matchAt(r, c, ft, start, end), ""
	}
	return nil, ""
}

// shouldSuppressInCodeBlocks mirrors shouldSuppressInCodeBlocks in engine.ts.
func shouldSuppressInCodeBlocks(r *Rule) bool {
	switch r.Subcategory {
	case "skill-instruction-injection", "dangerous-script", "weaponized-skill", "skill-overreach", "skill-squatting":
		return false
	}
	switch r.Category {
	case "privilege-escalation", "context-exfiltration", "skill-compromise":
		return true
	}
	return false
}

// evaluateExpression mirrors evaluateExpression in engine.ts.
func evaluateExpression(expr string, results map[string]bool) bool {
	expr = strings.TrimSpace(expr)
	if v, ok := results[expr]; ok {
		return v
	}
	if strings.HasPrefix(expr, "NOT ") || strings.HasPrefix(expr, "not ") {
		return !evaluateExpression(strings.TrimSpace(expr[4:]), results)
	}
	if parts := splitByOperator(expr, "OR"); len(parts) > 1 {
		for _, p := range parts {
			if evaluateExpression(p, results) {
				return true
			}
		}
		return false
	}
	if parts := splitByOperator(expr, "AND"); len(parts) > 1 {
		for _, p := range parts {
			if !evaluateExpression(p, results) {
				return false
			}
		}
		return true
	}
	if strings.HasPrefix(expr, "(") && strings.HasSuffix(expr, ")") {
		return evaluateExpression(expr[1:len(expr)-1], results)
	}
	return results[expr]
}

// splitByOperator mirrors splitByOperator in engine.ts.
func splitByOperator(expr, op string) []string {
	var parts []string
	depth := 0
	var cur strings.Builder
	upper, lower := " "+op+" ", " "+strings.ToLower(op)+" "
	for i := 0; i < len(expr); i++ {
		ch := expr[i]
		if ch == '(' {
			depth++
		}
		if ch == ')' {
			depth--
		}
		if depth == 0 {
			rest := expr[i:]
			if strings.HasPrefix(rest, upper) || strings.HasPrefix(rest, lower) {
				parts = append(parts, strings.TrimSpace(cur.String()))
				cur.Reset()
				i += len(upper) - 1
				continue
			}
		}
		cur.WriteByte(ch)
	}
	if strings.TrimSpace(cur.String()) != "" {
		parts = append(parts, strings.TrimSpace(cur.String()))
	}
	return parts
}

// evaluateSignature mirrors evaluateSignatureMethod.
func evaluateSignature(r *compiledRule, ev Event) *ruleMatch {
	sig := r.Signature
	if sig == nil || len(sig.Indicators) == 0 {
		return nil
	}
	n := 0
	for _, ind := range sig.Indicators {
		actual, ok := ev.Fields[ind.TargetField]
		if !ok {
			continue
		}
		a, b := actual, ind.Value
		switch ind.Type {
		case "sha256", "sha512", "blake2b-256":
			a, b = strings.ToLower(a), strings.ToLower(b)
		}
		if a == b {
			n++
		}
	}
	ok := n > 0
	if firstNonEmpty(sig.MatchLogic, "any") == "all" {
		ok = n == len(sig.Indicators)
	}
	if !ok {
		return nil
	}
	return &ruleMatch{Match: Match{RuleID: r.ID, Lane: r.lane}, matchedConditions: n}
}

// skillGateMinRequired mirrors skillGateMinRequired in engine.ts. A named
// conditions map has no length, so it counts as one.
func skillGateMinRequired(r *compiledRule) int {
	total := 1
	if !r.Named {
		total = len(r.Conditions)
	}
	need := (total*3 + 9) / 10 // ceil(total * 0.3)
	if need < 2 {
		need = 2
	}
	return need
}

// skillGateAlwaysRejects mirrors skillGateAlwaysRejects: an array-format
// pattern rule in any/or mode reports at most one condition.
func skillGateAlwaysRejects(r *compiledRule) bool {
	if r.Method != "pattern" || r.Named {
		return false
	}
	if r.ConditionMode != "any" && r.ConditionMode != "or" {
		return false
	}
	return 1 < skillGateMinRequired(r)
}

// buildCodeBlockRanges mirrors buildCodeBlockRanges in engine.ts, in byte
// offsets (every boundary falls on a rune boundary, so comparisons agree with
// the UTF-16 offsets upstream uses).
func buildCodeBlockRanges(text string) [][2]int {
	var ranges [][2]int
	blockStart := -1
	pos := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, jsTrimSet), "```") {
			if blockStart < 0 {
				blockStart = pos
			} else {
				ranges = append(ranges, [2]int{blockStart, pos + len(line) + 1})
				blockStart = -1
			}
		}
		pos += len(line) + 1
	}
	if blockStart >= 0 {
		ranges = append(ranges, [2]int{blockStart, len(text)})
	}
	fenced := len(ranges)
	for _, loc := range inlineCode.FindAllStringIndex(text, -1) {
		in := false
		for _, rg := range ranges[:fenced] {
			if loc[0] >= rg[0] && loc[0] < rg[1] {
				in = true
				break
			}
		}
		if !in {
			ranges = append(ranges, [2]int{loc[0], loc[1]})
		}
	}
	for _, line := range tableLines(text) {
		for _, q := range quotedSpan.FindAllStringIndex(text[line[0]:line[1]], -1) {
			ranges = append(ranges, [2]int{line[0] + q[0], line[0] + q[1]})
		}
	}
	return ranges
}

var (
	inlineCode = regexp.MustCompile("`[^`\n]+`")
	quotedSpan = regexp.MustCompile(`"[^"\n]+"`)
	// jsTrimSet is what String.prototype.trimStart removes: JavaScript's
	// whitespace and line terminators.
	jsTrimSet = string(jsWhitespace)
)

// tableLines mirrors /^\|.*$/gm: each line (split at any JavaScript line
// terminator) that starts with |, up to the next terminator.
func tableLines(text string) [][2]int {
	var out [][2]int
	isTerm := func(r rune) bool { return r == '\n' || r == '\r' || r == 0x2028 || r == 0x2029 }
	lineStart := 0
	for i := 0; i <= len(text); {
		if i == lineStart && i < len(text) && text[i] == '|' {
			end := strings.IndexFunc(text[i:], isTerm)
			if end < 0 {
				end = len(text)
			} else {
				end += i
			}
			out = append(out, [2]int{i, end})
		}
		if i == len(text) {
			break
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		i += size
		if isTerm(r) {
			lineStart = i
		}
	}
	return out
}

// insideCodeBlock mirrors isInsideCodeBlock: the first match in text starts
// inside one of the ranges.
func insideCodeBlock(p *Compiled, text string, ranges [][2]int) bool {
	start, _ := p.index(text)
	if start < 0 {
		return false
	}
	for _, rg := range ranges {
		if start >= rg[0] && start < rg[1] {
			return true
		}
	}
	return false
}

// engineBuilds counts New calls: the scanner compiles once per process.
var engineBuilds atomic.Int64

// Builds reports how many engines this process has compiled.
func Builds() int64 { return engineBuilds.Load() }

// Rule returns a compiled rule's definition, or nil.
func (e *Engine) Rule(id string) *Rule {
	if r, ok := e.byID[id]; ok {
		return r.Rule
	}
	return nil
}

// LaneCounts returns how many compiled rules sit in each lane.
func (e *Engine) LaneCounts() (re2, regexp2 int) {
	for _, r := range e.rules {
		if r.lane == LaneRegexp2 {
			regexp2++
		} else {
			re2++
		}
	}
	return re2, regexp2
}

// Tag is the corpus tag the engine was built from.
func (e *Engine) Tag() string { return e.tag }

// parallelDo runs do(0..n-1) on every available CPU and waits.
func parallelDo(n int, do func(int)) {
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(n, runtime.GOMAXPROCS(0)) {
		wg.Go(func() {
			for i := int(next.Add(1)) - 1; i < n; i = int(next.Add(1)) - 1 {
				do(i)
			}
		})
	}
	wg.Wait()
}
