package readindex

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
)

// withFileBudget lowers the per-file read budget for one test.
func withFileBudget(t *testing.T, bytes int64) {
	t.Helper()
	old := maxTimelineFileBytes
	maxTimelineFileBytes = bytes
	t.Cleanup(func() { maxTimelineFileBytes = old })
}

func TestTimelineOversizedTraceFileKeepsPrefixAndStaysReady(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	line := timelineLine(t, timelineTestScope, "0", "body")
	withFileBudget(t, int64(3*len(line)+len(line)/2))
	legacy := filepath.Join(f.src.TraceDir, "trace-2026-11-17.jsonl")
	for i := range 6 {
		appendFile(t, legacy, timelineLine(t, timelineTestScope, strconv.Itoa(i), "body"))
	}
	for pass := range 2 { // the second pass re-verifies the indexed prefix
		f.ingest(t)
		s, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
		if err != nil {
			t.Fatalf("pass %d: oversized file made the timeline unavailable: %v", pass, err)
		}
		if !s.Truncated || len(s.Rows) != 3 {
			t.Fatalf("pass %d: truncated=%v rows=%d, want the 3-line prefix", pass, s.Truncated, len(s.Rows))
		}
	}

	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-17.p001.jsonl"), timelineLine(t, timelineTestScope, "next-part", "body"))
	f.ingest(t)
	snapshot, result, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, "", timeline.Filters{}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	// The raw trace modes report the gap from the snapshot's flag.
	if !snapshot.Truncated {
		t.Fatal("snapshot does not report the truncated trace")
	}
	if result.Page.Total != 4 {
		t.Fatalf("activities = %d, want the 3-line prefix plus the next part", result.Page.Total)
	}
}

func TestTimelineFreshReadsNewestFilesFirstWithinBudget(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	line := timelineLine(t, timelineTestScope, "0", "body")
	withFileBudget(t, int64(4*len(line)+len(line)/2))
	old := filepath.Join(f.src.TraceDir, "trace-2026-11-16.jsonl")
	for i := range 4 {
		appendFile(t, old, timelineLine(t, timelineTestScope, "old-"+strconv.Itoa(i), "body"))
	}
	newest := filepath.Join(f.src.TraceDir, "trace-2026-11-17.jsonl")
	for i := range 3 {
		appendFile(t, newest, timelineLine(t, timelineTestScope, "new-"+strconv.Itoa(i), "body"))
	}
	fresh, err := ReadFreshTimeline(ctx, f.src.TraceDir, timelineTestScope, 1)
	if err != nil {
		t.Fatalf("over-budget trace made fresh diagnostics fail: %v", err)
	}
	if !fresh.Truncated {
		t.Fatal("fresh read did not report the trace it left unread")
	}
	newestRows := 0
	for _, row := range fresh.Rows {
		if row.FileKey == "trace-2026-11-17.jsonl" {
			newestRows++
		}
	}
	if newestRows != 3 || len(fresh.Rows) != 4 {
		t.Fatalf("rows=%d newest=%d, want all 3 newest plus what fit of the older day", len(fresh.Rows), newestRows)
	}
}
