package readindex

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// withTimelineRowBudget lowers one timeline read's row budget for one test.
func withTimelineRowBudget(t *testing.T, rows int) {
	t.Helper()
	old := maxTimelineRows
	maxTimelineRows = rows
	t.Cleanup(func() { maxTimelineRows = old })
}

// wholeIndexOwnership is the reference the scoped read must match: ownership
// and session selection resolved over every row the index holds.
func wholeIndexOwnership(t *testing.T, d *DB, scope string) map[int64]string {
	t.Helper()
	rows, err := d.sql.Query(`SELECT rowid,routing FROM trace ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []int64
	var routes []timelineRouting
	for rows.Next() {
		var id int64
		var raw []byte
		var route timelineRouting
		if err := rows.Scan(&id, &raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &route); err != nil {
			t.Fatal(err)
		}
		ids, routes = append(ids, id), append(routes, route)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	owners := resolveTimelineScopes(routes)
	scopes := timelineSessionScopes(routes, scope)
	out := map[int64]string{}
	for i, id := range ids {
		if scopes[owners[i]] {
			out[id] = owners[i]
		}
	}
	return out
}

func TestTimelineScopedReadMatchesWholeIndexOwnership(t *testing.T) {
	sessions := make([]string, 6)
	for i := range sessions {
		sessions[i] = "sref1_" + strings.Repeat(fmt.Sprint(i), 64)
	}
	// Sessions 1 and 2 chain to 0 and share its anchor, so they join it.
	// 3 differs by native session and 4 by provider, so neither may join.
	// 5 matches 0 but some of its rows conflict.
	type anchor struct{ provider, native, context string }
	anchors := []anchor{{"codex", "n1", ""}, {"codex", "n1", sessions[0]}, {"codex", "n1", sessions[1]}, {"codex", "n2", sessions[0]}, {"claude-code", "n1", sessions[0]}, {"codex", "n1", sessions[0]}}
	for seed := range uint64(6) {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			rng := rand.New(rand.NewPCG(seed, 7))
			pick := func(p float64, v string) string {
				if rng.Float64() < p {
					return v
				}
				return ""
			}
			var b strings.Builder
			for range 300 {
				var r trace.Record
				who := rng.IntN(len(sessions) + 2) // the last two are unattributed
				if rng.IntN(5) == 0 {
					r = trace.Record{TS: testNow, Stage: "hook.in"}
				} else {
					r = trace.ActivityRecord("tool", "hook", testNow)
					r.TS = testNow
				}
				// Links are mostly local to one session, sometimes reused by another.
				near := who % len(sessions)
				if who >= len(sessions) || rng.IntN(10) == 0 {
					near = rng.IntN(len(sessions))
				}
				r.HookInvocationID = pick(0.7, fmt.Sprint("inv", near, "-", rng.IntN(8)))
				launch := pick(0.3, fmt.Sprint("launch", near))
				if who < len(sessions) {
					a := anchors[who]
					r.SessionRef, r.Provider, r.SessionID = sessions[who], a.provider, a.native
					if who == 5 && rng.IntN(10) == 0 {
						r.SessionID = "n3"
					}
					if a.context != "" && rng.IntN(2) == 0 {
						r.Correlation = &trace.Correlation{SessionContextRef: a.context}
					}
				} else {
					r.Provider = []string{"codex", "claude-code", "other", ""}[rng.IntN(4)]
					r.SessionID = []string{"n1", "n2", ""}[rng.IntN(3)]
				}
				if launch != "" {
					if r.Correlation == nil {
						r.Correlation = &trace.Correlation{}
					}
					r.Correlation.LaunchID = launch
				}
				line, err := json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
				b.Write(line)
				b.WriteByte('\n')
			}
			appendFile(t, filepath.Join(f.src.TraceDir, "trace-a.jsonl"), b.String())
			f.ingest(t)
			unattributed := map[int64]bool{}
			ids, err := f.db.sql.Query(`SELECT rowid FROM trace WHERE session_ref=''`)
			if err != nil {
				t.Fatal(err)
			}
			for ids.Next() {
				var id int64
				if err := ids.Scan(&id); err != nil {
					t.Fatal(err)
				}
				unattributed[id] = true
			}
			ids.Close()
			joined, linked := 0, 0
			for id, owner := range wholeIndexOwnership(t, f.db, sessions[0]) {
				if owner != sessions[0] {
					joined++
				}
				if unattributed[id] {
					linked++
				}
			}
			if joined == 0 || linked == 0 {
				t.Fatalf("fixture exercises neither continuity (%d) nor link ownership (%d)", joined, linked)
			}
			for _, scope := range append(sessions, "sref1_"+strings.Repeat("f", 64)) {
				want := wholeIndexOwnership(t, f.db, scope)
				s, err := f.db.ReadSnapshot(ctx, scope, "")
				if err != nil {
					t.Fatalf("%s: %v", scope[:7], err)
				}
				got := map[int64]string{}
				for _, row := range s.Rows {
					got[row.RowID] = row.SessionRef
				}
				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Fatalf("%s: scoped ownership differs from the whole index\n got %v\nwant %v", scope[:7], got, want)
				}
			}
		})
	}
}

func TestTimelineReadBudgetCountsOnlyTheRequestedSession(t *testing.T) {
	withTimelineRowBudget(t, 20)
	f := newFixture(t)
	ctx := context.Background()
	other := "sref1_" + strings.Repeat("b", 64)
	var b strings.Builder
	for i := range 5 {
		b.WriteString(timelineLine(t, timelineTestScope, fmt.Sprint("own", i), "own"))
	}
	for i := range 60 {
		b.WriteString(timelineLine(t, other, fmt.Sprint("other", i), "other"))
		b.WriteString(timelineLine(t, "", "", "unattributed"))
	}
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-a.jsonl"), b.String())
	f.ingest(t)

	s, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil {
		t.Fatalf("other sessions' evidence exhausted this session's read budget: %v", err)
	}
	if len(s.Rows) != 5 || s.Unscoped != 60 {
		t.Fatalf("rows=%d unscoped=%d, want 5 rows and all 60 unattributed observations", len(s.Rows), s.Unscoped)
	}
	if _, result, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, "", timeline.Filters{}, "", false); err != nil || result.Page.Total != 5 {
		t.Fatalf("timeline list: total=%d err=%v", result.Page.Total, err)
	}
	if _, err := f.db.CheckSnapshot(ctx, timelineTestScope, s.Encoded); err != nil {
		t.Fatalf("snapshot check: %v", err)
	}
	if _, err := f.db.ReadSnapshot(ctx, other, ""); TimelineErrorCode(err) != "query_budget_exceeded" {
		t.Fatalf("a session larger than the budget must still be refused: %v", err)
	}
}
