package readindex

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineWorktreeContinuityPreservesEvidenceAndSnapshot(t *testing.T) {
	for _, link := range []string{"context", "evaluation"} {
		t.Run(link, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			root := timelineTestScope
			worktree := "sref1_" + strings.Repeat("b", 64)
			unrelated := "sref1_" + strings.Repeat("c", 64)
			path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
			emit := func(scope, invocation, call, contextRef string, g *trace.GovernanceEvidence) {
				r := trace.ActivityRecord("tool", "hook", testNow)
				r.Provider, r.SessionID, r.SessionRef, r.HookInvocationID = "codex", "same-native", scope, invocation
				r.Correlation = &trace.Correlation{ToolCallID: call, ThreadID: "same-native", SessionContextRef: contextRef}
				r.Activity.Governance = g
				if g != nil && g.Refused {
					r.Activity.Execution = "prevented"
				}
				b, err := json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
				appendFile(t, path, string(b)+"\n")
			}
			emit(root, "root", "same-call", "", nil)
			emit(worktree, "blocked", "same-call", "", &trace.GovernanceEvidence{Source: "safety", Verdict: "deny", Applied: "deny", Emitted: true, Refused: true, WriteState: "complete"})
			emit(unrelated, "unrelated", "same-call", "", nil)
			f.ingest(t)
			old, err := f.db.ReadSnapshot(ctx, root, "")
			if err != nil || len(old.Rows) != 1 {
				t.Fatalf("before continuity: %+v %v", old, err)
			}
			if link == "context" {
				emit(worktree, "link", "another-call", root, nil)
			} else {
				emit(worktree, "link", "another-call", "", &trace.GovernanceEvidence{Source: "per_call", Verdict: "allow", EvaluatedSessionRef: root})
			}
			f.ingest(t)
			status, err := f.db.CheckSnapshot(ctx, root, old.Encoded)
			if err != nil || !status.HasNewEvidence {
				t.Fatalf("refresh: %+v %v", status, err)
			}
			frozen, err := f.db.ReadSnapshot(ctx, root, old.Encoded)
			if err != nil || len(frozen.Rows) != 1 {
				t.Fatalf("frozen scope drift: %+v %v", frozen, err)
			}
			fresh, all, err := f.db.ReadTimeline(ctx, f.src.TraceDir, root, "", timeline.Filters{}, "", false)
			if err != nil || all.Page.Total != 3 {
				t.Fatalf("related activities: %+v %v", all.Page, err)
			}
			_, blocked, err := f.db.ReadTimeline(ctx, f.src.TraceDir, root, fresh.Encoded, timeline.Filters{Verdict: "block"}, "", false)
			if err != nil || len(blocked.Items) != 1 || blocked.Items[0].Execution != "prevented" {
				t.Fatalf("blocked: %+v %v", blocked, err)
			}
			detail, err := f.db.ReadActivity(ctx, f.src.TraceDir, root, fresh.Encoded, blocked.Items[0].ID, trace.MaxBodyBytes)
			if err != nil || len(detail.Evidence) != 1 {
				t.Fatalf("detail: %+v %v", detail, err)
			}
			evidence, err := f.db.ReadEvidence(ctx, f.src.TraceDir, root, fresh.Encoded, detail.Evidence[0])
			if err != nil || evidence.Record.SessionRef != worktree {
				t.Fatalf("producer changed: %+v %v", evidence, err)
			}
			_, other, err := f.db.ReadTimeline(ctx, f.src.TraceDir, worktree, "", timeline.Filters{Verdict: "block"}, "", false)
			if err != nil || len(other.Items) != 1 || other.Items[0].ID != blocked.Items[0].ID {
				t.Fatalf("unstable identity: %+v %v", other, err)
			}
			raw, err := ReadFreshTimeline(ctx, f.src.TraceDir, root, 1)
			if err != nil || len(raw.Rows) != 3 {
				t.Fatalf("raw parity: %+v %v", raw, err)
			}
			for _, row := range raw.Rows {
				if row.SessionRef == unrelated {
					t.Fatal("native ID alone joined unrelated scope")
				}
			}
		})
	}
}

func TestTimelineContinuityRejectsConflictingAnchors(t *testing.T) {
	root, child := timelineTestScope, "sref1_"+strings.Repeat("b", 64)
	for _, conflict := range []string{"provider", "native", "unsupported", "context", "unknown-target", "no-link"} {
		t.Run(conflict, func(t *testing.T) {
			a := timelineRouting{Version: 1, Provider: "codex", NativeSession: "native", SessionRef: root}
			b := timelineRouting{Version: 1, Provider: "codex", NativeSession: "native", SessionRef: child, SessionContext: root}
			rows := []timelineRouting{a, b}
			switch conflict {
			case "provider":
				rows[1].Provider = "muse"
			case "native":
				rows[1].NativeSession = "different"
			case "unsupported":
				rows[1].Unsupported = true
			case "context":
				b.SessionContext = "sref1_" + strings.Repeat("c", 64)
				rows = append(rows, b)
			case "unknown-target":
				rows[1].SessionContext = "sref1_" + strings.Repeat("c", 64)
			case "no-link":
				rows[1].SessionContext = ""
			}
			if timelineSessionScopes(rows, root)[child] {
				t.Fatal("conflicting or absent proof joined scopes")
			}
		})
	}
}
