package readindex

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

var seededOutcomes = []string{"blocked", "held", "allowed_once", "allowed_always", "watched", "unavailable", "reported_false_alarm"}

// seedFindingMix writes findings of every outcome, three categories and
// three sessions, an hour apart from testNow back.
func seedFindingMix(t *testing.T, f *fixture) {
	t.Helper()
	for s, ref := range []string{"s1", "s2", "s3"} {
		var recs []store.Record
		for i := range 40 {
			r := testRecord(ref, i, testNow.Add(-time.Duration(i*3+s)*time.Minute), seededOutcomes[(i+s)%len(seededOutcomes)])
			r.Safety["category"] = []string{"secrets", "excessive-autonomy", "exfiltration"}[(i/2+s)%3]
			recs = append(recs, r)
		}
		if err := store.AppendAll(f.storeDir, ref, recs); err != nil {
			t.Fatal(err)
		}
	}
	f.ingest(t)
}

// parsedFindings is every stored finding as the readers parse it.
func parsedFindings(t *testing.T, db *DB) []store.Record {
	t.Helper()
	rows, err := db.FindingsSince(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var out []store.Record
	for _, r := range rows {
		rec, ok := store.ParseLine(r.Line, r.Ref)
		if !ok {
			t.Fatalf("stored finding does not parse")
		}
		out = append(out, rec)
	}
	return out
}

func outcomeOf(rec store.Record) string { s, _ := rec.Safety["outcome"].(string); return s }
func categoryOf(rec store.Record) string {
	s, _ := rec.Safety["category"].(string)
	return s
}

// The filtered reads return exactly what parsing every finding and
// filtering would, in the same order.
func TestFindingsWhereMatchesFilteringEveryFinding(t *testing.T) {
	f := newFixture(t)
	seedFindingMix(t, f)
	all := parsedFindings(t, f.db)
	since := testNow.Add(-90 * time.Minute)
	for _, outcomes := range [][]string{{"blocked", "held"}, {"allowed_once", "reported_false_alarm"}, {"none-such"}} {
		rows, err := f.db.FindingsWhere(since, outcomes)
		if err != nil {
			t.Fatal(err)
		}
		var got, want []string
		for _, r := range rows {
			rec, ok := store.ParseLine(r.Line, r.Ref)
			if !ok {
				t.Fatal("row does not parse")
			}
			got = append(got, rec.Safety["finding_id"].(string))
		}
		for _, rec := range all {
			if !rec.TS.Before(since) && slices.Contains(outcomes, outcomeOf(rec)) {
				want = append(want, rec.Safety["finding_id"].(string))
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%v: got %d rows, want %d in the same order", outcomes, len(got), len(want))
		}
	}
}

func TestFindingCountsMatchCountingEveryFinding(t *testing.T) {
	f := newFixture(t)
	seedFindingMix(t, f)
	all := parsedFindings(t, f.db)
	since, until := testNow.Add(-90*time.Minute), testNow.Add(-10*time.Minute)
	blocked := []string{"blocked", "held"}
	bySession, err := f.db.FindingCountsBySession(since, blocked)
	if err != nil {
		t.Fatal(err)
	}
	watched := []string{"watched", "unavailable"}
	byCategory, err := f.db.FindingCountsByCategory(since, until, watched)
	if err != nil {
		t.Fatal(err)
	}
	wantSession, wantCategory := map[string]int{}, map[string]int{}
	for _, rec := range all {
		if rec.TS.Before(since) {
			continue
		}
		if slices.Contains(blocked, outcomeOf(rec)) {
			wantSession[rec.SessionRef]++
		}
		if !rec.TS.After(until) && slices.Contains(watched, outcomeOf(rec)) {
			wantCategory[categoryOf(rec)]++
		}
	}
	if len(wantSession) == 0 || len(wantCategory) < 3 {
		t.Fatalf("fixture too thin: %v %v", wantSession, wantCategory)
	}
	if !reflect.DeepEqual(bySession, wantSession) {
		t.Fatalf("by session = %v, want %v", bySession, wantSession)
	}
	if !reflect.DeepEqual(byCategory, wantCategory) {
		t.Fatalf("by category = %v, want %v", byCategory, wantCategory)
	}
}

// A store from the version before the category column gets it filled from
// its rows when it upgrades.
func TestUpgradeFillsTheFindingCategory(t *testing.T) {
	f := newFixture(t)
	seedFindingMix(t, f)
	want, err := f.db.FindingCountsByCategory(time.Time{}, time.Time{}, seededOutcomes)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, `ALTER TABLE findings DROP COLUMN category`)
	mustExec(t, f.db, `UPDATE meta SET value=? WHERE key='schema_version'`, strconv.Itoa(hookRecordsUpgradeFrom))
	rows := count(t, f.db, `SELECT COUNT(*) FROM findings`)
	f.db.Close()
	db, err := Open(f.home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if n := count(t, db, `SELECT COUNT(*) FROM findings`); n != rows {
		t.Fatalf("findings rows = %d after the upgrade, want %d", n, rows)
	}
	got, err := db.FindingCountsByCategory(time.Time{}, time.Time{}, seededOutcomes)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("categories after the upgrade = %v, want %v", got, want)
	}
	if fmt.Sprint(got) == "map[]" {
		t.Fatal("no category was filled")
	}
}
