package readindex

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

var testNow = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

// testRecord is a valid finding record; i makes its fingerprint unique.
func testRecord(ref string, i int, at time.Time, outcome string) store.Record {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s-%d-%s", ref, i, at)))
	fp := hex.EncodeToString(sum[:])
	req := fp[:16]
	rule := "test.rule"
	return store.Record{
		V: store.RecordVersion, TS: at, SessionRef: ref, Provider: "claude-code", RequestID: req,
		Safety: map[string]any{
			"finding_id": store.FindingID(ref, "hook", rule, fp, req), "rule_id": rule,
			"corpus_version": "builtin-1", "category": "secrets", "severity": "high", "checkpoint": "tool_call",
			"mode": "enforce", "outcome": outcome, "truncated": false, "source": "hook", "fingerprint": fp,
		},
		DedupeKey: store.DedupeKey(ref, rule, fp),
	}
}

func appendN(t *testing.T, storeDir, ref string, from, n int, at time.Time) {
	t.Helper()
	var recs []store.Record
	for i := from; i < from+n; i++ {
		recs = append(recs, testRecord(ref, i, at.Add(time.Duration(i)*time.Second), "blocked"))
	}
	if err := store.AppendAll(storeDir, ref, recs); err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	home, storeDir string
	src            Sources
	db             *DB
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{home: filepath.Join(root, "home"), storeDir: filepath.Join(root, "safety")}
	f.src = Sources{
		FindingsDir:     store.FindingsDir(f.storeDir),
		EnforcementPath: filepath.Join(root, "config", "enforcements.jsonl"),
		TraceDir:        filepath.Join(root, "trace"),
		SessionDirs:     map[string]string{"claude-code": filepath.Join(root, "sessions")},
	}
	if err := os.Mkdir(f.home, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := Open(f.home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f.db = db
	return f
}

// ingest runs passes until every source is read: a slow machine can spend a
// pass's trace budget before the last file, and the next pass continues it.
func (f *fixture) ingest(t *testing.T) {
	t.Helper()
	ran, err := f.db.Ingest(f.src, testNow)
	var sources *SourceErrors
	for errors.As(err, &sources) && OnlyTraceIncomplete(sources.Err) {
		ran, err = f.db.Ingest(f.src, testNow)
	}
	if err != nil || !ran {
		t.Fatalf("ingest: ran=%v err=%v", ran, err)
	}
}

func appendFile(t *testing.T, path string, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	fh, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteString(data); err != nil {
		t.Fatal(err)
	}
	fh.Close()
}

func TestFindingsMatchReadAll(t *testing.T) {
	f := newFixture(t)
	at := testNow.Add(-time.Hour)
	for _, ref := range []string{"s1", "s2", "s3"} {
		appendN(t, f.storeDir, ref, 0, 20, at)
	}
	appendFile(t, filepath.Join(f.src.FindingsDir, "s1.jsonl"), "{not json\n")
	other, _ := json.Marshal(testRecord("s9", 1, at, "blocked"))
	appendFile(t, filepath.Join(f.src.FindingsDir, "s2.jsonl"), string(other)+"\n")
	f.ingest(t)
	recs, err := store.ReadAll(f.storeDir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := count(t, f.db, `SELECT COUNT(*) FROM findings`); got != len(recs) || got != 60 {
		t.Fatalf("rows = %d, ReadAll = %d, want 60", got, len(recs))
	}
}

func TestFindingsIncremental(t *testing.T) {
	f := newFixture(t)
	at := testNow.Add(-time.Hour)
	appendN(t, f.storeDir, "s1", 0, 60, at)
	f.ingest(t)
	appendN(t, f.storeDir, "s1", 60, 5, at)
	f.ingest(t)
	if got := count(t, f.db, `SELECT COUNT(*) FROM findings`); got != 65 {
		t.Fatalf("rows = %d, want 65", got)
	}
}

func TestReportCopyKept(t *testing.T) {
	f := newFixture(t)
	at := testNow.Add(-time.Hour)
	a := testRecord("s1", 1, at, "blocked")
	b := a
	b.TS = at.Add(time.Minute)
	b.Safety = map[string]any{}
	for k, v := range a.Safety {
		b.Safety[k] = v
	}
	b.Safety["outcome"] = "reported_false_alarm"
	if err := store.AppendAll(f.storeDir, "s1", []store.Record{a}); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendAll(f.storeDir, "s1", []store.Record{b}); err != nil {
		t.Fatal(err)
	}
	f.ingest(t)
	if got := count(t, f.db, `SELECT COUNT(*) FROM findings`); got != 2 {
		t.Fatalf("rows = %d, want 2", got)
	}
}

func enforcementLine(at time.Time, n int) string {
	return fmt.Sprintf(`{"ts":%q,"verdict":"BLOCK","session_id":"s","policy_id":"p%d"}`, at.Format(time.RFC3339Nano), n)
}

func TestPartialLineRetried(t *testing.T) {
	f := newFixture(t)
	at := testNow.Add(-time.Hour)
	third := enforcementLine(at, 3)
	appendFile(t, f.src.EnforcementPath, enforcementLine(at, 1)+"\n"+enforcementLine(at, 2)+"\n"+third[:10])
	f.ingest(t)
	if got := count(t, f.db, `SELECT COUNT(*) FROM enforcements`); got != 2 {
		t.Fatalf("rows = %d, want 2", got)
	}
	appendFile(t, f.src.EnforcementPath, third[10:]+"\n")
	f.ingest(t)
	if got := count(t, f.db, `SELECT COUNT(*) FROM enforcements`); got != 3 {
		t.Fatalf("rows = %d, want 3", got)
	}
}

func TestReplacedFileResets(t *testing.T) {
	f := newFixture(t)
	at := testNow.Add(-time.Hour)
	appendN(t, f.storeDir, "s1", 0, 10, at)
	f.ingest(t)
	if err := os.Remove(filepath.Join(f.src.FindingsDir, "s1.jsonl")); err != nil {
		t.Fatal(err)
	}
	appendN(t, f.storeDir, "s1", 100, 3, at)
	f.ingest(t)
	if got := count(t, f.db, `SELECT COUNT(*) FROM findings`); got != 3 {
		t.Fatalf("rows = %d, want 3", got)
	}
}

func TestUnchangedFileSkipped(t *testing.T) {
	f := newFixture(t)
	appendN(t, f.storeDir, "s1", 0, 10, testNow.Add(-time.Hour))
	f.ingest(t)
	// Rows already indexed are deleted behind the cursor's back: an ingest
	// that re-read the unchanged file would put them back.
	mustExec(t, f.db, `DELETE FROM findings`)
	f.ingest(t)
	if got := count(t, f.db, `SELECT COUNT(*) FROM findings`); got != 0 {
		t.Fatalf("rows = %d after an unchanged ingest, want 0 (the file was re-read)", got)
	}
}

func traceLine(at time.Time, session, stage string) string {
	return fmt.Sprintf(`{"ts":%q,"pid":1,"proc":"openbox","session_id":%q,"stage":%q}`, at.Format(time.RFC3339Nano), session, stage)
}

type traceKey struct {
	key string
	off int64
}

func traceKeys(t *testing.T, db *DB) map[traceKey]bool {
	t.Helper()
	rows, err := db.sql.Query(`SELECT file_key, offset FROM trace`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[traceKey]bool{}
	for rows.Next() {
		var k traceKey
		if err := rows.Scan(&k.key, &k.off); err != nil {
			t.Fatal(err)
		}
		out[k] = true
	}
	return out
}

func TestTraceSurvivesGzip(t *testing.T) {
	f := newFixture(t)
	day := testNow.AddDate(0, 0, -1)
	var body string
	for i := range 5 {
		body += traceLine(day.Add(time.Duration(i)*time.Minute), "sess", "hook.pre") + "\n"
	}
	plain := filepath.Join(f.src.TraceDir, "trace-"+day.Format(time.DateOnly)+".jsonl")
	appendFile(t, plain, body)
	f.ingest(t)
	before := traceKeys(t, f.db)
	if len(before) != 5 {
		t.Fatalf("rows = %d, want 5", len(before))
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write([]byte(body))
	zw.Close()
	if err := os.WriteFile(plain+".gz", buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(plain); err != nil {
		t.Fatal(err)
	}
	f.ingest(t)
	after := traceKeys(t, f.db)
	if len(after) != len(before) {
		t.Fatalf("rows after gzip = %d, want %d", len(after), len(before))
	}
	for k := range before {
		if !after[k] {
			t.Errorf("row %v lost across gzip", k)
		}
	}
}

func TestTraceIncludesLMS(t *testing.T) {
	f := newFixture(t)
	appendFile(t, filepath.Join(f.src.TraceDir, "lms", "trace-1-2.jsonl"), traceLine(testNow.Add(-time.Minute), "sess", "lms.generate")+"\n")
	f.ingest(t)
	if got := count(t, f.db, `SELECT COUNT(*) FROM trace WHERE file_key='lms/trace-1-2.jsonl' AND source='inference'`); got != 1 {
		t.Fatalf("lms rows = %d, want 1", got)
	}
}

func writeState(t *testing.T, dir, session string, updated time.Time) string {
	t.Helper()
	scope := sessionstate.Scope{Provider: "claude-code", AgentID: "agent-1", Checkout: "/work/repo", SessionID: session}
	env := map[string]any{"schema_version": sessionstate.SchemaVersion, "scope": scope, "updated_at": updated, "state": json.RawMessage(`{"n":1}`)}
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	name := scope.Key() + ".json"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := sessionstate.DecodeEntry(name, b); !ok {
		t.Fatalf("fixture state for %s does not decode", session)
	}
	return name
}

func TestSessionsTrackDirectory(t *testing.T) {
	f := newFixture(t)
	dir := f.src.SessionDirs["claude-code"]
	a := writeState(t, dir, "a", testNow.Add(-2*time.Hour))
	writeState(t, dir, "b", testNow.Add(-time.Hour))
	f.ingest(t)
	if got := count(t, f.db, `SELECT COUNT(*) FROM sessions`); got != 2 {
		t.Fatalf("rows = %d, want 2", got)
	}
	if err := os.Remove(filepath.Join(dir, a)); err != nil {
		t.Fatal(err)
	}
	f.ingest(t)
	if got := count(t, f.db, `SELECT COUNT(*) FROM sessions`); got != 1 {
		t.Fatalf("rows = %d, want 1", got)
	}
	later := testNow.Add(-time.Minute)
	writeState(t, dir, "b", later)
	f.ingest(t)
	if got := count(t, f.db, `SELECT updated_at_ns FROM sessions`); int64(got) != later.UnixNano() {
		t.Fatalf("updated_at_ns = %d, want %d", got, later.UnixNano())
	}
}

func TestConcurrentIngest(t *testing.T) {
	f := newFixture(t)
	other, err := Open(f.home)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var wg sync.WaitGroup
	for _, db := range []*DB{f.db, other} {
		wg.Add(1)
		go func(db *DB) {
			defer wg.Done()
			for range 20 {
				if _, err := db.Ingest(f.src, testNow); err != nil {
					t.Error(err)
				}
			}
		}(db)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		at := testNow.Add(-time.Hour)
		for i := range 200 {
			if err := store.AppendAll(f.storeDir, "s1", []store.Record{testRecord("s1", i, at, "blocked")}); err != nil {
				t.Error(err)
			}
		}
	}()
	wg.Wait()
	f.ingest(t)
	if got := count(t, f.db, `SELECT COUNT(*) FROM findings`); got != 200 {
		t.Fatalf("rows = %d, want 200", got)
	}
	if got := count(t, f.db, `SELECT COUNT(*) FROM (SELECT file, offset FROM findings GROUP BY 1,2 HAVING COUNT(*) > 1)`); got != 0 {
		t.Fatalf("duplicate keys = %d", got)
	}
}
