package readindex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// withTraceChunks makes every trace commit hold chunk bytes at most and every
// pass stop after its first commit once budget is spent.
func withTraceChunks(t *testing.T, chunk int64, budget time.Duration) {
	t.Helper()
	oldChunk, oldBudget := traceChunkBytes, traceIngestBudget
	traceChunkBytes, traceIngestBudget = chunk, budget
	t.Cleanup(func() { traceChunkBytes, traceIngestBudget = oldChunk, oldBudget })
}

// A cold trace file too large for one pass is ingested over several: each
// pass commits what it read in chunks, its cursor recording the offset and
// the hash of the consumed prefix, and the next pass continues from there.
// Nothing is read twice into the store and nothing is lost.
func TestLargeTraceFileIngestResumesAcrossPasses(t *testing.T) {
	f := newFixture(t)
	withTraceChunks(t, 1, 0) // one line per pass
	day := testNow.AddDate(0, 0, -3)
	key := "trace-" + day.Format(time.DateOnly) + ".jsonl"
	path := filepath.Join(f.src.TraceDir, key)
	const lines = 5
	for i := range lines {
		appendFile(t, path, traceLine(day.Add(time.Duration(i)*time.Second), "s1", "hook.in")+"\n")
	}
	var last int64
	for pass := 1; pass <= lines; pass++ {
		ran, err := f.db.Ingest(f.src, testNow)
		if !ran {
			t.Fatalf("pass %d did not run", pass)
		}
		if n := count(t, f.db, `SELECT COUNT(*) FROM trace WHERE file_key=?`, key); n != pass {
			t.Fatalf("pass %d: %d rows stored, want %d", pass, n, pass)
		}
		cur := f.cursor(t, tracePrefix+key)
		if cur.offset <= last {
			t.Fatalf("pass %d made no progress: offset %d", pass, cur.offset)
		}
		last = cur.offset
		done := pass == lines
		if done != (err == nil) {
			t.Fatalf("pass %d: err = %v; only the pass that reaches the end succeeds", pass, err)
		}
		fi, statErr := os.Stat(path)
		if statErr != nil {
			t.Fatal(statErr)
		}
		if unchanged(fi, cur, true) != done {
			t.Fatalf("pass %d: the next pass would skip=%v the file", pass, !done)
		}
	}
	if n := count(t, f.db, `SELECT COUNT(DISTINCT offset) FROM trace WHERE file_key=?`, key); n != lines {
		t.Fatalf("%d distinct rows, want %d", n, lines)
	}
}

// A file rewritten between two passes of a resumed ingest (same size, other
// bytes in the consumed prefix) fails the prefix check: its rows restart
// from the top instead of continuing on top of bytes that changed.
func TestResumedTraceIngestRestartsAfterARewrite(t *testing.T) {
	f := newFixture(t)
	withTraceChunks(t, 1, 0)
	day := testNow.AddDate(0, 0, -3)
	key := "trace-" + day.Format(time.DateOnly) + ".jsonl"
	path := filepath.Join(f.src.TraceDir, key)
	var body strings.Builder
	for i := range 4 {
		body.WriteString(traceLine(day.Add(time.Duration(i)*time.Second), "s1", "hook.in") + "\n")
	}
	appendFile(t, path, body.String())
	for range 2 {
		_, _ = f.db.Ingest(f.src, testNow)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace WHERE session_id='s1'`); n != 2 {
		t.Fatalf("%d rows after two passes, want 2", n)
	}
	// Same length, other session: the consumed prefix changed.
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(body.String(), `"s1"`, `"s2"`)), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 6 {
		_, _ = f.db.Ingest(f.src, testNow)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace WHERE session_id='s1'`); n != 0 {
		t.Fatalf("%d rows of the rewritten prefix remain", n)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace WHERE session_id='s2'`); n != 4 {
		t.Fatalf("%d rows of the new content, want 4", n)
	}
}

func (f *fixture) cursor(t *testing.T, source string) cursor {
	t.Helper()
	prefix := source[:strings.Index(source, "/")+1]
	known, err := f.db.cursorsWithPrefix(prefix)
	if err != nil {
		t.Fatal(err)
	}
	cur, ok := known[source]
	if !ok {
		t.Fatalf("no cursor for %s", source)
	}
	return cur
}

// A read that needs the whole history gets it in one call, however many
// passes that takes, also when a daemon left a fresh heartbeat over a part.
func TestWholeReadContinuesPartialPasses(t *testing.T) {
	for _, heartbeat := range []bool{false, true} {
		f := newFixture(t)
		withTraceChunks(t, 1, 0) // one line per pass
		day := testNow.AddDate(0, 0, -3)
		path := filepath.Join(f.src.TraceDir, "trace-"+day.Format(time.DateOnly)+".jsonl")
		for i := range 5 {
			appendFile(t, path, traceLine(day.Add(time.Duration(i)*time.Second), "s1", "hook.in")+"\n")
		}
		if heartbeat {
			src := f.src
			src.Heartbeat = true
			if _, err := f.db.Ingest(src, testNow); err == nil {
				t.Fatal("one pass read the whole history")
			}
		}
		db, ready, _, err := OpenForWholeRead(f.home, f.src, testNow, IngestIfStale)
		if err != nil || !ready || !db.TraceComplete() {
			t.Fatalf("heartbeat %v: ready %v, err %v", heartbeat, ready, err)
		}
		if n := count(t, db, `SELECT COUNT(*) FROM trace`); n != 5 {
			t.Fatalf("heartbeat %v: %d of 5 rows", heartbeat, n)
		}
		db.Close()
	}
}

// Past its budget the same read reports the part it has as unfinished.
func TestWholeReadStopsAtItsBudget(t *testing.T) {
	f := newFixture(t)
	withTraceChunks(t, 1, 0)
	old := wholeReadBudget
	wholeReadBudget = 0
	t.Cleanup(func() { wholeReadBudget = old })
	day := testNow.AddDate(0, 0, -3)
	path := filepath.Join(f.src.TraceDir, "trace-"+day.Format(time.DateOnly)+".jsonl")
	for i := range 3 {
		appendFile(t, path, traceLine(day.Add(time.Duration(i)*time.Second), "s1", "hook.in")+"\n")
	}
	db, _, _, err := OpenForWholeRead(f.home, f.src, testNow, IngestIfStale)
	defer db.Close()
	if err == nil || db.TraceComplete() {
		t.Fatalf("an unfinished history was called complete: %v", err)
	}
}
