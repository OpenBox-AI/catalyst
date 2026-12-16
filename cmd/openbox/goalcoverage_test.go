package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestGoalCoverageReportsLegacyEvidence(t *testing.T) {
	home := todayHome(t)
	dir := t.TempDir()
	t.Setenv(trace.EnvDir, dir)
	at := todayNow.Add(-time.Hour)
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir, Proc: "hook", Now: func() time.Time { return at }}))
	scope := sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: "/work/repo", SessionID: "fixture"}
	scopeRef := "sref1_" + scope.Key()
	add := func(tool string, gap bool, signals []string, historyTool string) {
		t.Helper()
		if tool != "" {
			trace.Emit(trace.Record{SessionID: scope.SessionID, Stage: trace.StageGateVerdict, Outcome: "local_notify",
				Detail: map[string]any{"kind": "drift_judged", "tool_use_id": tool, "drift_signals": signals, "drift_unavailable": gap,
					"drift_reason_code": "unsupported_mutation"}})
		}
		id := fmt.Sprintf("%x", sha256.Sum256([]byte(scope.Key()+"\x00notify\x00"+historyTool+"\x001")))
		if err := intervention.Append(home, intervention.Entry{ID: id, At: at, SessionID: scope.SessionID,
			Provider: scope.Provider, SessionRef: scopeRef, Cause: "drift", Outcome: intervention.Notify, GoalRevision: 1}); err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Second)
	}
	add("help-gap", true, nil, "help-gap")
	add("both", true, []string{"outside_area"}, "both")
	add("drift", false, []string{"outside_area"}, "drift")
	add("", false, nil, "unjoined")
	var out, stderr bytes.Buffer
	if code := reviewMain([]string{"--json"}, &out, &stderr, todayNow); code != exitOK {
		t.Fatalf("review exit %d: %s", code, &stderr)
	}
	var review struct {
		Alignment struct {
			Notified       int
			GoalCoverage   struct{ Gaps int } `json:"goal_coverage"`
			ConfirmedDrift *int               `json:"confirmed_drift_interruptions"`
			Entries        []struct{ Cause string }
		}
	}
	if err := json.Unmarshal(out.Bytes(), &review); err != nil {
		t.Fatal(err)
	}
	a := review.Alignment
	if a.Notified != 4 || a.GoalCoverage.Gaps != 2 || a.ConfirmedDrift == nil || *a.ConfirmedDrift != 2 {
		t.Fatalf("alignment review = %+v, want four notices, two gaps, two confirmed drift notices", a)
	}
	want := []string{"goal_assessment_unknown", "drift", "drift,goal_coverage", "goal_coverage"}
	for i, e := range a.Entries {
		if i >= len(want) || e.Cause != want[i] {
			t.Fatalf("entry %d cause = %q, expected %v", i, e.Cause, want)
		}
	}
	code, doc, errOut := checksRun(t, home, "--json")
	var report struct {
		GoalCoverage struct{ Gaps int } `json:"goal_coverage"`
	}
	if code != exitOK || json.Unmarshal([]byte(doc), &report) != nil || report.GoalCoverage.Gaps != 2 {
		t.Fatalf("checks exit %d: %+v, stderr=%s", code, report, errOut)
	}
}

func TestLegacyGoalCoverageRequiresUnambiguousScope(t *testing.T) {
	entry := func(agent, provider string) intervention.Entry {
		scope := sessionstate.Scope{Provider: provider, AgentID: agent, Checkout: "/work", SessionID: "same-native-session"}
		return intervention.Entry{ID: intervention.StableID(scope.Key(), intervention.Notify, "same-tool-use", 1),
			Provider: provider, SessionID: scope.SessionID, SessionRef: "sref1_" + scope.Key(), GoalRevision: 1,
			Outcome: intervention.Notify, Cause: "drift"}
	}
	a, b := entry("first", "codex"), entry("second", "claude-code")
	gate := trace.Record{SessionID: a.SessionID, Stage: trace.StageGateVerdict, Outcome: "local_notify",
		Detail: map[string]any{"kind": "drift_judged", "tool_use_id": "same-tool-use", "drift_unavailable": true, "drift_signals": nil}}
	entries := []intervention.Entry{a, b}
	matches := legacyGoalAssessments(entries, []trace.Record{gate})
	if len(matches) != 0 {
		t.Fatalf("unscoped conflicting legacy record was joined: %+v", matches)
	}
	gate.SessionRef, gate.Provider = a.SessionRef, a.Provider
	matches = legacyGoalAssessments(entries, []trace.Record{gate})
	if matches[a.ID] != intervention.GoalUnavailable || matches[b.ID] != "" {
		t.Fatalf("scoped gate joined incorrectly: %+v", matches)
	}
}
