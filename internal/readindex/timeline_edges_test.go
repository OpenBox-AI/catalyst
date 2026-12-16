package readindex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineSnapshotExpiresAcrossMaximumRowIDReuseAndCacheRebuild(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	path := filepath.Join(f.src.TraceDir, "trace-old.jsonl")
	appendFile(t, path, timelineLine(t, timelineTestScope, "old-one", "one")+timelineLine(t, timelineTestScope, "old-two", "two"))
	f.ingest(t)
	old, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil || len(old.Rows) != 2 {
		t.Fatalf("old snapshot: rows=%d err=%v", len(old.Rows), err)
	}
	oldMaximum := old.Boundary.Watermark

	// Replaced content resets the file's rows, and SQLite reuses their rowids.
	if err := os.WriteFile(path, []byte(timelineLine(t, timelineTestScope, "new", "replacement")), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ingest(t)
	current, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil || len(current.Rows) != 1 {
		t.Fatalf("current snapshot: rows=%d err=%v", len(current.Rows), err)
	}
	if current.Rows[0].RowID > oldMaximum {
		t.Fatalf("precondition: SQLite did not reuse a deleted rowid: old max=%d new=%d", oldMaximum, current.Rows[0].RowID)
	}
	if _, err = f.db.ReadSnapshot(ctx, timelineTestScope, old.Encoded); TimelineErrorCode(err) != "snapshot_expired" {
		t.Fatalf("rowid reuse revived old token: %v", err)
	}

	stableEvidenceID := current.Rows[0].EvidenceID
	stableRowID := current.Rows[0].RowID
	oldCacheID := current.Boundary.CacheID
	tx, err := f.db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err = resetTimelineIdentity(tx); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil || len(rebuilt.Rows) != 1 {
		t.Fatalf("rebuilt snapshot: rows=%d err=%v", len(rebuilt.Rows), err)
	}
	if rebuilt.Boundary.CacheID == oldCacheID || rebuilt.Rows[0].RowID != stableRowID || rebuilt.Rows[0].EvidenceID != stableEvidenceID {
		t.Fatalf("cache rebuild changed stable evidence: cache %q->%q row %d->%d evidence %q->%q",
			oldCacheID, rebuilt.Boundary.CacheID, stableRowID, rebuilt.Rows[0].RowID, stableEvidenceID, rebuilt.Rows[0].EvidenceID)
	}
	if _, err = f.db.ReadSnapshot(ctx, timelineTestScope, current.Encoded); TimelineErrorCode(err) != "snapshot_expired" {
		t.Fatalf("cache rebuild did not expire old token: %v", err)
	}
}

func TestTimelineEvidenceLaunchNativeReuseAcrossAnchorsIsAmbiguous(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	scopeA := timelineTestScope
	scopeB := "sref1_" + strings.Repeat("b", 64)
	line := func(scope, marker string) string {
		r := trace.ActivityRecord("tool", "hook", testNow)
		r.TS = testNow
		r.Provider = "codex"
		r.SessionRef = scope
		r.SessionID = "reused-native"
		r.Correlation = &trace.Correlation{LaunchID: "reused-launch"}
		r.Detail = map[string]any{"marker": marker}
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	appendFile(t, path, line(scopeA, "anchor-a")+line(scopeB, "anchor-b")+line("", "ambiguous"))
	f.ingest(t)

	for _, tc := range []struct {
		name, scope, marker string
	}{{"agent-checkout-a", scopeA, "anchor-a"}, {"agent-checkout-b", scopeB, "anchor-b"}} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := f.db.ReadSnapshot(ctx, tc.scope, "")
			if err != nil || len(s.Rows) != 1 || s.Unscoped != 1 {
				t.Fatalf("snapshot rows=%d unscoped=%d err=%v", len(s.Rows), s.Unscoped, err)
			}
			var marker string
			if err = f.db.VisitEvidence(ctx, f.src.TraceDir, s, func(row EvidenceRow) error {
				marker, _ = row.Record.Detail["marker"].(string)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if marker != tc.marker {
				t.Fatalf("ambiguous launch/native binding crossed anchors: got %q want %q", marker, tc.marker)
			}
		})
	}
}

// A long line's evidence is read from the store, so its trace file leaving
// (retired, or replaced by a broken gzip) changes nothing; a body that left
// the store fails the whole read instead of returning part of it.
func TestTimelineEvidenceReadsTheStoreNotTheFile(t *testing.T) {
	for _, mode := range []string{"missing", "corrupt-gzip", "body-gone"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			plain := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
			body := timelineLine(t, timelineTestScope, "one", strings.Repeat("x", 20<<10))
			appendFile(t, plain, body)
			f.ingest(t)
			s, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
			if err != nil || len(s.Rows) != 1 || len(s.Rows[0].stored) == 0 || s.Rows[0].stored[0] != codecZstdBodies {
				t.Fatalf("snapshot: rows=%d err=%v; want one row whose body is stored apart", len(s.Rows), err)
			}
			if err = os.Remove(plain); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "corrupt-gzip":
				if err = os.WriteFile(plain+".gz", []byte("not a gzip stream"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "body-gone":
				mustExec(t, f.db, `DELETE FROM bodies`)
			}
			visited := 0
			var got EvidenceRow
			err = f.db.VisitEvidence(ctx, f.src.TraceDir, s, func(r EvidenceRow) error { visited++; got = r; return nil })
			if mode == "body-gone" {
				if TimelineErrorCode(err) != "evidence_unreadable" || visited != 0 {
					t.Fatalf("partial result: visited=%d code=%q err=%v", visited, TimelineErrorCode(err), err)
				}
				return
			}
			if err != nil || visited != 1 || got.Record.HookInvocationID != "one" {
				t.Fatalf("visited=%d err=%v record=%+v", visited, err, got.Record)
			}
		})
	}
}

func TestTimelineSnapshotLockContentionAllowsOnlyExistingToken(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-a.jsonl"), timelineLine(t, timelineTestScope, "one", "body"))
	f.ingest(t)
	old, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil {
		t.Fatal(err)
	}
	release, ok, err := acquireIngest(f.db.dir, 100*time.Millisecond)
	if err != nil || !ok {
		t.Fatalf("hold ingest lock: ok=%v err=%v", ok, err)
	}
	defer release()
	ran, err := f.db.Ingest(f.src, testNow)
	if err != nil || ran {
		t.Fatalf("contended ingest: ran=%v err=%v", ran, err)
	}
	if _, err = f.db.ReadSnapshot(ctx, timelineTestScope, ""); TimelineErrorCode(err) != "index_unavailable" {
		t.Fatalf("contended refresh issued a fresh token: %v", err)
	}
	readable, err := f.db.ReadSnapshot(ctx, timelineTestScope, old.Encoded)
	if err != nil || readable.Encoded != old.Encoded || len(readable.Rows) != len(old.Rows) {
		t.Fatalf("valid old token became unreadable: %+v %v", readable, err)
	}
}

func TestTimelinePublicCancellationAndReadBudgetErrors(t *testing.T) {
	f := newFixture(t)
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-a.jsonl"), timelineLine(t, timelineTestScope, "one", "body"))
	f.ingest(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.db.ReadSnapshot(cancelled, timelineTestScope, ""); !errors.Is(err, context.Canceled) || TimelineErrorCode(err) != "" {
		t.Fatalf("cancellation lost its standard typed error: code=%q err=%v", TimelineErrorCode(err), err)
	}

	dir := t.TempDir()
	key := "oversized.jsonl"
	line := []byte(strings.Repeat("x", maxTimelineLineBytes+1) + "\n")
	if err := os.WriteFile(filepath.Join(dir, key), line, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(bytes.TrimSuffix(line, []byte{'\n'})))
	row := EvidenceRow{FileKey: key, Offset: 0, Digest: digest, SessionRef: timelineTestScope}
	row.EvidenceID = evidenceIdentity(row.SessionRef, row.FileKey, row.Offset, row.Digest)
	s := &Snapshot{Boundary: SnapshotToken{SessionRef: timelineTestScope}, Rows: []EvidenceRow{row}}
	if err := (*DB)(nil).VisitEvidence(context.Background(), dir, s, func(EvidenceRow) error { return nil }); TimelineErrorCode(err) != "evidence_unreadable" {
		t.Fatalf("read budget error was not typed: code=%q err=%v", TimelineErrorCode(err), err)
	}
}

func TestTimelineSnapshotProjectionReleasesRowsWithoutChangingEvidenceReads(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-a.jsonl"), timelineLine(t, timelineTestScope, "one", "small body")+timelineLine(t, timelineTestScope, "two", strings.Repeat("x", 20<<10)))
	f.ingest(t)
	snap, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Rows) != 2 {
		t.Fatalf("rows=%d", len(snap.Rows))
	}
	encoded := snap.Encoded
	for range 2 {
		visited := 0
		if err = f.db.VisitEvidence(ctx, f.src.TraceDir, snap, func(EvidenceRow) error { visited++; return nil }); err != nil {
			t.Fatal(err)
		}
		if visited != 2 || len(snap.Rows) != 2 {
			t.Fatal("public visitor consumed snapshot")
		}
	}
	acts, err := f.db.projectSnapshot(ctx, f.src.TraceDir, snap, timeline.Options{BodyLimit: 512})
	if err != nil {
		t.Fatal(err)
	}
	if len(acts) != 2 || snap.Encoded != encoded {
		t.Fatal("projection changed membership or boundary")
	}
	if len(snap.Rows) != 0 {
		t.Fatal("completed projection retained raw evidence rows")
	}
	for _, act := range acts {
		if len(act.Evidence) != 1 {
			t.Fatal("missing evidence")
		}
		row, err := f.db.ReadEvidence(ctx, f.src.TraceDir, timelineTestScope, encoded, act.Evidence[0])
		if err != nil {
			t.Fatal(err)
		}
		if row.EvidenceID != act.Evidence[0] {
			t.Fatal("consuming projection changed readback")
		}
	}
}
