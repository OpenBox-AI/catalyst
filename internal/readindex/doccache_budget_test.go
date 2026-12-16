package readindex

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// overBudgetSource builds one document whose build runs out of a read budget
// until fixed is set; unbuildable says whether a failure under failed inputs
// still holds under the current ones.
type overBudgetSource struct {
	inputs   string
	fixed    bool
	plainErr bool
	builds   int
	asked    []string
}

func (s *overBudgetSource) builder() DocBuilder {
	return DocBuilder{Kind: "k", Plan: func(map[string]StoredDoc) ([]DocPlan, error) {
		return []DocPlan{{Key: "big", Version: 1, Inputs: s.inputs,
			Unbuildable: func(failed string) bool {
				s.asked = append(s.asked, failed)
				return failed == s.inputs
			},
			Build: func() ([]byte, error) {
				s.builds++
				switch {
				case s.fixed:
					return []byte("{}\n"), nil
				case s.plainErr:
					return nil, errors.New("disk on fire")
				}
				return nil, timelineError("query_budget_exceeded", nil)
			}}}, nil
	}}
}

// A document whose build ran out of a read budget is not built again on every
// pass: while its planner says the failure still holds, the pass skips it,
// so a tick with nothing new does not pay for a build that cannot succeed.
func TestDocCacheSkipsADocumentStillOverItsBudget(t *testing.T) {
	f := newFixture(t)
	heartbeat(t, f.db, testNow)
	src := &overBudgetSource{inputs: `{"w":1}`}
	refresh := func() (DocStats, error) { return f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow) }

	if st, err := refresh(); err == nil || src.builds != 1 || st.Built != 0 {
		t.Fatalf("first pass: %+v %v builds=%d", st, err, src.builds)
	}
	st, err := refresh()
	if err != nil || src.builds != 1 || st.Unbuildable != 1 {
		t.Fatalf("same inputs: %+v %v builds=%d, want the build skipped quietly", st, err, src.builds)
	}
	if !slices.Equal(src.asked, []string{`{"w":1}`}) {
		t.Fatalf("planner asked about %v", src.asked)
	}
	// The planner says new inputs could fit: the build is tried again.
	src.inputs = `{"w":2}`
	if _, err := refresh(); err == nil || src.builds != 2 {
		t.Fatalf("new inputs: %v builds=%d, want a new attempt", err, src.builds)
	}
	src.fixed = true
	src.inputs = `{"w":3}`
	if st, err := refresh(); err != nil || st.Built != 1 {
		t.Fatalf("fits again: %+v %v", st, err)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM doc_failures`); n != 0 {
		t.Fatalf("%d failures kept after the document was built", n)
	}
}

// Only a read budget's failure is remembered: any other failure is retried
// on the next pass.
func TestDocCacheRetriesOtherFailures(t *testing.T) {
	f := newFixture(t)
	heartbeat(t, f.db, testNow)
	src := &overBudgetSource{inputs: `{"w":1}`, plainErr: true}
	for range 2 {
		if _, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow); err == nil {
			t.Fatal("a failed build reported no error")
		}
	}
	if src.builds != 2 || len(src.asked) != 0 {
		t.Fatalf("builds=%d asked=%v, want a retry and no question", src.builds, src.asked)
	}
}

// A remembered failure of a document no plan names any more is dropped.
func TestDocCacheForgetsFailuresOfUnplannedDocuments(t *testing.T) {
	f := newFixture(t)
	heartbeat(t, f.db, testNow)
	src := &overBudgetSource{inputs: `{"w":1}`}
	_, _ = f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow)
	if n := count(t, f.db, `SELECT COUNT(*) FROM doc_failures`); n != 1 {
		t.Fatalf("failures = %d, want 1", n)
	}
	empty := DocBuilder{Kind: "k", Plan: func(map[string]StoredDoc) ([]DocPlan, error) { return nil, nil }}
	if _, err := f.db.RefreshDocs([]DocBuilder{empty}, testNow.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM doc_failures`); n != 0 {
		t.Fatalf("failures = %d after the document left the plan", n)
	}
}

// The session lists' history mark is read on every pass: it must find the
// trace's rowid bounds from the table's ends, not by walking an index of
// every trace row.
func TestHistoryMarkReadsTheTraceBoundsOnly(t *testing.T) {
	f := newFixture(t)
	plan := strings.Join(queryPlan(t, f.db.sql, historyMarkQuery), "\n")
	if strings.Contains(plan, "SCAN trace") {
		t.Fatalf("history mark plan:\n%s", plan)
	}
	mustExec(t, f.db, `INSERT INTO trace(file_key,offset,ts_ns,session_id,run_id,source,lms,line) VALUES('a',1,5,'s','','hook',0,x''),('a',2,1,'s','','hook',0,x''),('b',1,9,'s','','hook',0,x'')`)
	mark, err := f.db.HistoryMark()
	if err != nil || !strings.HasSuffix(mark, "/1:3:0") {
		t.Fatalf("mark = %q, %v; want the trace's rowid bounds 1:3", mark, err)
	}
}

func TestDocCacheIdleWriteCounts(t *testing.T) {
	f := newFixture(t)
	heartbeat(t, f.db, testNow)
	src := &docSource{kind: "current", docs: map[string]string{}, body: func(string) []byte { return []byte("{}\n") }}
	for i := range 16 {
		src.docs[strconv.Itoa(i)] = "{}"
	}
	big := &overBudgetSource{inputs: "{}"}
	builders := []DocBuilder{src.builder(), big.builder()}
	if st, err := f.db.RefreshDocs(builders, testNow); err == nil || st.Built != 16 {
		t.Fatalf("initial documents: %+v, %v", st, err)
	}
	for _, newer := range []bool{false, true} {
		if newer {
			heartbeat(t, f.db, testNow.Add(time.Second))
		}
		mustExec(t, f.db, "PRAGMA wal_checkpoint(TRUNCATE)")
		before := count(t, f.db, "SELECT total_changes()")
		st, err := f.db.RefreshDocs(builders, testNow)
		if err != nil || st.Kept != 16 || st.Unbuildable != 1 {
			t.Fatalf("idle refresh: %+v, %v", st, err)
		}
		writes := count(t, f.db, "SELECT total_changes()") - before
		var busy, frames, checkpointed int
		if err := f.db.sql.QueryRow("PRAGMA wal_checkpoint(PASSIVE)").Scan(&busy, &frames, &checkpointed); err != nil || busy != 0 || checkpointed != frames {
			t.Fatalf("checkpoint: busy=%d frames=%d checkpointed=%d err=%v", busy, frames, checkpointed, err)
		}
		t.Logf("newer heartbeat=%t: kept=%d failures=%d row writes=%d WAL frames=%d", newer, st.Kept, st.Unbuildable, writes, frames)
		wantWrites := 0
		if newer {
			wantWrites = st.Kept
		}
		if writes != wantWrites {
			t.Errorf("newer heartbeat=%t: got %d row writes, want %d", newer, writes, wantWrites)
		}
	}
}

func TestDocCacheFailureReconciliationRollsBackWithDocuments(t *testing.T) {
	f := newFixture(t)
	heartbeat(t, f.db, testNow)
	src := &overBudgetSource{inputs: "old"}
	if _, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow); err == nil {
		t.Fatal("expected an over-budget build")
	}
	src.fixed, src.inputs = true, "new"
	mustExec(t, f.db, "CREATE TRIGGER fail_insert BEFORE INSERT ON doc_cache BEGIN SELECT RAISE(ABORT,'fixture fault'); END")
	if _, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow); err == nil || !strings.Contains(err.Error(), "fixture fault") {
		t.Fatalf("expected injected failure: %v", err)
	}
	if n := count(t, f.db, "SELECT COUNT(*) FROM doc_failures WHERE inputs='old'"); n != 1 {
		t.Fatalf("document rollback lost the remembered failure")
	}
	mustExec(t, f.db, "DROP TRIGGER fail_insert")
	if st, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow); err != nil || st.Built != 1 {
		t.Fatalf("retry: %+v, %v", st, err)
	}
	if n := count(t, f.db, "SELECT COUNT(*) FROM doc_failures"); n != 0 {
		t.Fatal("retry kept the obsolete failure")
	}
}
