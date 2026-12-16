package readindex

import (
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestTimelineIngestReconcilesVanishedTrace(t *testing.T) {
	for _, mode := range []string{"unseen", "indexed", "rotated"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.src.TraceDir, "trace-vanishing.jsonl")
			body := timelineLine(t, timelineTestScope, "original", "body")
			appendFile(t, path, body)
			if mode != "unseen" {
				f.ingest(t)
				// A new mtime makes the listed file look changed, so this pass
				// opens it, and finds it gone, instead of skipping it.
				later := testNow.Add(time.Minute)
				if err := os.Chtimes(path, later, later); err != nil {
					t.Fatal(err)
				}
			}
			var before string
			if err := f.db.sql.QueryRow(`SELECT value FROM meta WHERE key='timeline_trace_epoch'`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			calls := 0
			err := f.db.ingestTraceFiles(f.src.TraceDir, f.src.TraceLMS, func(lf lineFile, cur cursor, have bool) error {
				calls++
				if calls == 1 {
					if mode == "rotated" {
						out, err := os.Create(path + ".gz")
						if err != nil {
							return err
						}
						z := gzip.NewWriter(out)
						if _, err = z.Write([]byte(body)); err != nil {
							return err
						}
						if err = z.Close(); err != nil {
							return err
						}
						if err = out.Close(); err != nil {
							return err
						}
					}
					if err := os.Remove(path); err != nil {
						return err
					}
				}
				return f.db.ingestTraceFile(lf, cur, have)
			})
			if err != nil {
				t.Fatal(err)
			}
			var rows int
			var after string
			if err := f.db.sql.QueryRow(`SELECT count(*) FROM trace`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if err := f.db.sql.QueryRow(`SELECT value FROM meta WHERE key='timeline_trace_epoch'`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			cursors, err := f.db.cursorsWithPrefix(tracePrefix)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "rotated" {
				if rows != 1 || len(cursors) != 1 || before != after || calls != 2 {
					t.Fatalf("rotation: rows=%d cursors=%d epoch=%s/%s calls=%d", rows, len(cursors), before, after, calls)
				}
			} else if (mode == "indexed") != (rows == 1) || len(cursors) != 0 || before != after || calls != 1 {
				// A removed file's stored rows stay; only its cursor goes.
				t.Fatalf("removal: rows=%d cursors=%d epoch=%s/%s calls=%d", rows, len(cursors), before, after, calls)
			}
		})
	}
}

func TestTimelineIngestCancellationRollsBackRowsCursorAndEpoch(t *testing.T) {
	for _, rewrite := range []bool{false, true} {
		name := "append"
		if rewrite {
			name = "rewrite"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.src.TraceDir, "trace-cancel.jsonl")
			original := timelineLine(t, timelineTestScope, "original", "original body")
			appendFile(t, path, original)
			f.ingest(t)
			before, err := f.db.cursorsWithPrefix(tracePrefix)
			if err != nil {
				t.Fatal(err)
			}
			var epoch string
			if err := f.db.sql.QueryRow(`SELECT value FROM meta WHERE key='timeline_trace_epoch'`).Scan(&epoch); err != nil {
				t.Fatal(err)
			}
			line := timelineLine(t, timelineTestScope, "new", "new body")
			if rewrite {
				if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				appendFile(t, path, line)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			inserted := 0
			err = f.db.ingestTraceFiles(f.src.TraceDir, f.src.TraceLMS, func(lf lineFile, cur cursor, have bool) error {
				row := lf.row
				lf.row = func(tx *sql.Tx, off int64, body []byte) error {
					if err := row(tx, off, body); err != nil {
						return err
					}
					inserted++
					cancel()
					return nil
				}
				return f.db.ingestTraceFileContext(ctx, lf, cur, have)
			})
			if !errors.Is(err, context.Canceled) || inserted != 1 {
				t.Fatalf("inserted=%d error=%v", inserted, err)
			}
			after, err := f.db.cursorsWithPrefix(tracePrefix)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("cursor changed after cancellation: %v", err)
			}
			var count int
			var afterEpoch string
			if err := f.db.sql.QueryRow(`SELECT count(*) FROM trace`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("rows=%d err=%v", count, err)
			}
			if err := f.db.sql.QueryRow(`SELECT value FROM meta WHERE key='timeline_trace_epoch'`).Scan(&afterEpoch); err != nil || afterEpoch != epoch {
				t.Fatalf("epoch changed after cancellation: %v", err)
			}
		})
	}
}

func TestTimelineIngestFailureClearsPublishedReadiness(t *testing.T) {
	f := newFixture(t)
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-ok.jsonl"), timelineLine(t, timelineTestScope, "one", "body"))
	f.ingest(t)
	if !f.db.timelineFresh.Load() {
		t.Fatal("successful ingestion did not publish readiness")
	}
	if err := os.WriteFile(filepath.Join(f.src.TraceDir, "trace-invalid.jsonl.gz"), []byte("invalid gzip"), 0o600); err != nil {
		t.Fatal(err)
	}
	ran, err := f.db.Ingest(f.src, testNow)
	if !ran || err == nil || f.db.timelineFresh.Load() {
		t.Fatalf("failed ingestion readiness: ran=%v err=%v ready=%v", ran, err, f.db.timelineFresh.Load())
	}
	var ready string
	if err := f.db.sql.QueryRow(`SELECT value FROM meta WHERE key='timeline_ingest_ready'`).Scan(&ready); err != nil || ready != "0" {
		t.Fatalf("persisted readiness=%q err=%v", ready, err)
	}
}
