package main

import (
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The card's counts against a fixture trace: calls checked, stopped, asked,
// noted, marked wrong, restored and the checks moved, each interruption
// counted once however often it was traced, and every count has its row.
func TestQualityCardCountsAFixtureTrace(t *testing.T) {
	at := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	n := 0
	next := func() time.Time { n++; return at.Add(time.Duration(n) * time.Minute) }
	hook := func(event, outcome string) trace.Record {
		return trace.Record{TS: next(), Stage: trace.StageHookIn, EventType: event, Outcome: outcome}
	}
	occ := func(id, check, rule, action string) trace.Record {
		return trace.Record{TS: next(), Provider: "claude-code", SessionRef: "sref-a", Stage: constraints.StageCheckOccurrence, Outcome: action,
			Detail: map[string]any{"occurrence_id": id, "check": check, "rule": rule, "grade": "proven", "coverage": "complete", "checkpoint": "pre_tool"}}
	}
	label := func(id, check, rule, answer, lab string) trace.Record {
		return trace.Record{TS: next(), Provider: "claude-code", SessionID: "sref-a", Stage: trace.StageCheckLabel, Outcome: lab,
			Detail: map[string]any{"check": check, "rule": rule, "answer": answer, "label": lab, "occurrence_id": id}}
	}
	recs := []trace.Record{
		hook("PreToolUse", "ok"), hook("PreToolUse", "ok"), hook("PreToolUse", "ok"), hook("PostToolUse", "ok"), hook("PreToolUse", "parse_error"),
		occ("o1", "safety", "dangerous_commands/git-checkout-discard", "block"),
		occ("o1", "safety", "dangerous_commands/git-checkout-discard", "block"), // a retry: the same interruption
		occ("o2", "drift", "outside_area", "ask"),
		occ("o3", "safety", "sensitive_files/dotenv", "note"),
		occ("o4", "safety", "dangerous_commands/git-checkout-discard", ""), // an internal observation issued nothing
		label("o1", "safety", "dangerous_commands/git-checkout-discard", "wrong", "false"),
		label("o1", "safety", "dangerous_commands/git-checkout-discard", "wrong", "false"), // marked twice, counted once
		label("o2", "drift", "outside_area", "once", "unclear"),                            // an allow is not a wrong
		{TS: next(), SessionID: "sref-a", Stage: trace.StageSnapshotRestore, Outcome: "ok"},
		{TS: next(), SessionID: "sref-a", Stage: trace.StageSnapshotRestore, Outcome: "failed"},
		{TS: next(), Stage: trace.StageCheckMode, Outcome: earned.Demotion, Summary: "x steps back to monitor", Detail: map[string]any{"check": "dangerous_commands"}},
		{TS: next(), Stage: trace.StageCheckMode, Outcome: earned.Promotion, Summary: "y earned enforcement", Detail: map[string]any{"check": "packages"}},
	}
	v := buildQuality(recs, at)
	want := qualityView{CallsChecked: 3, Stopped: 1, Asked: 1, Noted: 1, MarkedWrong: 1, Restored: 1, Promoted: 1, Demoted: 1}
	got := [8]int{v.CallsChecked, v.Stopped, v.Asked, v.Noted, v.MarkedWrong, v.Restored, v.Promoted, v.Demoted}
	if wanted := [8]int{want.CallsChecked, want.Stopped, want.Asked, want.Noted, want.MarkedWrong, want.Restored, want.Promoted, want.Demoted}; got != wanted {
		t.Fatalf("counts = %v, want %v", got, wanted)
	}
	kinds := map[string]int{}
	for _, it := range v.Items {
		kinds[it.Kind]++
	}
	for kind, n := range map[string]int{qualityStopped: 1, qualityAsked: 1, qualityNoted: 1, qualityWrong: 1, qualityRestored: 1, qualityPromoted: 1, qualityDemoted: 1} {
		if kinds[kind] != n {
			t.Fatalf("rows behind %s = %d, want %d (%v)", kind, kinds[kind], n, kinds)
		}
	}
	for i := 1; i < len(v.Items); i++ {
		if v.Items[i].At.After(v.Items[i-1].At) {
			t.Fatal("the rows are not newest first")
		}
	}
	for _, it := range v.Items {
		if it.Kind == qualityStopped && (it.SessionRef != "sref-a" || it.OccurrenceID != "o1") {
			t.Fatalf("the stopped row cannot be opened: %+v", it)
		}
	}
	if len(v.Items) > maxQualityItems {
		t.Fatalf("%d rows", len(v.Items))
	}
}
