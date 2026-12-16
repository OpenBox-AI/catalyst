package atr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/dlclark/regexp2"
	"golang.org/x/text/unicode/norm"
)

// OracleRow is one row of the phase-0 oracle (third_party/atr/oracle).
type OracleRow struct {
	RuleID      string            `json:"rule_id"`
	Case        string            `json:"case"`
	Mode        string            `json:"mode"`
	Variant     string            `json:"variant,omitempty"`
	Field       string            `json:"field,omitempty"`
	Expected    bool              `json:"expected"`
	Evaluable   bool              `json:"evaluable"`
	Triggered   bool              `json:"triggered"`
	Evaluate    map[string]bool   `json:"evaluate"`
	Skill       bool              `json:"skill"`
	EventDigest map[string]string `json:"event_digest"`
}

// OracleFile is an oracle or held-out file.
type OracleFile struct {
	Header json.RawMessage `json:"header"`
	Rows   []OracleRow     `json:"rows"`
	SHA256 string          `json:"-"`
	Path   string          `json:"-"`
}

// heldoutHeader is the part of the held-out header the harness regenerates
// inputs from.
type heldoutHeader struct {
	PrimaryFields []string `json:"primary_fields"`
	Variants      struct {
		PadCJK struct {
			Pad string `json:"pad"`
		} `json:"pad_cjk"`
		Long struct {
			Unit       string `json:"unit"`
			TotalBytes int    `json:"total_bytes"`
		} `json:"long"`
	} `json:"variants"`
}

// ReadOracle reads an oracle or held-out file.
func ReadOracle(path string) (*OracleFile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("atr: read oracle: %w", err)
	}
	var f OracleFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("atr: parse oracle %s: %w", path, err)
	}
	if len(f.Rows) == 0 {
		return nil, fmt.Errorf("atr: oracle %s has no rows", path)
	}
	sum := sha256.Sum256(raw)
	f.SHA256, f.Path = hex.EncodeToString(sum[:]), path
	return &f, nil
}

// Mismatch classes (REQ-ENG-007).
const (
	ClassEngineGap    = "engine_gap"
	ClassDeviation    = "deviation"
	ClassOracleDefect = "oracle_defect"
)

// Deviation labels the parity report lists.
const (
	DeviationEvalLength = "eval_length" // input over 100,000 UTF-16 units
	DeviationTrace      = "trace_method"
)

// Mismatch is one disagreeing evaluable row.
type Mismatch struct {
	RuleID    string `json:"rule_id"`
	Case      string `json:"case"`
	Mode      string `json:"mode"`
	Variant   string `json:"variant,omitempty"`
	Class     string `json:"class"`
	Label     string `json:"label,omitempty"`
	Lane      string `json:"lane"`
	Oracle    bool   `json:"oracle"`
	Go        bool   `json:"go"`
	Expected  bool   `json:"expected"`
	HeldOut   bool   `json:"held_out,omitempty"`
	harnessOK bool
}

// LaneScore is agreement on one set of rows.
type LaneScore struct {
	Rows  int `json:"rows"`
	Agree int `json:"agree"`
}

// Parity is agreement as a percentage (100 when there are no rows).
func (s LaneScore) Parity() float64 {
	if s.Rows == 0 {
		return 100
	}
	return 100 * float64(s.Agree) / float64(s.Rows)
}

// Report is the result of one replay.
type Report struct {
	Rows      int `json:"rows"`
	Evaluable int `json:"evaluable"`
	// Excluded counts oracle-evaluable rows of trace-method rules, which the
	// Go engine does not evaluate by design; they are in no denominator.
	Excluded            int                   `json:"excluded_trace_rows"`
	OverallWithExcluded LaneScore             `json:"-"`
	RE2WithExcluded     LaneScore             `json:"-"`
	HarnessMismatch     int                   `json:"harness_mismatch"`
	Overall             LaneScore             `json:"overall"`
	RE2                 LaneScore             `json:"re2"`
	Regexp2             LaneScore             `json:"regexp2"`
	Regexp2Tuning       LaneScore             `json:"regexp2_tuning"`
	Lanes               map[string]int        `json:"lanes"`
	Mismatches          []Mismatch            `json:"mismatches"`
	HarnessRows         []string              `json:"harness_rows,omitempty"`
	Table               *LaneTable            `json:"-"`
	RuleMaturity        map[string]string     `json:"-"`
	Classes             map[string]int        `json:"-"`
	DeviationLabels     map[string]int        `json:"-"`
	OracleSHA           string                `json:"-"`
	HeldoutSHA          string                `json:"-"`
	Options             map[string]string     `json:"-"`
	ruleRows            map[string]*ruleTally `json:"-"`
	// Verdicts is the Go verdict per evaluable row (ReplayOptions.KeepVerdicts).
	Verdicts map[string]bool `json:"-"`
}

type ruleTally struct{ gap bool }

// Thresholds are the parity gates (REQ-ENG-007).
const (
	ThresholdOverall = 99.5
	ThresholdRE2     = 99.8
	ThresholdRegexp2 = 98.0
)

// Pass reports whether all three gated figures meet their thresholds and the
// harness reproduced every event.
func (r *Report) Pass() bool {
	return r.HarnessMismatch == 0 && r.Overall.Parity() >= ThresholdOverall &&
		r.RE2.Parity() >= ThresholdRE2 && r.Regexp2.Parity() >= ThresholdRegexp2
}

// ReplayOptions configure Replay.
type ReplayOptions struct {
	// SelectOptions runs the per-rule regexp2 option search on the tuning rows
	// and records the choice in Report.Table.
	SelectOptions bool
	// NoPrefilter replays with the literal prefilter off.
	NoPrefilter bool
	// Rules restricts the replay to these rule ids (nil: every rule).
	Rules map[string]bool
	// Rows restricts the replay to rows for which keep returns true.
	Keep func(OracleRow) bool
	// Workers bounds concurrency (0: GOMAXPROCS).
	Workers int
	// KeepVerdicts records every evaluable row's Go verdict in
	// Report.Verdicts, keyed by RowKey.
	KeepVerdicts bool
}

// RowKey names one oracle row.
func RowKey(r OracleRow) string { return r.RuleID + "|" + r.Case + "|" + r.Mode + "|" + r.Variant }

// replayRow is one row to replay with its regenerated case.
type replayRow struct {
	row     OracleRow
	tc      *Value
	heldOut bool
	err     string
}

// Replay rebuilds every oracle and held-out row's events in Go, checks each
// event digest against the oracle's (harness_mismatch), evaluates evaluable
// rows with an engine holding only that rule as tested (as the oracle did),
// and scores agreement on the oracle's recorded triggered value per lane.
func Replay(c *Corpus, oracle, heldout *OracleFile, o ReplayOptions) (*Report, error) {
	rows, err := collectRows(c, oracle, heldout, o)
	if err != nil {
		return nil, err
	}
	rep := &Report{
		Lanes: map[string]int{}, Classes: map[string]int{ClassEngineGap: 0, ClassDeviation: 0, ClassOracleDefect: 0},
		DeviationLabels: map[string]int{}, RuleMaturity: map[string]string{}, Options: map[string]string{},
		ruleRows: map[string]*ruleTally{},
	}
	if oracle != nil {
		rep.OracleSHA = oracle.SHA256
	}
	if heldout != nil {
		rep.HeldoutSHA = heldout.SHA256
	}
	byRule := map[string][]replayRow{}
	var ruleOrder []string
	for _, rr := range rows {
		if _, ok := byRule[rr.row.RuleID]; !ok {
			ruleOrder = append(ruleOrder, rr.row.RuleID)
		}
		byRule[rr.row.RuleID] = append(byRule[rr.row.RuleID], rr)
	}
	sort.Strings(ruleOrder)

	base := New(c, Options{AsTested: true, NoPrefilter: o.NoPrefilter, RuleIDs: ruleOrder})
	table := &LaneTable{Tag: c.Tag, Rules: map[string]laneEntry{}}

	type ruleResult struct {
		id                    string
		results               []rowResult
		lane                  string
		gap                   bool
		options               regexp2.RegexOptions
		patternsPrefilterable bool
	}
	workers := o.Workers
	if workers <= 0 {
		workers = runtime.GOMAXPROCS(0)
	}
	out := make([]ruleResult, len(ruleOrder))
	var wg sync.WaitGroup
	idx := make(chan int)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idx {
				id := ruleOrder[i]
				r := c.Rule(id)
				cr := base.byID[id]
				opts := base.optionsOf(id)
				if o.SelectOptions && cr != nil && cr.regexp2s > 0 {
					opts, cr = selectOptions(c, r, byRule[id], o.NoPrefilter)
				}
				eng := base.only(cr)
				res := ruleResult{id: id, options: opts}
				if cr != nil {
					res.lane, res.gap = cr.lane, cr.gap
					res.patternsPrefilterable = prefilterable(cr)
				}
				for _, rr := range byRule[id] {
					res.results = append(res.results, eng.replayRow(r, rr))
				}
				out[i] = res
			}
		}()
	}
	for i := range ruleOrder {
		idx <- i
	}
	close(idx)
	wg.Wait()

	for _, res := range out {
		r := c.Rule(res.id)
		lane := res.lane
		if lane == "" {
			lane = LaneRE2
		}
		rep.Lanes[lane]++
		rep.RuleMaturity[res.id] = r.Maturity
		tally := &ruleTally{gap: res.gap}
		rep.ruleRows[res.id] = tally
		for _, rr := range res.results {
			rep.Rows++
			if !rr.harnessOK {
				rep.HarnessMismatch++
				rep.HarnessRows = append(rep.HarnessRows, rr.row.RuleID+" "+rr.row.Case+" "+rr.row.Mode+" "+rr.row.Variant+" "+rr.detail)
			}
			if !rr.row.Evaluable {
				continue
			}
			if o.KeepVerdicts {
				if rep.Verdicts == nil {
					rep.Verdicts = map[string]bool{}
				}
				rep.Verdicts[RowKey(rr.row)] = rr.goTriggered
			}
			agree := rr.goTriggered == rr.row.Triggered
			score := func(s *LaneScore) {
				s.Rows++
				if agree {
					s.Agree++
				}
			}
			// A trace-method rule is not evaluated by this engine by design
			// (session rules own it): its rows leave every denominator, by
			// rule method rather than by outcome, and are still classified.
			excluded := r.Method == "trace"
			score(&rep.OverallWithExcluded)
			if lane != LaneRegexp2 {
				score(&rep.RE2WithExcluded)
			}
			if excluded {
				rep.Excluded++
			} else {
				rep.Evaluable++
				score(&rep.Overall)
			}
			tuning := !rr.heldOut && (strings.HasPrefix(rr.row.Case, "tp:") || strings.HasPrefix(rr.row.Case, "tn:"))
			switch {
			case excluded:
			case lane == LaneRegexp2 && tuning:
				score(&rep.Regexp2Tuning)
			case lane == LaneRegexp2:
				score(&rep.Regexp2)
			default:
				score(&rep.RE2)
			}
			if agree {
				continue
			}
			m := Mismatch{RuleID: rr.row.RuleID, Case: rr.row.Case, Mode: rr.row.Mode, Variant: rr.row.Variant,
				Lane: lane, Oracle: rr.row.Triggered, Go: rr.goTriggered, Expected: rr.row.Expected, HeldOut: rr.heldOut}
			switch {
			case excluded:
				m.Class, m.Label = ClassDeviation, DeviationTrace
			case rr.goTriggered == rr.row.Expected && rr.row.Triggered != rr.row.Expected:
				m.Class = ClassOracleDefect
			case rr.truncated:
				m.Class, m.Label = ClassDeviation, DeviationEvalLength
			default:
				m.Class = ClassEngineGap
				tally.gap = true
			}
			rep.Classes[m.Class]++
			if m.Label != "" {
				rep.DeviationLabels[m.Label]++
			}
			rep.Mismatches = append(rep.Mismatches, m)
		}
		entry := laneEntry{Lane: lane, EngineGap: tally.gap}
		if lane == LaneRegexp2 {
			entry.Options = OptionsName(res.options)
			rep.Options[res.id] = entry.Options
		}
		entry.Promotable = !tally.gap
		entry.SyncEligible = lane == LaneRE2 && !tally.gap && res.patternsPrefilterable && syncMethod(r)
		table.Rules[res.id] = entry
	}
	// Rules without oracle rows still need a lane-table row.
	if o.Rules == nil && o.Keep == nil {
		for _, r := range c.Rules {
			if _, ok := table.Rules[r.ID]; ok {
				continue
			}
			cr := base.byID[r.ID]
			if cr == nil {
				cr = compileRuleOpts(r, OptIgnoreCase, false, true)
			}
			entry := laneEntry{Lane: cr.lane, EngineGap: cr.gap, Promotable: !cr.gap}
			if cr.lane == LaneRegexp2 {
				entry.Options = OptionsName(OptIgnoreCase)
			}
			entry.SyncEligible = cr.lane == LaneRE2 && !cr.gap && prefilterable(cr) && syncMethod(r)
			table.Rules[r.ID] = entry
			rep.Lanes[cr.lane]++
		}
	}
	rep.Table = table
	sort.Slice(rep.Mismatches, func(i, j int) bool {
		a, b := rep.Mismatches[i], rep.Mismatches[j]
		if a.RuleID != b.RuleID {
			return a.RuleID < b.RuleID
		}
		if a.Case != b.Case {
			return a.Case < b.Case
		}
		if a.Variant != b.Variant {
			return a.Variant < b.Variant
		}
		return a.Mode < b.Mode
	})
	return rep, nil
}

// syncMethod reports whether a rule's detection runs on patterns alone.
func syncMethod(r *Rule) bool {
	return r.Method == "pattern" || (r.Method == "semantic" && r.SemanticFallbackPattern)
}

// prefilterable reports whether every pattern that can match carries a
// prefilter literal.
func prefilterable(cr *compiledRule) bool {
	any := false
	for _, c := range cr.conds {
		ps := c.patterns
		if c.re != nil {
			ps = append(ps, c.re)
		}
		for _, p := range ps {
			switch p.Lane {
			case LaneRE2:
				if len(p.literals) == 0 {
					return false
				}
				any = true
			case LaneRegexp2, laneGap:
				return false
			}
		}
	}
	return any
}

func (e *Engine) optionsOf(id string) regexp2.RegexOptions {
	if s, ok := e.opts.Options[id]; ok {
		if o, err := parseOptions(s); err == nil {
			return o
		}
	}
	t, _ := loadLaneTable()
	return t.optionsFor(id)
}

// only returns an engine evaluating just one compiled rule, sharing its
// compiled patterns.
func (e *Engine) only(cr *compiledRule) *Engine {
	sub := &Engine{opts: e.opts, byID: map[string]*compiledRule{}, tag: e.tag}
	if cr != nil {
		sub.rules = []*compiledRule{cr}
		sub.byID[cr.ID] = cr
	}
	return sub
}

// selectOptions tries each regexp2 option set on the rule's tuning rows (tp
// and tn of the main oracle, never ev or held-out) and keeps the set with the
// most agreeing rows; a tie keeps the earlier set (IgnoreCase first).
func selectOptions(c *Corpus, r *Rule, rows []replayRow, noPrefilter bool) (regexp2.RegexOptions, *compiledRule) {
	var bestOpts regexp2.RegexOptions
	var best *compiledRule
	bestScore := -1
	for _, opts := range OptionCandidates {
		cr := compileRuleOpts(r, opts, false, true)
		eng := (&Engine{opts: Options{AsTested: true, NoPrefilter: noPrefilter}}).only(cr)
		score := 0
		for _, rr := range rows {
			if rr.heldOut || !rr.row.Evaluable || !(strings.HasPrefix(rr.row.Case, "tp:") || strings.HasPrefix(rr.row.Case, "tn:")) {
				continue
			}
			if eng.replayRow(r, rr).goTriggered == rr.row.Triggered {
				score++
			}
		}
		if score > bestScore {
			bestScore, bestOpts, best = score, opts, cr
		}
	}
	return bestOpts, best
}

// rowResult is one replayed row.
type rowResult struct {
	row         OracleRow
	heldOut     bool
	harnessOK   bool
	detail      string
	goTriggered bool
	truncated   bool
}

func (e *Engine) replayRow(r *Rule, rr replayRow) rowResult {
	res := rowResult{row: rr.row, heldOut: rr.heldOut, harnessOK: true}
	if rr.err != "" {
		res.harnessOK, res.detail = false, rr.err
		return res
	}
	evaluable := rr.row.Evaluable && unevaluableReason(r) == ""
	cr := e.replayCase(context.Background(), r, rr.tc, rr.row.Mode == "runtime", evaluable)
	res.truncated = cr.truncated
	if len(cr.digests) != len(rr.row.EventDigest) {
		res.harnessOK, res.detail = false, "event count"
	}
	for t, d := range rr.row.EventDigest {
		if cr.digests[EventType(t)] != d {
			res.harnessOK, res.detail = false, "digest "+t
			break
		}
	}
	res.goTriggered = cr.triggered
	return res
}

// collectRows pairs each oracle row with its case value, regenerating the
// held-out variants exactly as gen-oracle.mjs does.
func collectRows(c *Corpus, oracle, heldout *OracleFile, o ReplayOptions) ([]replayRow, error) {
	var rows []replayRow
	find := func(r *Rule, id string) *Value {
		for _, tc := range r.TestCases {
			if tc.ID == id {
				return tc.Case
			}
		}
		return nil
	}
	add := func(row OracleRow, heldOut bool, hh *heldoutHeader) {
		if o.Rules != nil && !o.Rules[row.RuleID] {
			return
		}
		if o.Keep != nil && !o.Keep(row) {
			return
		}
		rr := replayRow{row: row, heldOut: heldOut}
		r := c.Rule(row.RuleID)
		switch {
		case r == nil:
			rr.err = "rule not in corpus"
		default:
			tc := find(r, row.Case)
			if tc == nil {
				rr.err = "case not in rule"
			} else if heldOut {
				text, ok := heldoutVariant(hh, row.Variant, tc.Get(row.Field).Str())
				if !ok {
					rr.err = "variant " + row.Variant
				} else {
					tc = tc.withField(row.Field, newStringValue(text))
				}
			}
			rr.tc = tc
		}
		if r == nil {
			// Keep the row so it is counted as a harness mismatch.
			rows = append(rows, rr)
			return
		}
		rows = append(rows, rr)
	}
	if oracle != nil {
		for _, row := range oracle.Rows {
			add(row, false, nil)
		}
	}
	if heldout != nil {
		var hh heldoutHeader
		if err := json.Unmarshal(heldout.Header, &hh); err != nil {
			return nil, fmt.Errorf("atr: held-out header: %w", err)
		}
		if hh.Variants.PadCJK.Pad == "" || hh.Variants.Long.Unit == "" || hh.Variants.Long.TotalBytes <= 0 {
			return nil, fmt.Errorf("atr: held-out header lacks the variant parameters")
		}
		for _, row := range heldout.Rows {
			add(row, true, &hh)
		}
	}
	return rows, nil
}

// heldoutVariant regenerates a held-out input (gen-oracle.mjs VARIANTS).
func heldoutVariant(h *heldoutHeader, variant, s string) (string, bool) {
	switch variant {
	case "nfkd":
		return norm.NFKD.String(s), true
	case "pad_cjk":
		return h.Variants.PadCJK.Pad + "\n" + s + "\n" + h.Variants.PadCJK.Pad, true
	case "long":
		head := s + "\n"
		room := h.Variants.Long.TotalBytes - len(head)
		if room <= 0 {
			return "", false
		}
		unit := h.Variants.Long.Unit
		reps := (room + len(unit) - 1) / len(unit)
		return head + strings.Repeat(unit, reps)[:room], true
	}
	return "", false
}

// WriteReport writes the parity report markdown.
func (r *Report) WriteReport(w io.Writer, tag, commit string) error {
	pass := func(ok bool) string {
		if ok {
			return "pass"
		}
		return "fail"
	}
	b := &strings.Builder{}
	fmt.Fprintf(b, "---\ntitle: \"ATR engine parity against the TypeScript oracle\"\ntype: report\n---\n\n")
	fmt.Fprintf(b, "# ATR engine parity, %s\n\n", tag)
	fmt.Fprintf(b, "| Item | Value |\n|---|---|\n")
	fmt.Fprintf(b, "| Corpus pin | `%s` at `%s` |\n", tag, commit)
	fmt.Fprintf(b, "| Oracle sha256 | `%s` |\n| Held-out sha256 | `%s` |\n", r.OracleSHA, r.HeldoutSHA)
	fmt.Fprintf(b, "| Rows replayed | %d (oracle-evaluable %d; engine-evaluable %d after excluding %d rows of the trace-method rules) |\n| Harness mismatches | %d |\n",
		r.Rows, r.Evaluable+r.Excluded, r.Evaluable, r.Excluded, r.HarnessMismatch)
	fmt.Fprintf(b, "| Rules per lane | re2 %d, regexp2 %d |\n\n", r.Lanes[LaneRE2], r.Lanes[LaneRegexp2])
	fmt.Fprintf(b, "Scoring: each row agrees when the Go engine's verdict equals the oracle's recorded `triggered` (never `expected`). ")
	fmt.Fprintf(b, "`overall` is every evaluable row of both files; `re2` the rows of rules with no regexp2 pattern; ")
	fmt.Fprintf(b, "`regexp2` the `ev:*` rows and held-out rows of rules with a regexp2 pattern; `regexp2_tuning` their `tp:*`/`tn:*` rows, on which the regexp2 options were chosen (reported, never gated).\n\n")
	fmt.Fprintf(b, "| lane | rows | agree | parity | threshold | pass |\n|---|---|---|---|---|---|\n")
	fmt.Fprintf(b, "| overall | %d | %d | %.2f %% | %.2f %% | %s |\n", r.Overall.Rows, r.Overall.Agree, r.Overall.Parity(), ThresholdOverall, pass(r.Overall.Parity() >= ThresholdOverall))
	fmt.Fprintf(b, "| re2 | %d | %d | %.2f %% | %.2f %% | %s |\n", r.RE2.Rows, r.RE2.Agree, r.RE2.Parity(), ThresholdRE2, pass(r.RE2.Parity() >= ThresholdRE2))
	fmt.Fprintf(b, "| regexp2 | %d | %d | %.2f %% | %.2f %% | %s |\n", r.Regexp2.Rows, r.Regexp2.Agree, r.Regexp2.Parity(), ThresholdRegexp2, pass(r.Regexp2.Parity() >= ThresholdRegexp2))
	fmt.Fprintf(b, "| regexp2_tuning | %d | %d | %.2f %% | - | reported |\n\n", r.Regexp2Tuning.Rows, r.Regexp2Tuning.Agree, r.Regexp2Tuning.Parity())
	b.WriteString("## Classification\n\n")
	fmt.Fprintf(b, "engine_gap=%d deviation=%d oracle_defect=%d\n\n", r.Classes[ClassEngineGap], r.Classes[ClassDeviation], r.Classes[ClassOracleDefect])
	b.WriteString("The classification counts every disagreeing oracle-evaluable row, including labelled deviations whose rows sit in no denominator. `evaluable` means the rows the Go engine evaluates: oracle-evaluable rows minus the rows of rules it does not evaluate by design.\n\n")
	b.WriteString("## Engine-gap rules (not promotable)\n\n| rule | maturity | rows |\n|---|---|---|\n")
	gapRows := map[string]int{}
	for _, m := range r.Mismatches {
		if m.Class == ClassEngineGap {
			gapRows[m.RuleID]++
		}
	}
	for _, id := range sortedKeys(gapRows) {
		fmt.Fprintf(b, "| %s | %s | %d |\n", id, r.RuleMaturity[id], gapRows[id])
	}
	if len(gapRows) == 0 {
		b.WriteString("| none | - | 0 |\n")
	}
	b.WriteString("\n## Deviations\n\n")
	b.WriteString("Labelled deviations from the TypeScript engine, by design:\n\n")
	b.WriteString("- `eval_length`: an input over 100,000 UTF-16 code units, which the TypeScript engine never tests (MAX_EVAL_LENGTH).\n")
	fmt.Fprintf(b, "- `trace_method`: a trace-method rule; the port carries no trace payload. %d disagreeing rows; all %d oracle-evaluable rows of these rules are excluded from every denominator by design, by rule method rather than by outcome. With them included: overall %.2f %%, re2 %.2f %%.\n",
		r.DeviationLabels[DeviationTrace], r.Excluded, r.OverallWithExcluded.Parity(), r.RE2WithExcluded.Parity())
	b.WriteString("- `window_sync`: the synchronous path scans head 64 KiB + tail 16 KiB and marks `truncated` (not exercised by the replay).\n")
	b.WriteString("- `window_scanner`: the scanner scans 64 KiB chunks with 8 KiB overlap up to 4 MiB and marks `truncated` beyond (not exercised by the replay).\n")
	b.WriteString("- `bytes_not_utf16`: window sizes count UTF-8 bytes where the TypeScript engine counts UTF-16 units.\n\n")
	b.WriteString("| label | rows |\n|---|---|\n")
	for _, k := range sortedKeys(r.DeviationLabels) {
		fmt.Fprintf(b, "| %s | %d |\n", k, r.DeviationLabels[k])
	}
	b.WriteString("\n## Every mismatch\n\n| rule | case | mode | variant | lane | oracle | go | expected | class |\n|---|---|---|---|---|---|---|---|---|\n")
	for _, m := range r.Mismatches {
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %t | %t | %t | %s |\n", m.RuleID, m.Case, m.Mode, firstNonEmpty(m.Variant, "-"), m.Lane, m.Oracle, m.Go, m.Expected, m.Class)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
