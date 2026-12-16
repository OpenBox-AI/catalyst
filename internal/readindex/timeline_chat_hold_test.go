package readindex

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// A Catalyst hold asked in the chat with autonomous judging off: the
// developer's typed answer is a prompt, linked to the hold by its finding
// reference and thread. Allow once with the exact retry authorized shows the
// hold as released in chat; No keeps it blocked. A release that bypassed a
// protection is marked.
func TestChatHoldProjectsDeveloperDecision(t *testing.T) {
	const ref = "F-0000000000000000000000c1"
	for _, tc := range []struct {
		name, reply, retry, category string
		bypass, allowed              bool
	}{
		{"allowed once in chat", "developer_allow_once", "authorized", "rule", false, true},
		{"protection released in chat", "developer_allow_once", "authorized", "security", true, true},
		{"answered without a retry", "developer_allow_once", "", "rule", false, false},
		{"declined in chat", "developer_declined", "", "rule", false, false},
		{"declined, then an unrelated authorization", "developer_declined", "authorized", "rule", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.src.TraceDir, "trace-chat.jsonl")
			row := func(stage, hook, invocation, tool, outcome string, offset time.Duration) trace.Record {
				r := decisionTestRow(stage, hook, timelineTestScope, "thread", tool, invocation, testNow.Add(offset))
				r.Activity.Tool, r.Outcome, r.EventType = "Bash", outcome, hook
				r.Correlation.TurnID = "turn"
				r.Detail = map[string]any{"finding_ref": ref}
				return r
			}
			finding := row(trace.StageDecisionFinding, "PreToolUse", "hold", "call-held", "block", 0)
			finding.Detail["decision_required"], finding.Detail["category"], finding.Detail["source"] = true, tc.category, "catalyst"
			finding.Detail["mode"], finding.Detail["route"] = "block", "chat"
			hold := row("activity.governance", "PreToolUse", "hold", "call-held", "deny", time.Second)
			hold.Detail = nil
			hold.Activity.Governance = &trace.GovernanceEvidence{Source: "catalyst", Verdict: "deny", Applied: "deny", Emitted: true, Refused: true, WriteState: "complete"}
			hold.Activity.Execution = "prevented"
			answer := row(trace.StageDecisionResponse, "UserPromptSubmit", "prompt", "", tc.reply, 3*time.Second)
			answer.Activity.Kind, answer.Activity.Tool = "prompt", ""
			answer.Detail["actor"], answer.Detail["channel"] = "developer", "chat"
			if tc.bypass {
				answer.Detail["protection_bypass"] = true
			}
			rows := []trace.Record{finding, row(trace.StageDecisionNotice, "PreToolUse", "hold", "call-held", "model", time.Second), hold, answer}
			if tc.retry != "" {
				retry := row(trace.StageDecisionRetry, "PreToolUse", "retry", "call-retry", tc.retry, 4*time.Second)
				retry.Detail["decided_by"], retry.Detail["channel"] = "developer", "chat"
				rows = append(rows, retry)
			}
			appendDecisionRows(t, path, rows...)
			f.ingest(t)

			history, _, err := f.db.ReadDecisionHistory(t.Context(), testNow.Add(time.Minute), "")
			if err != nil || len(history) != 1 {
				t.Fatalf("decision history = %+v, %v", history, err)
			}
			wantFinal, wantStatus, wantVerdict := "", "blocked", "block"
			if tc.allowed {
				wantFinal, wantStatus, wantVerdict = "allow", "allowed", "allow"
			}
			if d := history[0]; d.Actor != "human" || d.Outcome != tc.reply || d.FinalDecision != wantFinal || d.DecisionSource != "catalyst" {
				t.Fatalf("decision = %+v", d)
			}
			snapshot, list, err := f.db.ReadTimeline(t.Context(), f.src.TraceDir, timelineTestScope, "", timeline.Filters{Verdict: wantVerdict}, "", false)
			if err != nil || len(list.Items) != 1 {
				t.Fatalf("list = %+v, %v", list, err)
			}
			detail, err := f.db.ReadActivity(t.Context(), f.src.TraceDir, timelineTestScope, snapshot.Encoded, list.Items[0].ID, 512)
			if err != nil {
				t.Fatal(err)
			}
			for _, got := range []timeline.Item{list.Items[0], detail.Item} {
				h := got.HoldOutcome
				if got.Status != wantStatus || h == nil || h.Source != "catalyst" || h.FinalDecision != wantFinal || h.Decision == nil ||
					h.Decision.Actor != "developer" || h.Decision.Outcome != tc.reply || h.Decision.ProtectionBypass != tc.bypass {
					t.Fatalf("projected item = %+v, hold = %+v, decision = %+v", got, h, h.Decision)
				}
			}
		})
	}
}
