package readindex

import (
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineEvidenceWorkloadSingleGzipPass(t *testing.T) {
	for _, count := range []int{3000, 30000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			if count > 3000 && raceEnabled {
				// Every line is decompressed in pure Go, which the detector
				// slows past the read's 5 s deadline; a normal build covers it.
				t.Skip("over the read deadline under the race detector")
			}
			f, bytes := timelineWorkloadFixture(t, count)
			ingestStart := time.Now()
			// Race instrumentation makes SQLite inserts exceed a wall-clock
			// budget, so the file is read in one pass however long it takes.
			// This test proves traversal and concurrency, while the cold
			// normal-build test and subprocess measurements verify production
			// latency.
			withTraceChunks(t, traceChunkBytes, time.Hour)
			if err := f.db.ingestTraceFiles(f.src.TraceDir, f.src.TraceLMS, func(lf lineFile, cur cursor, have bool) error {
				return f.db.ingestTraceFileContext(t.Context(), lf, cur, have)
			}); err != nil {
				t.Fatal(err)
			}
			// The ordinary pipeline validates the retained digest and publishes
			// readiness; this warm pass is not a cold-ingestion measurement.
			f.ingest(t)
			t.Logf("ingestion elapsed=%s", time.Since(ingestStart))
			snapshotStart := time.Now()
			snap, err := f.db.ReadSnapshot(context.Background(), timelineTestScope, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(snap.Rows) != count {
				t.Fatalf("snapshot=%d want=%d", len(snap.Rows), count)
			}
			t.Logf("snapshot elapsed=%s rows=%d", time.Since(snapshotStart), len(snap.Rows))
			stats := &TimelineReadStats{}
			ctx := WithTimelineReadStats(context.Background(), stats)
			visited := 0
			visitStart := time.Now()
			err = f.db.VisitEvidence(ctx, f.src.TraceDir, snap, func(row EvidenceRow) error {
				visited++
				if visited == 1 {
					writerStart := time.Now()
					deadline, cancel := context.WithTimeout(ctx, time.Second)
					defer cancel()
					_, err := f.db.sql.ExecContext(deadline, `INSERT OR REPLACE INTO meta VALUES('workload_writer','ok')`)
					if err != nil {
						return fmt.Errorf("writer during evidence visit after %s: %w", time.Since(writerStart), err)
					}
				}
				return nil
			})
			t.Logf("traversal elapsed=%s visited=%d files=%d bytes=%d", time.Since(visitStart), visited, stats.Files.Load(), stats.DecompressedBytes.Load())
			if err != nil {
				t.Fatal(err)
			}
			// Every line comes from the store: no trace file is opened.
			if visited != count || stats.Files.Load() != 0 || stats.DecompressedBytes.Load() > bytes || stats.DecompressedBytes.Load() > maxTimelineFileBytes {
				t.Fatalf("visited=%d files=%d bytes=%d total=%d", visited, stats.Files.Load(), stats.DecompressedBytes.Load(), bytes)
			}
		})
	}
}

func timelineWorkloadFixture(t *testing.T, count int) (*fixture, int64) {
	t.Helper()
	f := newFixture(t)
	if err := os.MkdirAll(f.src.TraceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(filepath.Join(f.src.TraceDir, "trace-workload.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	z := gzip.NewWriter(out)
	var bytes int64
	for i := range count {
		body := "small fixture"
		if i%10 == 0 {
			body = strings.Repeat("x", 16384)
		}
		n, err := z.Write([]byte(timelineLine(t, timelineTestScope, fmt.Sprint(i), body)))
		if err != nil {
			t.Fatal(err)
		}
		bytes += int64(n)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
	return f, bytes
}

func TestTimelineEvidenceBoundaryFieldSearchAndReadback(t *testing.T) {
	f := newFixture(t)
	if err := os.MkdirAll(f.src.TraceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	needle := "boundary-tail-needle"
	value := strings.Repeat("x", trace.MaxBodyBytes-len(needle)) + needle
	line := timelineLine(t, timelineTestScope, "boundary", value)
	out, err := os.Create(filepath.Join(f.src.TraceDir, "trace-boundary.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	z := gzip.NewWriter(out)
	if _, err = z.Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
	f.ingest(t)
	stats := &TimelineReadStats{}
	ctx := WithTimelineReadStats(context.Background(), stats)
	snap, result, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, "", timeline.Filters{Query: needle}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Page.Total != 1 || len(result.Items) != 1 || !result.Items[0].PreviewTruncated || stats.Files.Load() != 0 {
		t.Fatal("boundary search lost content or read a trace file")
	}
	detail, err := f.db.ReadActivity(context.Background(), f.src.TraceDir, timelineTestScope, snap.Encoded, result.Items[0].ID, trace.MaxBodyBytes)
	if err != nil {
		t.Fatal(err)
	}
	field, ok := detail.Content["input"]
	if !ok || field.Value == nil || *field.Value != value || detail.RepresentationTruncated["input"] {
		t.Fatal("boundary detail changed permitted content")
	}
}
