package readindex

import (
	"os"
	"testing"
	"time"
)

// stubRollup counts every finding of the day as one block of rule "r".
func stubRollup(day time.Time, findings []FindingRow, _ [][]byte) ([]RuleRollup, error) {
	return []RuleRollup{{Kind: "safety", Rule: "r", Blocked: len(findings), LastAt: day}}, nil
}

func seedDays(t *testing.T, f *fixture) map[string]int {
	t.Helper()
	counts := map[string]int{"2026-11-01": 3, "2026-11-03": 2, "2026-11-04": 4, "2026-11-11": 1}
	i := 0
	for day, n := range counts {
		at, _ := time.Parse(time.DateOnly, day)
		appendN(t, f.storeDir, "s"+day, i, n, at.Add(time.Hour))
		i += 100
	}
	return counts
}

func rawDaysOf(t *testing.T, db *DB) map[string]int {
	t.Helper()
	out := map[string]int{}
	rows, err := db.sql.Query(`SELECT ts_ns FROM findings`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var ns int64
		rows.Scan(&ns)
		out[dayKey(time.Unix(0, ns))]++
	}
	return out
}

func TestFoldAndPruneSealsOldDays(t *testing.T) {
	f := newFixture(t)
	f.src.Rollup = stubRollup
	counts := seedDays(t, f)
	f.ingest(t)
	// testNow is 2026-11-11: the default 7-day window starts on 2026-11-05.
	raw := rawDaysOf(t, f.db)
	if len(raw) != 1 || raw["2026-11-11"] != 1 {
		t.Fatalf("raw days = %v, want 2026-11-11:1", raw)
	}
	for _, day := range []string{"2026-11-01", "2026-11-03", "2026-11-04"} {
		if n := count(t, f.db, `SELECT COUNT(*) FROM rollup_days WHERE utc_day=?`, day); n != 1 {
			t.Errorf("day %s not sealed", day)
		}
		if n := count(t, f.db, `SELECT blocked FROM rollup_rules WHERE utc_day=? AND kind='safety' AND rule='r'`, day); n != counts[day] {
			t.Errorf("day %s blocked = %d, want %d", day, n, counts[day])
		}
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM rollup_days`); n != 3 {
		t.Errorf("sealed days = %d, want 3", n)
	}
}

func TestLateRowForSealedDayIgnored(t *testing.T) {
	f := newFixture(t)
	f.src.Rollup = stubRollup
	seedDays(t, f)
	f.ingest(t)
	at, _ := time.Parse(time.DateOnly, "2026-11-01")
	appendN(t, f.storeDir, "late", 500, 1, at.Add(2*time.Hour))
	f.ingest(t)
	if n := count(t, f.db, `SELECT blocked FROM rollup_rules WHERE utc_day='2026-11-01'`); n != 3 {
		t.Errorf("sealed day blocked = %d, want 3", n)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM findings WHERE session_ref='late'`); n != 0 {
		t.Errorf("late raw rows = %d, want 0", n)
	}
}

func TestNilRollupKeepsRows(t *testing.T) {
	f := newFixture(t)
	seedDays(t, f)
	f.ingest(t)
	if n := count(t, f.db, `SELECT COUNT(*) FROM findings`); n != 10 {
		t.Errorf("rows = %d, want 10", n)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM rollup_days`); n != 0 {
		t.Errorf("sealed days = %d, want 0", n)
	}
}

func TestFoldSkippedOnIngestError(t *testing.T) {
	f := newFixture(t)
	f.src.Rollup = stubRollup
	seedDays(t, f)
	if err := os.MkdirAll(f.src.EnforcementPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Ingest(f.src, testNow); err == nil {
		t.Fatal("ingest with a directory for the enforcement file succeeded")
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM findings`); n != 10 {
		t.Errorf("rows = %d, want 10", n)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM rollup_days`); n != 0 {
		t.Errorf("sealed days = %d, want 0", n)
	}
}

func TestCorruptTraceDoesNotBlockFold(t *testing.T) {
	f := newFixture(t)
	f.src.Rollup = stubRollup
	seedDays(t, f)
	appendFile(t, f.src.TraceDir+"/trace-2026-11-02.jsonl.gz", "not gzip")
	if _, err := f.db.Ingest(f.src, testNow); err == nil {
		t.Fatal("a corrupt trace file was not reported")
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM rollup_days`); n != 3 {
		t.Errorf("sealed days = %d, want 3", n)
	}
	if !f.db.IngestedOnce() {
		t.Error("index not ready after an ingest whose only failure was a trace file")
	}
}

func TestRawWindowFollowsRetention(t *testing.T) {
	for _, tc := range []struct {
		days   int
		sealed []string
	}{
		// testNow is 2026-11-11: the raw window is today and the days-1 UTC
		// days before it.
		{1, []string{"2026-11-01", "2026-11-03", "2026-11-04"}},
		{7, []string{"2026-11-01", "2026-11-03", "2026-11-04"}},
		{8, []string{"2026-11-01", "2026-11-03"}},
		{9, []string{"2026-11-01"}},
		{30, nil},
	} {
		f := newFixture(t)
		f.src.Rollup, f.src.RetentionDays = stubRollup, tc.days
		seedDays(t, f)
		f.ingest(t)
		for _, day := range tc.sealed {
			if n := count(t, f.db, `SELECT COUNT(*) FROM rollup_days WHERE utc_day=?`, day); n != 1 {
				t.Errorf("%d-day window: %s not folded", tc.days, day)
			}
			if raw := rawDaysOf(t, f.db); raw[day] != 0 {
				t.Errorf("%d-day window: %s kept %d raw rows", tc.days, day, raw[day])
			}
		}
		if n := count(t, f.db, `SELECT COUNT(*) FROM rollup_days`); n != len(tc.sealed) {
			t.Errorf("%d-day window: %d days folded, want %d", tc.days, n, len(tc.sealed))
		}
	}
}

func TestRetentionOutsideRangeReadsAsDefault(t *testing.T) {
	for _, days := range []int{0, -1, 3651} {
		if got := (Sources{RetentionDays: days}).retentionDays(); got != 7 {
			t.Errorf("RetentionDays %d reads as %d, want 7", days, got)
		}
	}
}

func TestWidenedWindowKeepsFoldedDaysInRollups(t *testing.T) {
	f := newFixture(t)
	f.src.Rollup, f.src.RetentionDays = stubRollup, 1
	seedDays(t, f)
	f.ingest(t)
	f.src.RetentionDays = 30
	f.ingest(t)
	if raw := rawDaysOf(t, f.db); raw["2026-11-04"] != 0 {
		t.Fatalf("a folded day came back raw: %v", raw)
	}
	from, _ := time.Parse(time.DateOnly, "2026-10-12")
	got, err := f.db.RuleRollups(from, UTCDay(testNow).AddDate(0, 0, 1))
	if err != nil || len(got) != 1 || got[0].Blocked != 3+2+4 {
		t.Fatalf("rollups after widening = %+v, %v; want the 9 folded findings", got, err)
	}
}

func TestRollupsKeepAggregateWindow(t *testing.T) {
	f := newFixture(t)
	f.src.Rollup = stubRollup
	// 400 days: today and the 399 days before it.
	kept := UTCDay(testNow).AddDate(0, 0, -399).Format(time.DateOnly)
	dropped := UTCDay(testNow).AddDate(0, 0, -400).Format(time.DateOnly)
	for _, day := range []string{kept, dropped} {
		mustExec(t, f.db, `INSERT INTO rollup_days(utc_day) VALUES('`+day+`')`)
		mustExec(t, f.db, `INSERT INTO rollup_rules(utc_day,kind,rule,blocked,allowed_once,allowed_always,false_alarm,real_attack,category,last_ts_ns,useful_block)
			VALUES('`+day+`','safety','r',1,0,0,0,0,'',1,0)`)
	}
	f.ingest(t)
	if n := count(t, f.db, `SELECT COUNT(*) FROM rollup_rules WHERE utc_day=?`, kept); n != 1 {
		t.Errorf("a 399-day-old rollup was dropped")
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM rollup_rules WHERE utc_day=?`, dropped); n != 0 {
		t.Errorf("a 400-day-old rollup was kept")
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM rollup_days WHERE utc_day=?`, dropped); n != 0 {
		t.Errorf("a 400-day-old sealed day was kept")
	}
}
