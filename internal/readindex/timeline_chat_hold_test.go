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
			// A bypass needs the system prompt; any other reply is only a chat reply.
			confirmation := "unverified_chat"
			if tc.bypass {
				confirmation = "system_prompt"
				answer.Detail["protection_bypass"] = true
			}
			answer.Detail["confirmation"] = confirmation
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
					h.Decision.Actor != "developer" || h.Decision.Outcome != tc.reply || h.Decision.ProtectionBypass != tc.bypass || h.Decision.Confirmation != confirmation {
					t.Fatalf("projected item = %+v, hold = %+v, decision = %+v", got, h, h.Decision)
				}
			}
		})
	}
}

// The same action held three times before a decision keeps one finding
// reference. The timeline shows three held attempts of one finding; the
// decision and the released retry belong to the last hold before the reply,
// and decision history keeps one finding.
func TestRepeatedHoldKeepsOneFindingAndThreeAttempts(t *testing.T) {
	const ref = "F-0000000000000000000000d1"
	for _, tc := range []struct {
		name, reply, category, check string
	}{
		{"agent proceeds after the third hold", "agent_proceed_once", "rule", ""},
		{"developer allows a privacy hold in chat", "developer_allow_once", "security", "privacy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.src.TraceDir, "trace-repeat.jsonl")
			row := func(stage, hook, invocation, tool, outcome string, offset time.Duration) trace.Record {
				r := decisionTestRow(stage, hook, timelineTestScope, "thread", tool, invocation, testNow.Add(offset))
				r.Activity.Tool, r.Outcome, r.EventType = "Bash", outcome, hook
				r.Detail = map[string]any{"finding_ref": ref}
				return r
			}
			var rows []trace.Record
			for i, id := range []string{"1", "2", "3"} {
				at := time.Duration(i) * 10 * time.Second
				finding := row(trace.StageDecisionFinding, "PreToolUse", "hold-"+id, "call-"+id, "block", at)
				finding.Correlation.TurnID = "turn-" + id
				finding.Detail["decision_required"], finding.Detail["category"], finding.Detail["source"], finding.Detail["mode"] = true, tc.category, "catalyst", "block"
				if tc.reply == "developer_allow_once" {
					finding.Detail["route"] = "chat"
				}
				if tc.check != "" {
					finding.Detail["check"] = tc.check
				}
				hold := row("activity.governance", "PreToolUse", "hold-"+id, "call-"+id, "deny", at+time.Second)
				hold.Correlation.TurnID = "turn-" + id
				hold.Detail = nil
				hold.Activity.Governance = &trace.GovernanceEvidence{Source: "catalyst", Verdict: "deny", Applied: "deny", Emitted: true, Refused: true, WriteState: "complete"}
				hold.Activity.Execution = "prevented"
				rows = append(rows, finding, row(trace.StageDecisionNotice, "PreToolUse", "hold-"+id, "call-"+id, "model", at+time.Second), hold)
			}
			answer := row(trace.StageDecisionResponse, "PreToolUse", "reply", "call-reply", tc.reply, 25*time.Second)
			if tc.reply == "developer_allow_once" {
				answer = row(trace.StageDecisionResponse, "UserPromptSubmit", "prompt", "", tc.reply, 25*time.Second)
				answer.Activity.Kind, answer.Activity.Tool = "prompt", ""
				answer.Detail["actor"], answer.Detail["channel"] = "developer", "chat"
			}
			retry := row(trace.StageDecisionRetry, "PreToolUse", "retry", "call-retry", "authorized", 26*time.Second)
			rows = append(rows, answer, retry)
			appendDecisionRows(t, path, rows...)
			f.ingest(t)

			history, _, err := f.db.ReadDecisionHistory(t.Context(), testNow.Add(time.Minute), "")
			if err != nil || len(history) != 1 || history[0].Ref != ref || history[0].Outcome != tc.reply || history[0].FinalDecision != "allow" {
				t.Fatalf("decision history = %+v, %v; want one finding, released", history, err)
			}
			snapshot, held, err := f.db.ReadTimeline(t.Context(), f.src.TraceDir, timelineTestScope, "", timeline.Filters{Verdict: "block"}, "", false)
			if err != nil || len(held.Items) != 2 {
				t.Fatalf("held attempts = %+v, %v; want the first two holds", held, err)
			}
			for _, item := range held.Items {
				if h := item.HoldOutcome; item.Status != "blocked" || h == nil || h.Decision != nil || h.FinalDecision != "" {
					t.Fatalf("an earlier hold took the decision: %+v, %+v", item, h)
				}
			}
			_, allowed, err := f.db.ReadTimeline(t.Context(), f.src.TraceDir, timelineTestScope, snapshot.Encoded, timeline.Filters{Verdict: "allow"}, "", false)
			if err != nil || len(allowed.Items) != 1 {
				t.Fatalf("released attempts = %+v, %v; want the third hold", allowed, err)
			}
			if h := allowed.Items[0].HoldOutcome; h == nil || h.Decision == nil || h.Decision.Outcome != tc.reply || h.FinalDecision != "allow" {
				t.Fatalf("the last hold = %+v", h)
			}
		})
	}
}
