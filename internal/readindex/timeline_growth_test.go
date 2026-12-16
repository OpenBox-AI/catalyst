package readindex

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// countingTraceFile is a lineFile over path whose rows go straight into the
// trace table (a duplicate offset fails the insert), calling during after
// each stored row.
func countingTraceFile(f *fixture, key, path string, during func(n int) error) lineFile {
	n := 0
	return lineFile{source: tracePrefix + key, path: path, clear: f.db.clearTrace(key), row: func(tx *sql.Tx, off int64, line []byte) error {
		if _, err := tx.Exec(`INSERT INTO trace(file_key,offset,ts_ns,session_id,run_id,source,lms,line) VALUES(?,?,1,'native','','hook',0,?)`, key, off, encodeLine(line)); err != nil {
			return err
		}
		n++
		return during(n)
	}}
}

// Hooks append to today's trace while the ingester reads it. The pass keeps
// what the file held when it was opened and leaves the growth for the next
// pass, which picks it up: nothing lost, nothing stored twice, and a busy
// file never keeps the ingest from committing.
func TestTraceIngestCommitsThePrefixWhileAHookAppends(t *testing.T) {
	f := newFixture(t)
	const key = "trace-2026-11-11.jsonl"
	path := filepath.Join(f.src.TraceDir, key)
	first := traceLine(testNow, "s1", "hook.in") + "\n" + traceLine(testNow, "s1", "hook.out") + "\n"
	appendFile(t, path, first)
	more := traceLine(testNow, "s1", "gate.verdict") + "\n" + traceLine(testNow, "s1", "hook.in") + "\n"
	appended := false
	lf := countingTraceFile(f, key, path, func(int) error {
		if !appended {
			appended = true
			appendFile(t, path, more)
		}
		return nil
	})
	if err := f.db.ingestTraceFile(lf, cursor{}, false); err != nil {
		t.Fatalf("an append during the pass failed it: %v", err)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace`); n != 2 {
		t.Fatalf("rows after the first pass = %d, want the 2 lines the file held when opened", n)
	}
	known, err := f.db.cursorsWithPrefix(tracePrefix)
	if err != nil {
		t.Fatal(err)
	}
	cur := known[tracePrefix+key]
	if cur.size != int64(len(first)) || cur.offset != int64(len(first)) {
		t.Fatalf("cursor = %+v, want the open-time size %d", cur, len(first))
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged(fi, cur, true) {
		t.Fatal("the next pass would skip the file: its cursor hides the growth")
	}
	lf = countingTraceFile(f, key, path, func(int) error { return nil })
	if err := f.db.ingestTraceFile(lf, cur, true); err != nil {
		t.Fatalf("the next pass: %v", err)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace`); n != 4 {
		t.Fatalf("rows after the next pass = %d, want all 4 lines once", n)
	}
}

// A file that shrinks while it is read was rewritten, not appended to: the
// pass fails and commits nothing.
func TestTraceIngestRollsBackAShrinkDuringThePass(t *testing.T) {
	f := newFixture(t)
	const key = "trace-2026-11-11.jsonl"
	path := filepath.Join(f.src.TraceDir, key)
	appendFile(t, path, strings.Repeat(traceLine(testNow, "s1", "hook.in")+"\n", 3))
	lf := countingTraceFile(f, key, path, func(n int) error {
		if n == 1 {
			return os.Truncate(path, 10)
		}
		return nil
	})
	if err := f.db.ingestTraceFile(lf, cursor{}, false); err == nil {
		t.Fatal("a file truncated during the pass was committed")
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace`); n != 0 {
		t.Fatalf("a failed pass committed %d rows", n)
	}
	if known, _ := f.db.cursorsWithPrefix(tracePrefix); len(known) != 0 {
		t.Fatalf("a failed pass wrote a cursor: %+v", known)
	}
}
