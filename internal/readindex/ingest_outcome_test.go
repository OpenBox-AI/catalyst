package readindex

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// A pass that cannot read one source still stored every other one; when that
// source is a trace file it also published readiness and the heartbeat. Its
// error says which kind it is, apart from a store that failed, so a caller
// can keep the store open and run what follows a completed pass.
func TestIngestSourceErrorsAreNotStoreFailures(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode")
	}
	f := newFixture(t)
	f.src.Heartbeat = true
	appendN(t, f.storeDir, "s1", 0, 1, testNow.Add(-time.Hour))
	if err := os.MkdirAll(f.src.TraceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.src.TraceDir, "trace-2026-11-10.jsonl.gz"), []byte("not gzip"), 0o600); err != nil {
		t.Fatal(err)
	}
	ran, err := f.db.Ingest(f.src, testNow)
	if !ran || err == nil {
		t.Fatalf("ran=%v err=%v; want a pass that reports the unreadable trace", ran, err)
	}
	if StoreFailed(err) || !PassComplete(err) {
		t.Fatalf("an unreadable trace file reads as storeFailed=%v complete=%v: %v", StoreFailed(err), PassComplete(err), err)
	}
	if at, ok := f.db.Heartbeat(); !ok || !at.Equal(testNow) {
		t.Fatalf("heartbeat = %v %v; the pass completed", at, ok)
	}

	// An unreadable findings file holds back folding: the pass did not
	// complete, but the store did not fail either.
	findings := filepath.Join(f.src.FindingsDir, "s1.jsonl")
	appendN(t, f.storeDir, "s1", 1, 1, testNow.Add(-time.Hour))
	if err := os.Chmod(findings, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(findings, 0o600) })
	_, err = f.db.Ingest(f.src, testNow.Add(time.Second))
	if err == nil || StoreFailed(err) || PassComplete(err) {
		t.Fatalf("an unreadable findings file reads as storeFailed=%v complete=%v: %v", StoreFailed(err), PassComplete(err), err)
	}
	if at, _ := f.db.Heartbeat(); !at.Equal(testNow) {
		t.Fatalf("heartbeat moved to %v on a pass that did not complete", at)
	}
	if !PassComplete(nil) || StoreFailed(nil) {
		t.Fatal("a clean pass must read as complete")
	}
}

// A read verb's own ingest (no daemon) deletes the journals it has fully
// ingested, at most once a minute, and never writes the heartbeat.
func TestReadIngestRetiresJournalsAtMostOncePerMinute(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Dir(f.src.EnforcementPath)
	segment := func(day time.Time, n int) string {
		p := filepath.Join(dir, "enforcements-"+day.Format(time.DateOnly)+".jsonl")
		appendFile(t, p, enforcementLine(day, n)+"\n")
		setMtime(t, p, testNow.Add(-2*time.Hour))
		return p
	}
	read := func(now time.Time) ReadState {
		t.Helper()
		db, _, st, err := OpenForRead(f.home, f.src, now, IngestIfStale)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, ok := db.Heartbeat(); ok {
			t.Fatal("a read verb's ingest wrote the heartbeat")
		}
		return st
	}
	first := segment(testNow.AddDate(0, 0, -1), 1)
	if st := read(testNow); !st.Ingested || st.Retired != 1 {
		t.Fatalf("read state %+v; want an ingest that retired one journal", st)
	}
	if exists(first) {
		t.Fatal("a read's ingest left an ingested, idle journal of a past day")
	}
	second := segment(testNow.AddDate(0, 0, -2), 2)
	if st := read(testNow.Add(30 * time.Second)); st.Retired != 0 || !exists(second) {
		t.Fatalf("journals were retired again within a minute: %+v", st)
	}
	if st := read(testNow.Add(61 * time.Second)); st.Retired != 1 || exists(second) {
		t.Fatalf("a read a minute on did not retire the journal: %+v", st)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM enforcements`); n != 2 {
		t.Fatalf("stored enforcement rows = %d, want 2", n)
	}
}

// Migration backups are pruned once they are older than the retention
// window, as the content they copy would have been.
func TestRetireJournalsIfDuePrunesOldMigrationBackups(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Dir(Path(f.home))
	stamp := func(at time.Time) string { return strconv.FormatInt(at.UnixNano(), 10) }
	old, recent := testNow.AddDate(0, 0, -30), testNow.Add(-time.Hour)
	gone := []string{"openbox.db.bak-" + stamp(old), "index-backup-" + stamp(old) + ".db"}
	kept := []string{"openbox.db.bak-" + stamp(recent), "index-backup-" + stamp(recent) + ".db", "openbox.db.bak-unknown", "index-backup-notes.txt"}
	for _, name := range append(append([]string{}, gone...), kept...) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("backup"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.db.RetireJournalsIfDue(f.src, testNow); err != nil {
		t.Fatal(err)
	}
	for _, name := range gone {
		if exists(filepath.Join(dir, name)) {
			t.Errorf("%s, older than the retention window, was kept", name)
		}
	}
	for _, name := range kept {
		if !exists(filepath.Join(dir, name)) {
			t.Errorf("%s was deleted", name)
		}
	}
	if !exists(Path(f.home)) {
		t.Fatal("the store itself was deleted")
	}
}
