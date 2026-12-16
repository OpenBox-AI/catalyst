package atr

import (
	"strings"
	"sync"
	"testing"
)

var (
	oracleOnce             sync.Once
	oracleMain, oracleHeld *OracleFile
	oracleErrA, oracleErrB error
)

func testOracles(t testing.TB) (*OracleFile, *OracleFile) {
	t.Helper()
	oracleOnce.Do(func() {
		oracleMain, oracleErrA = ReadOracle(repoPath("third_party", "atr", "oracle", "v4.3.1.json"))
		oracleHeld, oracleErrB = ReadOracle(repoPath("third_party", "atr", "oracle", "heldout-v4.3.1.json"))
	})
	if oracleErrA != nil || oracleErrB != nil {
		t.Fatalf("oracles: %v %v", oracleErrA, oracleErrB)
	}
	return oracleMain, oracleHeld
}

// TestHarness_DigestsMatchOracleSample rebuilds 200 sampled rows' events,
// held-out variants included, and compares every event digest.
func TestHarness_DigestsMatchOracleSample(t *testing.T) {
	c := testCorpus(t)
	o, h := testOracles(t)
	pick := func(rows []OracleRow, n int) map[string]bool {
		keep := map[string]bool{}
		step := len(rows) / n
		for i := 0; i < len(rows) && len(keep) < n; i += step {
			keep[RowKey(rows[i])] = true
		}
		return keep
	}
	keep := pick(o.Rows, 150)
	for k := range pick(h.Rows, 50) {
		keep[k] = true
	}
	rep, err := Replay(c, o, h, ReplayOptions{Keep: func(r OracleRow) bool { return keep[RowKey(r)] }})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Rows != 200 {
		t.Fatalf("sampled %d rows, want 200", rep.Rows)
	}
	if rep.HarnessMismatch != 0 {
		t.Fatalf("harness_mismatch=%d: %v", rep.HarnessMismatch, rep.HarnessRows)
	}
	// A tampered digest is caught.
	bad := *o
	bad.Rows = append([]OracleRow(nil), o.Rows[:1]...)
	bad.Rows[0].EventDigest = map[string]string{}
	for k := range o.Rows[0].EventDigest {
		bad.Rows[0].EventDigest[k] = strings.Repeat("0", 64)
	}
	if rep, _ := Replay(c, &bad, nil, ReplayOptions{}); rep.HarnessMismatch != 1 {
		t.Errorf("a wrong digest was not counted (harness_mismatch=%d)", rep.HarnessMismatch)
	}
}

func TestParity_ClassifiesMismatch(t *testing.T) {
	c := testCorpus(t)
	o, _ := testOracles(t)
	var rows []OracleRow
	for _, r := range o.Rows {
		if r.RuleID == "ATR-2026-00714" && r.Mode == "wide" && (r.Case == "tp:0" || r.Case == "tp:1" || r.Case == "tn:0") {
			rows = append(rows, r)
		}
	}
	if len(rows) != 3 {
		t.Fatalf("found %d rows", len(rows))
	}
	// tp:0: the oracle says not triggered though the case expects it and Go
	// agrees with the case -> oracle_defect.
	rows[0].Triggered = false
	// tp:1: oracle and case both say not triggered, Go triggers -> engine_gap.
	rows[1].Triggered, rows[1].Expected = false, false
	// tn:0 stays as recorded -> agrees.
	rep, err := Replay(c, &OracleFile{Rows: rows}, nil, ReplayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Classes[ClassOracleDefect] != 1 || rep.Classes[ClassEngineGap] != 1 || rep.Overall.Agree != 1 {
		t.Fatalf("classes %v agree %d", rep.Classes, rep.Overall.Agree)
	}
	if e := rep.Table.Rules["ATR-2026-00714"]; e.Promotable || !e.EngineGap || e.SyncEligible {
		t.Errorf("an engine_gap row left the rule %+v", e)
	}
	// Trace-method rules: labelled deviations, outside every denominator.
	var trace []OracleRow
	oracleEvaluable := 0
	for _, r := range o.Rows {
		if r.RuleID >= "ATR-2026-00548" && r.RuleID <= "ATR-2026-00552" {
			trace = append(trace, r)
			if r.Evaluable {
				oracleEvaluable++
			}
		}
	}
	rep, err = Replay(c, &OracleFile{Rows: trace}, nil, ReplayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.DeviationLabels[DeviationTrace] != 50 || rep.Classes[ClassDeviation] != 50 || rep.Evaluable != 0 ||
		rep.Excluded != oracleEvaluable || rep.Overall.Rows != 0 {
		t.Fatalf("trace accounting: labels %v classes %v evaluable %d excluded %d (oracle-evaluable %d)",
			rep.DeviationLabels, rep.Classes, rep.Evaluable, rep.Excluded, oracleEvaluable)
	}
	if e := rep.Table.Rules["ATR-2026-00548"]; e.EngineGap || e.SyncEligible {
		t.Errorf("a trace rule's lane entry %+v", e)
	}
}

// TestParity_ScoresRegexp2OnEvasionAndHeldoutOnly replays both files and
// checks which rows each figure counts.
func TestParity_ScoresRegexp2OnEvasionAndHeldoutOnly(t *testing.T) {
	c := testCorpus(t)
	o, h := testOracles(t)
	rep, err := Replay(c, o, h, ReplayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	table, _ := loadLaneTable()
	var wantScored, wantTuning, wantOverall, wantExcluded int
	count := func(rows []OracleRow, heldOut bool) {
		for _, r := range rows {
			if !r.Evaluable {
				continue
			}
			if c.Rule(r.RuleID).Method == "trace" {
				wantExcluded++
				continue
			}
			wantOverall++
			if table.Rules[r.RuleID].Lane != LaneRegexp2 {
				continue
			}
			if !heldOut && (strings.HasPrefix(r.Case, "tp:") || strings.HasPrefix(r.Case, "tn:")) {
				wantTuning++
			} else {
				wantScored++
			}
		}
	}
	count(o.Rows, false)
	count(h.Rows, true)
	if rep.Regexp2.Rows != wantScored || rep.Regexp2Tuning.Rows != wantTuning || wantScored == 0 || wantTuning == 0 {
		t.Fatalf("regexp2 rows %d (want %d), tuning rows %d (want %d)", rep.Regexp2.Rows, wantScored, rep.Regexp2Tuning.Rows, wantTuning)
	}
	if rep.Overall.Rows != wantOverall || rep.Evaluable != wantOverall || rep.Excluded != wantExcluded {
		t.Fatalf("overall %d evaluable %d excluded %d, want %d %d", rep.Overall.Rows, rep.Evaluable, rep.Excluded, wantOverall, wantExcluded)
	}
	if rep.RE2.Rows+rep.Regexp2.Rows+rep.Regexp2Tuning.Rows != rep.Overall.Rows {
		t.Errorf("lane rows do not add up to overall")
	}
	if rep.HarnessMismatch != 0 || !rep.Pass() {
		t.Errorf("harness_mismatch=%d pass=%t", rep.HarnessMismatch, rep.Pass())
	}
}

func TestParity_OptionSelectionPrefersIgnoreCaseOnTie(t *testing.T) {
	c := testCorpus(t)
	o, _ := testOracles(t)
	table, _ := loadLaneTable()
	var id string
	for _, r := range c.Rules {
		if table.Rules[r.ID].Lane == LaneRegexp2 && r.Method == "pattern" {
			id = r.ID
			break
		}
	}
	rep, err := Replay(c, o, nil, ReplayOptions{SelectOptions: true, Rules: map[string]bool{id: true}})
	if err != nil {
		t.Fatal(err)
	}
	// Every candidate agrees on every tuning row of this rule, so the tie keeps
	// the first candidate.
	if rep.Regexp2Tuning.Agree != rep.Regexp2Tuning.Rows {
		t.Skipf("%s is not a tie (%d/%d)", id, rep.Regexp2Tuning.Agree, rep.Regexp2Tuning.Rows)
	}
	if got := rep.Options[id]; got != "IgnoreCase" {
		t.Fatalf("%s: options %q, want IgnoreCase on a tie", id, got)
	}
	if OptionsName(OptionCandidates[0]) != "IgnoreCase" {
		t.Fatal("IgnoreCase is not the first candidate")
	}
}
