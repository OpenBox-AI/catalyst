package readindex

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// unlinkedModelCall is a model call a lane recorded with only the tool's own
// session id: no session, no hook invocation, no launch.
func unlinkedModelCall(t *testing.T, provider, native string) string {
	t.Helper()
	r := trace.ActivityRecord("model", "model", testNow)
	r.TS, r.Provider, r.SessionID, r.Lane = testNow, provider, native, "otel"
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// A session's timeline is partial only when an unattributed record could be
// its own: the same tool and the same tool session id as its own records.
func TestTimelineCoverageCountsOnlyUnattributedRecordsOfTheSameToolSession(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	var b strings.Builder
	for i := range 3 {
		b.WriteString(timelineLine(t, timelineTestScope, fmt.Sprint("own", i), "own"))
	}
	for range 4 {
		b.WriteString(unlinkedModelCall(t, "codex", "same-native"))
	}
	for range 50 {
		b.WriteString(unlinkedModelCall(t, "codex", "another-session"))
		b.WriteString(unlinkedModelCall(t, "claude-code", "same-native"))
		b.WriteString(unlinkedModelCall(t, "codex", ""))
	}
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-a.jsonl"), b.String())
	f.ingest(t)

	s, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil {
		t.Fatal(err)
	}
	if s.Unscoped != 4 {
		t.Fatalf("unscoped = %d, want only the 4 records of this tool session", s.Unscoped)
	}
	if listed, _, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, "", timeline.Filters{}, "", false); err != nil || listed.Unscoped != 4 {
		t.Fatalf("list snapshot unscoped = %v (%v), want the same 4", listed, err)
	}
	if fresh, err := ReadFreshTimeline(ctx, f.src.TraceDir, timelineTestScope, 1); err != nil || fresh.Unscoped != 4 {
		t.Fatalf("raw read unscoped = %d (%v), want the same 4", fresh.Unscoped, err)
	}

	// Another session of the same tool, whose records are all attributed, has no ownership gap.
	other := "sref1_" + strings.Repeat("c", 64)
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-b.jsonl"), otherNativeLine(t, other, "other-invocation", "other-native"))
	f.ingest(t)
	snapshot, _, err := f.db.ReadTimeline(ctx, f.src.TraceDir, other, "", timeline.Filters{}, "", false)
	if err != nil || snapshot.Unscoped != 0 {
		t.Fatalf("a session with every record attributed reads unscoped=%v (%v)", snapshot, err)
	}
}

func otherNativeLine(t *testing.T, scope, invocation, native string) string {
	t.Helper()
	var r map[string]any
	if err := json.Unmarshal([]byte(timelineLine(t, scope, invocation, "other")), &r); err != nil {
		t.Fatal(err)
	}
	r["session_id"] = native
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// The count reads only one tool session's unattributed rows, whatever else the
// index holds.
func TestTimelineUnattributedCountUsesItsIndex(t *testing.T) {
	f := newFixture(t)
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-a.jsonl"), unlinkedModelCall(t, "codex", "same-native"))
	f.ingest(t)
	rows, err := f.db.sql.Query("EXPLAIN QUERY PLAN "+unlinkedToolSessionCount, "same-native", "codex", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if !strings.Contains(strings.Join(plan, "\n"), "trace_unlinked_session") {
		t.Fatalf("plan does not use the per-session index: %v", plan)
	}
}
