package readindex

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func timelineMeta(t *testing.T, d *DB, key string) string {
	t.Helper()
	var value string
	if err := d.sql.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

var timelineTestScope = "sref1_" + strings.Repeat("a", 64)

func timelineLine(t *testing.T, scope, invocation, body string) string {
	t.Helper()
	r := trace.ActivityRecord("tool", "hook", testNow)
	r.TS = testNow
	r.Provider = "codex"
	r.SessionRef = scope
	r.SessionID = "same-native"
	r.HookInvocationID = invocation
	field := trace.CaptureField(body, true, true)
	r.Activity.Content = map[string]trace.ContentAvailability{"input": field.Availability()}
	r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": field}}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func TestTimelineSnapshotFrozenRowsAndExpiry(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	appendFile(t, path, timelineLine(t, timelineTestScope, "one", "first"))
	f.ingest(t)
	s, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rows) != 1 {
		t.Fatalf("rows: %d", len(s.Rows))
	}
	appendFile(t, path, timelineLine(t, timelineTestScope, "two", "late"))
	f.ingest(t)
	old, err := f.db.ReadSnapshot(ctx, timelineTestScope, s.Encoded)
	if err != nil || len(old.Rows) != 1 || old.Rows[0].EvidenceID != s.Rows[0].EvidenceID || old.Encoded != s.Encoded {
		t.Fatalf("snapshot drift: %+v %v", old, err)
	}
	fresh, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil || len(fresh.Rows) != 2 {
		t.Fatalf("fresh: %+v %v", fresh, err)
	}
	if err := os.WriteFile(path, []byte(timelineLine(t, timelineTestScope, "one", "other")), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ingest(t)
	if _, err = f.db.ReadSnapshot(ctx, timelineTestScope, s.Encoded); TimelineErrorCode(err) != "snapshot_expired" {
		t.Fatalf("expiry: %v", err)
	}
}

func TestTimelineTokenStrictValidation(t *testing.T) {
	f := newFixture(t)
	f.ingest(t)
	ctx := context.Background()
	s, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{"bad", strings.Repeat("x", 4097), s.Encoded + "=", base64.RawURLEncoding.EncodeToString([]byte(`{"version":1,"watermark":9223372036854775808}`))} {
		if _, err := f.db.ReadSnapshot(ctx, timelineTestScope, tok); TimelineErrorCode(err) != "invalid_snapshot" {
			t.Fatalf("accepted invalid token: %v", err)
		}
	}
	for name, edit := range map[string]func(*SnapshotToken){
		"negative":   func(x *SnapshotToken) { x.Watermark = -1 },
		"future":     func(x *SnapshotToken) { x.Watermark++ },
		"scope":      func(x *SnapshotToken) { x.SessionRef = "sref1_" + strings.Repeat("b", 64) },
		"version":    func(x *SnapshotToken) { x.Version++ },
		"projection": func(x *SnapshotToken) { x.ProjectionVersion++ },
	} {
		t.Run(name, func(t *testing.T) {
			tok := s.Boundary
			edit(&tok)
			raw, _ := json.Marshal(tok)
			encoded := base64.RawURLEncoding.EncodeToString(raw)
			if _, err := f.db.ReadSnapshot(ctx, timelineTestScope, encoded); TimelineErrorCode(err) != "invalid_snapshot" {
				t.Fatalf("invalid token accepted: %v", err)
			}
		})
	}
}

func TestTimelineSnapshotRequiresCurrentSuccessfulRefresh(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.db.ReadSnapshot(ctx, timelineTestScope, ""); TimelineErrorCode(err) != "index_unavailable" {
		t.Fatal(err)
	}
	f.ingest(t)
	s, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil {
		t.Fatal(err)
	}
	appendFile(t, filepath.Join(f.src.TraceDir, "broken.jsonl.gz"), "not gzip")
	if _, err = f.db.Ingest(f.src, testNow); err == nil {
		t.Fatal("expected refresh error")
	}
	if !f.db.IngestedOnce() {
		t.Fatal("changed legacy partial readiness")
	}
	if _, err = f.db.ReadSnapshot(ctx, timelineTestScope, ""); TimelineErrorCode(err) != "index_unavailable" {
		t.Fatal(err)
	}
	if _, err = f.db.ReadSnapshot(ctx, timelineTestScope, s.Encoded); err != nil {
		t.Fatalf("existing snapshot lost: %v", err)
	}
}

func TestTimelineEvidenceExactScopeAndAmbiguousLinks(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	other := "sref1_" + strings.Repeat("b", 64)
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	appendFile(t, path, timelineLine(t, timelineTestScope, "shared", "own")+timelineLine(t, other, "shared", "other")+timelineLine(t, "", "shared", "ambiguous")+timelineLine(t, timelineTestScope, "unique", "own2")+timelineLine(t, "", "unique", "linked")+traceLine(testNow, "same-native", "hook.in")+"\n")
	f.ingest(t)
	s, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rows) != 3 {
		t.Fatalf("scope rows: %d", len(s.Rows))
	}
	var contents []string
	err = f.db.VisitEvidence(ctx, f.src.TraceDir, s, func(row EvidenceRow) error {
		b, _ := json.Marshal(row.Record)
		contents = append(contents, string(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(contents, ""), "ambiguous") || strings.Contains(strings.Join(contents, ""), `"value":"other"`) {
		t.Fatal("foreign content admitted")
	}
}

func TestTimelineEvidenceLargeDigestGzipAndReleasedTransaction(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	body := timelineLine(t, timelineTestScope, "one", strings.Repeat("x", 20<<10)) + timelineLine(t, timelineTestScope, "two", strings.Repeat("y", 20<<10))
	appendFile(t, path, body)
	f.ingest(t)
	s, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	zw := gzip.NewWriter(&compressed)
	zw.Write([]byte(body))
	zw.Close()
	os.WriteFile(path+".gz", compressed.Bytes(), 0o600)
	os.Remove(path)
	f.ingest(t)
	n := 0
	err = f.db.VisitEvidence(ctx, f.src.TraceDir, s, func(row EvidenceRow) error {
		n++
		writeCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_, e := f.db.sql.ExecContext(writeCtx, `INSERT OR REPLACE INTO meta VALUES('readback_writer','ok')`)
		return e
	})
	if err != nil || n != 2 {
		t.Fatalf("readback/lock: %d %v", n, err)
	}
	// Same logical key and offset, altered body bytes in the store.
	mustExec(t, f.db, `UPDATE bodies SET data=?`, encodeLine([]byte(strings.Repeat("z", 20<<10))))
	if err = f.db.VisitEvidence(ctx, f.src.TraceDir, s, func(EvidenceRow) error { return nil }); TimelineErrorCode(err) != "evidence_unreadable" {
		t.Fatalf("digest mismatch: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err = f.db.VisitEvidence(cancelled, f.src.TraceDir, s, func(EvidenceRow) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}

func oldTimelineIndex(t *testing.T, version string) (string, *DB) {
	t.Helper()
	home := t.TempDir()
	d, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, d, `DROP TABLE trace`)
	mustExec(t, d, `CREATE TABLE trace(file_key TEXT NOT NULL, offset INTEGER NOT NULL, ts_ns INTEGER NOT NULL, session_id TEXT NOT NULL, run_id TEXT NOT NULL, source TEXT NOT NULL, lms INTEGER NOT NULL, line BLOB NOT NULL, PRIMARY KEY(file_key, offset))`)
	mustExec(t, d, `INSERT INTO trace VALUES('old.jsonl',0,1,'native','','hook',0,'{}')`)
	mustExec(t, d, `INSERT INTO cursors VALUES('trace/old.jsonl',1,3,1,3,'hash'),('unrelated',1,2,1,2,'hash')`)
	mustExec(t, d, `INSERT INTO rollup_days VALUES('2020-01-01')`)
	mustExec(t, d, `INSERT INTO rollup_rules(utc_day,kind,rule,blocked,allowed_once,allowed_always,false_alarm,real_attack,category,last_ts_ns) VALUES('2020-01-01','safety','keep',7,0,0,0,0,'',1)`)
	mustExec(t, d, `INSERT OR REPLACE INTO meta VALUES('schema_version',?),('ingested_once','1')`, version)
	return home, d
}

// A store from a version this openbox has no upgrade for keeps every raw
// row, cursor and rollup, and is not backed up: the open fails instead.
func TestTimelineMigrationRefusesUnknownVersionsKeepingRows(t *testing.T) {
	for _, version := range []string{"3", "7", "10"} {
		t.Run(version, func(t *testing.T) {
			home, d := oldTimelineIndex(t, version)
			d.Close()
			if d, err := Open(home); err == nil {
				d.Close()
				t.Fatal("an unknown older store was opened")
			}
			raw, err := sql.Open("sqlite", storeURI(t, Path(home))+"mode=ro")
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			d = &DB{sql: raw}
			if timelineMeta(t, d, "schema_version") != version {
				t.Fatal("the refused store's schema version changed")
			}
			for q, want := range map[string]int{
				`SELECT COUNT(*) FROM trace`:                                  1,
				`SELECT COUNT(*) FROM cursors WHERE source='trace/old.jsonl'`: 1,
				`SELECT COUNT(*) FROM cursors WHERE source='unrelated'`:       1,
				`SELECT blocked FROM rollup_rules WHERE rule='keep'`:          7,
				`SELECT COUNT(*) FROM rollup_days`:                            1,
			} {
				if got := count(t, d, q); got != want {
					t.Fatalf("%s: %d != %d", q, got, want)
				}
			}
			if backups, _ := filepath.Glob(Path(home) + ".bak-*"); len(backups) != 0 {
				t.Fatalf("backups: %v", backups)
			}
		})
	}
}

// knownOldStore is a store at the version before this one, which upgrades.
func knownOldStore(t *testing.T) (string, *DB) {
	t.Helper()
	home := t.TempDir()
	d, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, d, `INSERT INTO trace(file_key,offset,ts_ns,session_id,run_id,source,lms,line) VALUES('old.jsonl',0,1,'native','','hook',0,'{}')`)
	mustExec(t, d, `UPDATE meta SET value=? WHERE key='schema_version'`, strconv.Itoa(docCacheUpgradeFrom))
	return home, d
}

func TestTimelineMigrationBackupFailureLeavesOldIndex(t *testing.T) {
	home, d := knownOldStore(t)
	defer d.Close()
	if err := migrate(d.sql, filepath.Join(home, "missing", "index.db")); err == nil {
		t.Fatal("backup failure accepted")
	}
	if timelineMeta(t, d, "schema_version") != strconv.Itoa(docCacheUpgradeFrom) || count(t, d, `SELECT COUNT(*) FROM trace`) != 1 {
		t.Fatal("failed backup mutated index")
	}
}

func TestTimelineMigrationConcurrentAndReopen(t *testing.T) {
	home, d := knownOldStore(t)
	d.Close()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, e := Open(home)
			if d != nil {
				d.Close()
			}
			errs <- e
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	d, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	id := timelineMeta(t, d, "timeline_cache_id")
	d.Close()
	d, err = Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if timelineMeta(t, d, "timeline_cache_id") != id {
		t.Fatal("reopen rotated cache identity")
	}
}

func TestTimelineSnapshotEpochMutationAndRollback(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	line := func(stage string) string { return traceLine(testNow, "native", stage) + "\n" }
	body := line("first") + line("middle") + line("last")
	appendFile(t, path, body)
	f.ingest(t)
	epoch := timelineMeta(t, f.db, "timeline_trace_epoch")
	if epoch != "0" {
		t.Fatal("first file invalidated snapshots")
	}
	appendFile(t, path, line("append"))
	f.ingest(t)
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-b.jsonl"), line("new"))
	f.ingest(t)
	if timelineMeta(t, f.db, "timeline_trace_epoch") != epoch {
		t.Fatal("append or new file invalidated snapshots")
	}
	body += line("append")
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	zw.Write([]byte(body))
	zw.Close()
	if err := os.WriteFile(path+".gz", zipped.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Remove(path)
	f.ingest(t)
	if timelineMeta(t, f.db, "timeline_trace_epoch") != epoch {
		t.Fatal("identical gzip invalidated snapshots")
	}
	// A middle rewrite keeps the first line, length and every offset unchanged.
	if err := os.WriteFile(path, []byte(strings.Replace(body, "middle", "change", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, `CREATE TRIGGER reject_trace_delete BEFORE DELETE ON trace BEGIN SELECT RAISE(ABORT,'test rollback'); END`)
	if _, err := f.db.Ingest(f.src, testNow); err == nil {
		t.Fatal("expected rollback")
	}
	if timelineMeta(t, f.db, "timeline_trace_epoch") != epoch {
		t.Fatal("rolled-back mutation changed epoch")
	}
	mustExec(t, f.db, `DROP TRIGGER reject_trace_delete`)
	f.ingest(t)
	if timelineMeta(t, f.db, "timeline_trace_epoch") != "1" {
		t.Fatal("middle rewrite did not expire snapshot")
	}
	// The store is the record: a removed file keeps its rows and snapshots.
	os.Remove(path)
	os.Remove(path + ".gz")
	f.ingest(t)
	if timelineMeta(t, f.db, "timeline_trace_epoch") != "1" {
		t.Fatal("removal expired snapshots")
	}
	// Different content under the removed name replaces its rows.
	appendFile(t, path, line("reused"))
	f.ingest(t)
	if timelineMeta(t, f.db, "timeline_trace_epoch") != "2" {
		t.Fatal("replaced content did not expire snapshots")
	}
	if _, err := strconv.ParseInt(timelineMeta(t, f.db, "timeline_trace_epoch"), 10, 64); err != nil {
		t.Fatal(err)
	}
}

func TestTimelineAbsentHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "absent")
	if d, err := Open(home); err == nil || d != nil {
		t.Fatal("opened absent home")
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("recreated absent home")
	}
}

func TestTimelineSnapshotCheckDoesNotHydrateBodies(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	appendFile(t, path, timelineLine(t, timelineTestScope, "one", strings.Repeat("x", 20<<10)))
	f.ingest(t)
	s, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(path) // No refresh yet: check uses metadata, never body readback.
	status, err := f.db.CheckSnapshot(ctx, timelineTestScope, s.Encoded)
	if err != nil || !status.Valid || status.HasNewEvidence {
		t.Fatalf("metadata check: %+v %v", status, err)
	}
	appendFile(t, path, timelineLine(t, timelineTestScope, "one", strings.Repeat("x", 20<<10)))
	appendFile(t, path, timelineLine(t, "sref1_"+strings.Repeat("b", 64), "other", "other"))
	f.ingest(t)
	status, err = f.db.CheckSnapshot(ctx, timelineTestScope, s.Encoded)
	if err != nil || !status.Valid || status.HasNewEvidence {
		t.Fatalf("foreign append: %+v %v", status, err)
	}
	appendFile(t, path, timelineLine(t, timelineTestScope, "two", "new"))
	f.ingest(t)
	status, err = f.db.CheckSnapshot(ctx, timelineTestScope, s.Encoded)
	if err != nil || !status.Valid || !status.HasNewEvidence {
		t.Fatalf("own append: %+v %v", status, err)
	}
	// Replaced content resets the file's rows, which expires the snapshot.
	if err := os.WriteFile(path, []byte(timelineLine(t, timelineTestScope, "three", "replaced")), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ingest(t)
	status, err = f.db.CheckSnapshot(ctx, timelineTestScope, s.Encoded)
	if err != nil || status.Valid || !status.Expired {
		t.Fatalf("expiry: %+v %v", status, err)
	}
}

func TestTimelineEvidenceFreshRawSharesAttribution(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	for i := range 12 {
		appendFile(t, path, timelineLine(t, timelineTestScope, strconv.Itoa(i), "own"))
	}
	appendFile(t, path, timelineLine(t, "sref1_"+strings.Repeat("b", 64), "foreign", "foreign"))
	first, err := ReadFreshTimeline(ctx, f.src.TraceDir, timelineTestScope, 1)
	if err != nil || len(first.Rows) != 10 || !first.HasMore {
		t.Fatalf("fresh page: %+v %v", first, err)
	}
	second, err := ReadFreshTimeline(ctx, f.src.TraceDir, timelineTestScope, 2)
	if err != nil || len(second.Rows) != 2 || second.HasMore {
		t.Fatalf("fresh page2: %+v %v", second, err)
	}
	ids := map[string]bool{}
	for _, r := range first.Rows {
		ids[r.EvidenceID] = true
		if r.Record.SessionRef != timelineTestScope {
			t.Fatal("wrong scope")
		}
	}
	for _, r := range second.Rows {
		if ids[r.EvidenceID] {
			t.Fatal("duplicate page identity")
		}
	}
	f.ingest(t)
	s, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range first.Rows {
		found := false
		for _, indexed := range s.Rows {
			if row.EvidenceID == indexed.EvidenceID {
				found = true
			}
		}
		if !found {
			t.Fatal("raw and indexed identities differ")
		}
		if _, err = f.db.ReadEvidence(ctx, f.src.TraceDir, timelineTestScope, s.Encoded, row.EvidenceID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = f.db.ReadEvidence(ctx, f.src.TraceDir, timelineTestScope, s.Encoded, "../../outside"); TimelineErrorCode(err) != "evidence_not_found" {
		t.Fatal(err)
	}
	// Together they are the same records, without the ones it does not hold.
	names := []string{"../../outside"}
	for _, row := range s.Rows {
		names = append(names, row.EvidenceID)
	}
	together, err := f.db.ReadEvidenceRows(ctx, f.src.TraceDir, timelineTestScope, s.Encoded, names)
	if err != nil || len(together) != len(s.Rows) {
		t.Fatalf("read together: %d of %d records, %v", len(together), len(s.Rows), err)
	}
	for i, row := range together {
		alone, err := f.db.ReadEvidence(ctx, f.src.TraceDir, timelineTestScope, s.Encoded, s.Rows[i].EvidenceID)
		if err != nil || row.EvidenceID != alone.EvidenceID || !reflect.DeepEqual(row.Record, alone.Record) {
			t.Fatalf("record %d differs when read together: %v", i, err)
		}
	}
}

func TestTimelineEvidenceWeakAliasesNeverEstablishScope(t *testing.T) {
	anchor := trace.ActivityRecord("tool", "hook", testNow)
	anchor.Provider = "codex"
	anchor.SessionRef = timelineTestScope
	anchor.SessionID = "native"
	anchor.EventID = "shared-event"
	anchor.ActivityID = "shared-wire"
	for _, historical := range []bool{false, true} {
		unscoped := anchor
		unscoped.SessionRef = ""
		if historical {
			unscoped.Activity = nil
		}
		for _, native := range []string{"native", "foreign"} {
			unscoped.SessionID = native
			owners := resolveTimelineScopes([]timelineRouting{timelineRoute(anchor), timelineRoute(unscoped)})
			if owners[0] != timelineTestScope || owners[1] != "" {
				t.Fatalf("weak alias lent scope: historical=%v native=%s %v", historical, native, owners)
			}
		}
	}
}

func TestTimelineEvidenceInvocationConstraintsCannotBridge(t *testing.T) {
	anchor := trace.ActivityRecord("tool", "hook", testNow)
	anchor.Provider = "codex"
	anchor.SessionRef = timelineTestScope
	anchor.SessionID = "native"
	anchor.HookInvocationID = "immutable-invocation"
	initial := trace.Record{HookInvocationID: anchor.HookInvocationID}
	owners := resolveTimelineScopes([]timelineRouting{timelineRoute(anchor), timelineRoute(initial)})
	if owners[1] != timelineTestScope {
		t.Fatal("legitimate initial invocation support lost")
	}
	for _, foreign := range []trace.Record{{Provider: "muse", SessionID: "native", HookInvocationID: anchor.HookInvocationID}, {Provider: "codex", SessionID: "foreign", HookInvocationID: anchor.HookInvocationID}} {
		owners = resolveTimelineScopes([]timelineRouting{timelineRoute(anchor), timelineRoute(initial), timelineRoute(foreign)})
		if owners[0] != timelineTestScope || owners[1] != "" || owners[2] != "" {
			t.Fatalf("unknown intermediary bridged constraints: %v", owners)
		}
	}
}

func TestTimelineSnapshotPathnameReplacementRollsBack(t *testing.T) {
	for _, remove := range []bool{false, true} {
		t.Run(strconv.FormatBool(remove), func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
			body := timelineLine(t, timelineTestScope, "one", "first")
			appendFile(t, path, body)
			f.ingest(t)
			known, err := f.db.cursorsWithPrefix(tracePrefix)
			if err != nil {
				t.Fatal(err)
			}
			cur := known[tracePrefix+"trace-a.jsonl"]
			appendFile(t, path, body)
			stat, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			lf := lineFile{source: tracePrefix + "trace-a.jsonl", path: path, clear: f.db.clearTrace("trace-a.jsonl"), row: func(tx *sql.Tx, off int64, line []byte) error {
				if _, err := tx.Exec(`INSERT INTO trace(file_key,offset,ts_ns,session_id,run_id,source,lms,line) VALUES('trace-a.jsonl',?,1,'native','','hook',0,?)`, off, line); err != nil {
					return err
				}
				if remove {
					return os.Remove(path)
				}
				replacement := path + ".replacement"
				if err := os.WriteFile(replacement, []byte(body+body), 0o600); err != nil {
					return err
				}
				if err := os.Chtimes(replacement, stat.ModTime(), stat.ModTime()); err != nil {
					return err
				}
				return os.Rename(replacement, path)
			}}
			if err := f.db.ingestTraceFile(lf, cur, true); err == nil {
				t.Fatal("published removed/replaced pathname")
			}
			if count(t, f.db, `SELECT COUNT(*) FROM trace`) != 1 {
				t.Fatal("failed refresh committed rows")
			}
			after, err := f.db.cursorsWithPrefix(tracePrefix)
			if err != nil || after[lf.source] != cur {
				t.Fatal("failed refresh advanced cursor")
			}
		})
	}
}

func TestTimelineEvidenceDatabaseFailuresAreTyped(t *testing.T) {
	f := newFixture(t)
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-a.jsonl"), timelineLine(t, timelineTestScope, "one", "body"))
	f.ingest(t)
	mustExec(t, f.db, `UPDATE trace SET offset='invalid-integer'`)
	if _, err := f.db.ReadSnapshot(context.Background(), timelineTestScope, ""); TimelineErrorCode(err) != "index_unavailable" {
		t.Fatalf("untyped scan failure: %v", err)
	}
}

func TestTimelineQueryProjectionSearchAndLateAppend(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	for i := range 30 {
		body := "ordinary"
		if i == 28 {
			body = strings.Repeat("prefix ", 3000) + "unique-needle"
		}
		appendFile(t, path, timelineLine(t, timelineTestScope, "inv"+strconv.Itoa(i), body))
	}
	f.ingest(t)
	s, list, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, "", timeline.Filters{}, "", false)
	if err != nil || list.Page.Total != 30 || len(list.Items) != 25 {
		t.Fatalf("list: %+v %v", list.Page, err)
	}
	_, search, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, s.Encoded, timeline.Filters{Query: "unique-needle"}, "", false)
	if err != nil || search.Page.Total != 1 {
		t.Fatalf("whole-session search: %+v %v", search.Page, err)
	}
	if !search.Items[0].PreviewTruncated {
		t.Fatal("bounded list preview lost its representation truncation")
	}
	detail, err := f.db.ReadActivity(ctx, f.src.TraceDir, timelineTestScope, s.Encoded, search.Items[0].ID, trace.MaxBodyBytes)
	if err != nil || detail.Content["input"].Value == nil || !strings.Contains(*detail.Content["input"].Value, "unique-needle") {
		t.Fatalf("detail: %v", err)
	}
	appendFile(t, path, timelineLine(t, timelineTestScope, "late", "late"))
	f.ingest(t)
	_, old, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, s.Encoded, timeline.Filters{}, list.Page.NextCursor, false)
	if err != nil || old.Page.Total != 30 || len(old.Items) != 5 {
		t.Fatalf("late event changed snapshot: %+v %v", old.Page, err)
	}
	_, fresh, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, "", timeline.Filters{}, "", false)
	if err != nil || fresh.Page.Total != 31 {
		t.Fatalf("fresh count: %+v %v", fresh.Page, err)
	}
}

func TestTimelineEvidenceDetailOpensNoFile(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	body := timelineLine(t, timelineTestScope, "one", strings.Repeat("a", 20<<10)) + timelineLine(t, timelineTestScope, "two", strings.Repeat("b", 20<<10))
	appendFile(t, path, body)
	f.ingest(t)
	s, list, err := f.db.ReadTimeline(context.Background(), f.src.TraceDir, timelineTestScope, "", timeline.Filters{}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	zw := gzip.NewWriter(&compressed)
	zw.Write([]byte(body))
	zw.Close()
	os.WriteFile(path+".gz", compressed.Bytes(), 0o600)
	os.Remove(path)
	f.ingest(t)
	stats := &TimelineReadStats{}
	ctx := WithTimelineReadStats(context.Background(), stats)
	detail, err := f.db.ReadActivity(ctx, f.src.TraceDir, timelineTestScope, s.Encoded, list.Items[0].ID, trace.MaxBodyBytes)
	if err != nil || detail.Item.ID != list.Items[0].ID {
		t.Fatalf("detail: %v", err)
	}
	// Every line is read from the store: the detail opens no trace file.
	if stats.Files.Load() != 0 {
		t.Fatalf("detail opened a trace file %d times", stats.Files.Load())
	}
}

func TestTimelineEvidenceMetadataGroupingParity(t *testing.T) {
	var records []trace.Record
	for i, kind := range []string{"tool", "tool", "model", "model", "lifecycle", "observation"} {
		r := trace.ActivityRecord(kind, "hook", testNow)
		r.Provider = "codex"
		r.SessionRef = timelineTestScope
		r.HookInvocationID = "inv"
		r.TS = testNow
		r.Correlation = &trace.Correlation{ThreadID: "thread", WireActivityID: "wire"}
		if kind == "tool" {
			r.Correlation.ToolCallID = strconv.Itoa(i)
		}
		if kind == "model" {
			r.Lane = "otel"
			r.RequestID = "synthetic" + strconv.Itoa(i)
			r.Correlation.RequestIdentity = "synthetic_observation"
		}
		records = append(records, r)
	}
	unique := records[0]
	unique.HookInvocationID = "unique"
	unique.Correlation = &trace.Correlation{ToolCallID: "unique", ThreadID: "thread"}
	records = append(records, unique)
	records = append(records, trace.Record{Provider: "codex", SessionRef: timelineTestScope, HookInvocationID: "unique"}, trace.Record{Provider: "codex", SessionRef: timelineTestScope, HookInvocationID: "inv"})
	var full, metadata []timeline.Evidence
	for i, r := range records {
		e := strconv.Itoa(i)
		full = append(full, timeline.Evidence{ID: e, Record: r})
		metadata = append(metadata, timeline.Evidence{ID: e, Record: timelineRoute(r).identityRecord(timelineTestScope)})
	}
	want, err := timeline.Membership(context.Background(), timelineTestScope, full)
	if err != nil {
		t.Fatal(err)
	}
	got, err := timeline.Membership(context.Background(), timelineTestScope, metadata)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("metadata/full identity mismatch: %v %v %v", got, want, err)
	}
}

func TestTimelineHistoricalWorktreeMemberDetail(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	call := trace.ActivityRecord("tool", "hook", testNow)
	call.TS, call.Stage, call.Activity.Tool = testNow, "hook.in", "Bash"
	call.Provider, call.SessionRef, call.HookInvocationID = "codex", timelineTestScope, "inv"
	call.Correlation = &trace.Correlation{ThreadID: "native-thread", ToolCallID: "call"}
	member := call
	member.Stage = timeline.WorktreeMemberStage
	member.Correlation = &trace.Correlation{ToolCallID: "call"}
	orphan := member
	orphan.HookInvocationID = "another"
	orphan.Correlation = &trace.Correlation{ToolCallID: "absent"}
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	for _, r := range []trace.Record{call, member, orphan} {
		buf, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		appendFile(t, path, string(buf)+"\n")
	}
	f.ingest(t)
	// Rows ingested before diagnostics were classified omit their stage
	// from the routing envelope. Their authoritative records still resolve it.
	for i, r := range []trace.Record{member, orphan} {
		raw, err := json.Marshal(timelineRoute(r))
		if err != nil {
			t.Fatal(err)
		}
		var route map[string]any
		if err := json.Unmarshal(raw, &route); err != nil {
			t.Fatal(err)
		}
		delete(route, "worktree_member")
		buf, err := json.Marshal(route)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, f.db, `UPDATE trace SET routing=? WHERE rowid=?`, buf, i+2)
	}
	s, list, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, "", timeline.Filters{}, "", false)
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("list: %d %v", len(list.Items), err)
	}
	detail, err := f.db.ReadActivity(ctx, f.src.TraceDir, timelineTestScope, s.Encoded, list.Items[0].ID, 8192)
	if err != nil || len(detail.Evidence) != 2 || len(detail.Item.Provenance["supporting"]) != 1 {
		t.Fatalf("detail: %v %v", detail.Evidence, err)
	}
	raw, err := f.db.ReadSnapshot(ctx, timelineTestScope, s.Encoded)
	if err != nil || len(raw.Rows) != 3 {
		t.Fatalf("raw snapshot: %v, %v", raw, err)
	}
}
