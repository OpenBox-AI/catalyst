//go:build !race

package readindex

import (
	"context"
	"testing"
	"time"
)

// Wall-clock acceptance runs without race instrumentation. Race tests retain
// the complete workload for transaction, cancellation and traversal correctness.
func TestTimelineColdProductionIngestWorkload(t *testing.T) {
	f, _ := timelineWorkloadFixture(t, 30000)
	start := time.Now()
	f.ingest(t)
	elapsed := time.Since(start)
	t.Logf("production cold ingestion: %s", elapsed)
	if elapsed > 5*time.Second || !f.db.timelineFresh.Load() {
		t.Fatalf("cold ingestion exceeded budget or did not publish readiness: %s", elapsed)
	}
	snapshot, err := f.db.ReadSnapshot(context.Background(), timelineTestScope, "")
	if err != nil || len(snapshot.Rows) != 30000 {
		t.Fatalf("cold ingestion lost evidence: %v", err)
	}
}
