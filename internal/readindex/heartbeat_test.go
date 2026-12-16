package readindex

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
)

func TestContinuousIngestWritesHeartbeat(t *testing.T) {
	f := newFixture(t)
	if _, ok := f.db.Heartbeat(); ok {
		t.Fatal("a new index has a heartbeat")
	}
	appendN(t, f.storeDir, "sref1_a", 0, 1, testNow)
	f.ingest(t)
	if _, ok := f.db.Heartbeat(); ok {
		t.Fatal("a read verb's own ingest wrote the heartbeat")
	}
	f.src.Heartbeat = true
	f.ingest(t)
	at, ok := f.db.Heartbeat()
	if !ok || !at.Equal(testNow) {
		t.Fatalf("heartbeat = %v %v, want %v", at, ok, testNow)
	}
}

func TestFailedFoldWritesNoHeartbeat(t *testing.T) {
	f := newFixture(t)
	f.src.Heartbeat = true
	if err := os.MkdirAll(filepath.Dir(f.src.EnforcementPath), 0o700); err != nil {
		t.Fatal(err)
	}
	// A directory where the enforcement file should be fails that source.
	if err := os.Mkdir(f.src.EnforcementPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Ingest(f.src, testNow); err == nil {
		t.Fatal("ingest of an unreadable enforcement file succeeded")
	}
	if _, ok := f.db.Heartbeat(); ok {
		t.Fatal("a failed ingest wrote a heartbeat")
	}
}

// openForRead opens a second handle on the fixture's home, as a read verb in
// another process would.
func openForRead(t *testing.T, f *fixture, now time.Time, mode ReadMode) (*DB, bool, ReadState) {
	t.Helper()
	db, ready, st, err := OpenForRead(f.home, f.src, now, mode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, ready, st
}

func TestOpenForReadSkipsIngestWhileHeartbeatIsFresh(t *testing.T) {
	f := newFixture(t)
	f.src.Heartbeat = true
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	appendFile(t, path, timelineLine(t, timelineTestScope, "one", "first"))
	f.ingest(t)
	appendFile(t, path, timelineLine(t, timelineTestScope, "two", "second"))

	db, ready, st := openForRead(t, f, testNow.Add(HeartbeatFresh-time.Second), IngestIfStale)
	if !ready || st.Ingested || st.Stale {
		t.Fatalf("fresh heartbeat: ready=%v state=%+v", ready, st)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM trace`); n != 1 {
		t.Fatalf("a fresh heartbeat still ingested: %d trace rows", n)
	}
	// The ingester's last result is what a reader that skipped ingest sees.
	if _, list, err := db.ReadTimeline(context.Background(), f.src.TraceDir, timelineTestScope, "", timeline.Filters{}, "", false); err != nil || list.Page.Total != 1 {
		t.Fatalf("timeline without ingest: %+v %v", list.Page, err)
	}
}

func TestOpenForReadIngestsWhenHeartbeatIsStale(t *testing.T) {
	f := newFixture(t)
	f.src.Heartbeat = true
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	appendFile(t, path, timelineLine(t, timelineTestScope, "one", "first"))
	f.ingest(t)
	appendFile(t, path, timelineLine(t, timelineTestScope, "two", "second"))

	later := testNow.Add(HeartbeatFresh + time.Second)
	f.src.Heartbeat = false // as a read verb passes it
	db, ready, st := openForRead(t, f, later, IngestIfStale)
	if !ready || !st.Ingested || st.Stale {
		t.Fatalf("stale heartbeat: ready=%v state=%+v", ready, st)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM trace`); n != 2 {
		t.Fatalf("stale read did not ingest: %d trace rows", n)
	}
	// The next read must ingest again: a reader's ingest is not a heartbeat.
	if at, _ := db.Heartbeat(); !at.Equal(testNow) {
		t.Fatalf("heartbeat after a reader's ingest = %v", at)
	}
}

func TestOpenForReadNoIngestNeverWrites(t *testing.T) {
	f := newFixture(t)
	f.src.Heartbeat = true
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	appendFile(t, path, timelineLine(t, timelineTestScope, "one", "first"))
	f.ingest(t)
	appendFile(t, path, timelineLine(t, timelineTestScope, "two", "second"))
	before := dumpMeta(t, f.db)

	db, ready, st := openForRead(t, f, testNow.Add(time.Hour), NoIngest)
	if !ready || st.Ingested || !st.Stale || !st.AsOf.Equal(testNow) {
		t.Fatalf("no-ingest stale read: ready=%v state=%+v", ready, st)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM trace`); n != 1 {
		t.Fatalf("--no-ingest ingested: %d trace rows", n)
	}
	if after := dumpMeta(t, db); after != before {
		t.Fatalf("--no-ingest wrote meta:\n%s\n---\n%s", before, after)
	}
}

func TestOpenForReadNoIngestOnANeverIngestedIndex(t *testing.T) {
	f := newFixture(t)
	_, ready, st := openForRead(t, f, testNow, NoIngest)
	if ready || !st.Stale || !st.AsOf.IsZero() {
		t.Fatalf("never-ingested index: ready=%v state=%+v", ready, st)
	}
}

func TestOpenForReadForceIngestsDespiteFreshHeartbeat(t *testing.T) {
	f := newFixture(t)
	f.src.Heartbeat = true
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	appendFile(t, path, timelineLine(t, timelineTestScope, "one", "first"))
	f.ingest(t)
	appendFile(t, path, timelineLine(t, timelineTestScope, "two", "second"))

	db, _, st := openForRead(t, f, testNow.Add(time.Second), ForceIngest)
	if !st.Ingested {
		t.Fatalf("forced read did not ingest: %+v", st)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM trace`); n != 2 {
		t.Fatalf("forced read: %d trace rows", n)
	}
}

func TestUnchangedIngestOpensNoFile(t *testing.T) {
	f := newFixture(t)
	f.src.AlignmentDir = filepath.Join(filepath.Dir(f.src.TraceDir), "alignment")
	appendN(t, f.storeDir, "sref1_a", 0, 2, testNow)
	appendFile(t, f.src.EnforcementPath, `{"ts":"2026-11-11T11:00:00Z","verdict":"block","findings":[]}`+"\n")
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-a.jsonl"), timelineLine(t, timelineTestScope, "one", "first"))
	appendFile(t, filepath.Join(f.src.TraceDir, "lms", "trace-lms.jsonl"), timelineLine(t, timelineTestScope, "two", "lms"))
	f.ingest(t)

	var opens atomic.Int64
	old := openSource
	openSource = func(name string) (*os.File, error) {
		opens.Add(1)
		return old(name)
	}
	t.Cleanup(func() { openSource = old })
	f.ingest(t)
	if n := opens.Load(); n != 0 {
		t.Fatalf("an unchanged ingest opened %d files", n)
	}
}

func TestCurrentSessionsSeeWritesTheIndexHasNotIngested(t *testing.T) {
	f := newFixture(t)
	dir := f.src.SessionDirs["claude-code"]
	gone := writeState(t, dir, "gone", testNow.Add(-3*time.Hour))
	kept := writeState(t, dir, "kept", testNow.Add(-2*time.Hour))
	changed := writeState(t, dir, "changed", testNow.Add(-time.Hour))
	f.ingest(t)

	if err := os.Remove(filepath.Join(dir, gone)); err != nil {
		t.Fatal(err)
	}
	writeState(t, dir, "changed", testNow.Add(time.Minute))
	added := writeState(t, dir, "added", testNow.Add(2*time.Minute))

	rows, err := f.db.CurrentSessions("claude-code", dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.File)
	}
	want := []string{added, changed, kept}
	if len(got) != len(want) {
		t.Fatalf("sessions = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sessions = %v, want %v", got, want)
		}
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM sessions`); n != 3 {
		t.Fatalf("reading current sessions wrote the index: %d rows", n)
	}
}

func dumpMeta(t *testing.T, db *DB) string {
	t.Helper()
	rows, err := db.sql.Query(`SELECT key, value FROM meta ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := ""
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			t.Fatal(err)
		}
		out += k + "=" + v + "\n"
	}
	return out
}
